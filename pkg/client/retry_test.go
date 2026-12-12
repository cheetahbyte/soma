package client

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func testClient(t *testing.T, handler http.HandlerFunc) *client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c, err := newClient(&config.Config{}, config.ProviderConfig{Name: "test", APIKey: "secret-token", BaseURL: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reply(w http.ResponseWriter) {
	w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	w.Header().Set("Content-Type", "application/x-ndjson")
	io.WriteString(w, `{"stream":"id"}
{"done":true,"message":{"role":"assistant"}}
`)
}

func TestStreamResumesAfterDraining(t *testing.T) {
	var waiting, draining atomic.Bool
	draining.Store(true)
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" {
			if !waiting.Load() {
				t.Error("drain wait ended before readiness probe")
			}
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			w.WriteHeader(http.StatusOK)
			return
		}
		data, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/stream" || r.Header.Get("Authorization") != "Bearer secret-token" || !strings.Contains(string(data), `"model":"test"`) {
			t.Error("lost stream request")
		}
		if draining.Swap(false) {
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			w.WriteHeader(503)
			io.WriteString(w, `{"provider":false,"kind":"draining","retryAfterMs":250}`)
			return
		}
		reply(w)
	})
	start := time.Now()
	ctx := WithDrainWait(t.Context(), waiting.Store)
	msg, err := c.Stream(ctx, soma.Request{Model: "test"}, nil)
	if waiting.Load() {
		t.Error("drain wait still visible after recovery")
	}
	if err != nil || msg.Role != soma.RoleAssistant || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("reply after %v: %+v, %v", time.Since(start), msg, err)
	}
}

func TestDrainingWaitsOutGatewayDowntimeBeforeResubmitting(t *testing.T) {
	var phase atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" {
			if phase.CompareAndSwap(1, 2) {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			phase.CompareAndSwap(2, 3)
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			w.WriteHeader(http.StatusOK)
			return
		}
		if phase.CompareAndSwap(0, 1) {
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"provider":false,"kind":"draining","status":503,"message":"restart"}`)
			return
		}
		if phase.Load() != 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		reply(w)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, err := c.Stream(ctx, soma.Request{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedSessionWaitsForGatewayBeforeNextStream(t *testing.T) {
	var broken, offline, waiting atomic.Bool
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !broken.Swap(true) {
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"stream":"id"}`+"\n"+`{"delta":{"kind":"text","text":"partial"}}`+"\n")
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" {
			if !offline.Swap(true) {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if !waiting.Load() {
				t.Error("gateway outage was not shown as a reconnect")
			}
			w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			return
		}
		if !offline.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		reply(w)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ctx = WithDrainWait(ctx, waiting.Store)
	req := soma.Request{SessionID: "interrupted"}
	if _, err := c.Stream(ctx, req, nil); err == nil {
		t.Fatal("expected interrupted stream")
	}
	if _, err := c.Stream(ctx, req, nil); err != nil {
		t.Fatal(err)
	}
	if waiting.Load() {
		t.Fatal("still reconnecting after recovery")
	}
}

func TestStreamRecoversFromRefusedDial(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) { reply(w) })
	closed := httptest.NewServer(nil)
	addr := closed.Listener.Addr().String()
	closed.Close()
	var restarting atomic.Bool
	restarting.Store(true)
	c.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, target string) (net.Conn, error) {
		if restarting.Swap(false) {
			target = addr
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	msg, err := c.Stream(t.Context(), soma.Request{}, nil)
	if err != nil || msg.Role != soma.RoleAssistant {
		t.Fatalf("reply: %+v, %v", msg, err)
	}
}

func TestStreamDoesNotReplayUnconfirmedRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"provider", 503, `{"provider":true,"kind":"draining","message":"secret-token"}`},
		{"other", 503, `{"provider":false,"kind":"server","message":"unavailable"}`},
		{"missing provider", 503, `{"kind":"draining","message":"busy"}`},
		{"trailing data", 503, `{"provider":false,"kind":"draining"} {}`},
		{"wrong protocol", 503, `{"provider":false,"kind":"draining"}`},
		{"bad gateway", 502, ""}, {"gateway timeout", 504, ""},
		{"lost response", 0, ""},
		{"broken stream", 200, `{"stream":"id"}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Bool
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if sent.Swap(true) {
					reply(w)
					return
				}
				if tc.status == 0 {
					io.Copy(io.Discard, r.Body)
					panic(http.ErrAbortHandler)
				}
				version := wire.Version
				if tc.name == "wrong protocol" {
					version++
				}
				w.Header().Set(wire.HeaderProtocol, strconv.Itoa(version))
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			_, err := c.Stream(t.Context(), soma.Request{}, nil)
			if err == nil || strings.Contains(err.Error(), "secret-token") {
				t.Fatal("expected original redacted failure")
			}
			if tc.name == "wrong protocol" && !strings.Contains(err.Error(), "incompatible") {
				t.Fatal(err)
			}
		})
	}
}

func TestStreamDeadlineInterruptsMaintenanceWait(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(503)
		io.WriteString(w, `{"provider":false,"kind":"draining","message":"busy"}`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	msg, err := c.Stream(ctx, soma.Request{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || msg.StopReason != soma.StopAborted || time.Since(start) > time.Second {
		t.Fatalf("deadline: %+v, %v", msg, err)
	}
}

func TestStreamReturnsDrainingWhenRetryAfterExceedsBudget(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		w.Header().Set("Retry-After", "301")
		w.WriteHeader(503)
		io.WriteString(w, `{"provider":false,"kind":"draining","message":"busy"}`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := c.Stream(ctx, soma.Request{}, nil)
	var pe *soma.ProviderError
	if !errors.As(err, &pe) || pe.Kind != soma.ErrDraining || pe.Status != 503 {
		t.Fatalf("expected draining error, got %v", err)
	}
}

func TestInfoRecoversFromGatewayTimeout(t *testing.T) {
	var restarting atomic.Bool
	restarting.Store(true)
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if restarting.Swap(false) {
			w.WriteHeader(504)
			return
		}
		w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		io.WriteString(w, `{"holdsConversation":true}`)
	})
	info, err := c.fetchInfo(t.Context())
	if err != nil || !info.HoldsConversation {
		t.Fatalf("info: %+v, %v", info, err)
	}
}

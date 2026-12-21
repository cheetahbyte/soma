package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/auth"
	"github.com/cheetahbyte/soma/pkg/server"
	testauth "github.com/cheetahbyte/soma/pkg/somatest/auth"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func TestLimitsReadIdleCodexUsageAcrossTokenRefresh(t *testing.T) {
	var calls, fail atomic.Int32
	reset := time.Now().Add(time.Hour).Unix()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"rt-2","expires_in":3600}`, testauth.JWT("acct_test", time.Now().Add(time.Hour)))
			return
		}
		if r.URL.Path != "/wham/usage" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		if fail.Load() != 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"rate_limit":{"primary_window":{"used_percent":5,"limit_window_seconds":604800,"reset_at":%d}}}`, reset)
	}))
	defer upstream.Close()
	issuer := auth.Issuer
	auth.Issuer = upstream.URL
	t.Cleanup(func() { auth.Issuer = issuer })

	serve := func(expires time.Time) func() string {
		root := t.TempDir()
		writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(upstream.URL)+`}}}`)
		if err := auth.SaveCodex(root, auth.Codex{Type: "oauth", Access: testauth.JWT("acct_test", expires), Refresh: "rt-1", Expires: expires.UnixMilli(), AccountID: "acct_test"}); err != nil {
			t.Fatal(err)
		}
		g := serveRoot(t, root, server.Options{})
		return func() string {
			res := rawRequest(t, g, http.MethodGet, "/v1/limits", "", strconv.Itoa(wire.Version), token)
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			return string(body)
		}
	}

	for name, expires := range map[string]time.Time{"valid": time.Now().Add(time.Hour), "expired": time.Now().Add(-time.Hour)} {
		limits := serve(expires)
		for range 2 {
			body := limits()
			var got struct {
				Limits []struct {
					API, Name     string
					UsedPercent   float64
					WindowMinutes int
					ResetsAt      int64
				}
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Limits) != 1 {
				t.Fatalf("%s login: limits = %s (%v)", name, body, err)
			}
			if l := got.Limits[0]; l.API != "codex" || l.Name != "primary" || l.UsedPercent != 5 || l.WindowMinutes != 10080 || l.ResetsAt != reset {
				t.Fatalf("%s login: %+v", name, l)
			}
		}
		if n, want := calls.Swap(0), map[string]int32{"valid": 1, "expired": 2}[name]; n != want {
			t.Fatalf("%s login: %d usage requests, want %d", name, n, want)
		}
	}

	fail.Store(1)
	limits := serve(time.Now().Add(time.Hour))
	limits()
	if body := limits(); body != "{\"limits\":[]}\n" || calls.Load() != 1 {
		t.Fatalf("failed check: %s after %d requests", body, calls.Load())
	}
}

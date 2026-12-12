package trace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestTraceparentRoundTrip(t *testing.T) {
	tc := Context{TraceID: NewTraceID(), SpanID: NewSpanID()}
	tp := tc.Traceparent()
	got, ok := ParseTraceparent(tp)
	if !ok || got != tc {
		t.Fatalf("ParseTraceparent(%q) = (%+v, %v), want %+v", tp, got, ok, tc)
	}
}

func TestParseTraceparentRejectsInvalid(t *testing.T) {
	for _, in := range []string{
		"",
		"bad",
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
	} {
		if _, ok := ParseTraceparent(in); ok {
			t.Errorf("ParseTraceparent(%q) succeeded, want false", in)
		}
	}
}

func TestOTLPExporter(t *testing.T) {
	var (
		mu      sync.Mutex
		gotBody otlpPayload
		gotAuth string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	parent := Context{TraceID: NewTraceID(), SpanID: NewSpanID()}
	ctx := WithContext(context.Background(), parent)

	exp := NewOTLPExporter(srv.URL+"/v1/traces", map[string]string{"Authorization": "Bearer tok"}, "soma", "0.1.3")
	rec := NewRecorder(ctx, exp)
	_, s := rec.Start(ctx, "soma.stream", KindServer,
		String(AttrSomaUpstream, "openai"),
		Int64(AttrSomaTTFTMS, 140),
	)
	rec.End(s, errors.New("upstream failed"))
	rec.Flush()

	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := exp.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer tok" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	spans := gotBody.ResourceSpans[0].ScopeSpans[0].Spans
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	if spans[0].TraceID != parent.TraceID || spans[0].ParentSpanID != parent.SpanID {
		t.Errorf("span parenting mismatch: %+v vs parent %+v", spans[0], parent)
	}
	if spans[0].Kind != int(KindServer) || spans[0].Status.Code != int(StatusError) {
		t.Errorf("unexpected span metadata: %+v", spans[0])
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if exp := FromEnv("dev"); exp != nil {
		t.Fatalf("expected nil exporter when env unset")
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_SERVICE_NAME", "")
	exp := FromEnv("0.1.3")
	if exp == nil || exp.endpoint != "http://127.0.0.1:4318/v1/traces" || exp.serviceName != "soma" {
		t.Fatalf("unexpected exporter: %+v", exp)
	}
}

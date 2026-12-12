package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/cheetahbyte/soma/internal/server"
	"github.com/cheetahbyte/soma/internal/trace"
	"github.com/cheetahbyte/soma/pkg/soma"
	testmodel "github.com/cheetahbyte/soma/pkg/somatest/model"
	"github.com/cheetahbyte/soma/pkg/wire"
)

type memTraceExporter struct {
	mu    sync.Mutex
	spans []trace.Span
}

func (e *memTraceExporter) ExportAsync(spans []trace.Span) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.spans = append(e.spans, spans...)
}

func (e *memTraceExporter) Wait(context.Context) error { return nil }

func TestTraceparentPropagationUsageLogAndExport(t *testing.T) {
	m := testmodel.Start([]testmodel.Step{{Text: "hello world"}})
	defer m.Close()
	exp := &memTraceExporter{}
	g := startGateway(t, modelConfig(m.URL), server.Options{Exporter: exp})
	p, _, _ := remote(t, g, token)

	parent := trace.Context{TraceID: trace.NewTraceID(), SpanID: trace.NewSpanID()}
	req := request()
	req.Traceparent = parent.Traceparent()

	msg, err := p.Stream(context.Background(), req, func(soma.Delta) {})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if msg.Text() != "hello world" {
		t.Fatalf("text = %q, want hello world", msg.Text())
	}

	// Verify exported span inherits parent traceId and parentSpanId.
	exp.mu.Lock()
	spans := append([]trace.Span(nil), exp.spans...)
	exp.mu.Unlock()
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name != "soma.stream" || sp.Kind != trace.KindServer {
		t.Errorf("unexpected span: %+v", sp)
	}
	if sp.TraceID != parent.TraceID || sp.ParentSpanID != parent.SpanID {
		t.Errorf("span trace=(%s, parent=%s), want (%s, parent=%s)", sp.TraceID, sp.ParentSpanID, parent.TraceID, parent.SpanID)
	}

	// Verify GET /v1/usage returns the correlated traceId, spanId, parentSpanId.
	httpReq, err := http.NewRequest(http.MethodGet, g.srv.URL+"/v1/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	res, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/usage status = %d", res.StatusCode)
	}
	var usage wire.Usage
	if err := json.NewDecoder(res.Body).Decode(&usage); err != nil {
		t.Fatal(err)
	}
	if len(usage.Entries) != 1 {
		t.Fatalf("usage entries = %d, want 1", len(usage.Entries))
	}
	e := usage.Entries[0]
	if e.TraceID != parent.TraceID || e.SpanID != sp.SpanID || e.ParentSpanID != parent.SpanID {
		t.Errorf("usage entry trace mismatch: %+v vs span %+v", e, sp)
	}
}

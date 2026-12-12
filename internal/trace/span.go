package trace

import (
	"context"
	"sync"
	"time"
)

// SpanKind matches OTLP Span.SpanKind values.
type SpanKind int

const (
	KindInternal SpanKind = 1
	KindServer   SpanKind = 2
	KindClient   SpanKind = 3
)

// StatusCode matches OTLP Status.StatusCode values.
type StatusCode int

const (
	StatusUnset StatusCode = 0
	StatusOK    StatusCode = 1
	StatusError StatusCode = 2
)

// OpenTelemetry GenAI Semantic Convention and soma attribute keys.
const (
	AttrGenAIOperation           = "gen_ai.operation.name"
	AttrGenAIProvider            = "gen_ai.provider.name"
	AttrGenAIRequestModel        = "gen_ai.request.model"
	AttrGenAIInputTokens         = "gen_ai.usage.input_tokens"
	AttrGenAIOutputTokens        = "gen_ai.usage.output_tokens"
	AttrGenAICacheReadTokens     = "gen_ai.usage.cache_read.input_tokens"
	AttrGenAICacheCreationTokens = "gen_ai.usage.cache_creation.input_tokens"
	AttrGenAIFinishReason        = "gen_ai.response.finish_reasons"

	AttrSomaUpstream  = "soma.upstream"
	AttrSomaAPI       = "soma.api"
	AttrSomaSessionID = "soma.session.id"
	AttrSomaUser      = "soma.user"
	AttrSomaThinking  = "soma.request.thinking"
	AttrSomaTTFTMS    = "soma.ttft_ms"
	AttrSomaCostUSD   = "soma.usage.cost_usd"
	AttrSomaDelivered = "soma.stream.delivered"
)

// Attr is a typed key-value span attribute.
type Attr struct {
	Key   string
	Value any
}

func String(k, v string) Attr      { return Attr{Key: k, Value: v} }
func Int(k string, v int) Attr     { return Attr{Key: k, Value: int64(v)} }
func Int64(k string, v int64) Attr { return Attr{Key: k, Value: v} }
func Float64(k string, v float64) Attr {
	return Attr{Key: k, Value: v}
}
func Bool(k string, v bool) Attr { return Attr{Key: k, Value: v} }

// Span is a single recorded operation within a trace.
type Span struct {
	TraceID       string
	SpanID        string
	ParentSpanID  string
	Name          string
	Kind          SpanKind
	StartTime     time.Time
	EndTime       time.Time
	StatusCode    StatusCode
	StatusMessage string
	Attrs         []Attr
}

// Context returns the W3C trace Context for s.
func (s *Span) Context() Context {
	if s == nil {
		return Context{}
	}
	return Context{TraceID: s.TraceID, SpanID: s.SpanID}
}

// Exporter delivers completed spans.
type Exporter interface {
	ExportAsync(spans []Span)
	Wait(ctx context.Context) error
}

// Recorder collects spans for one request and propagates W3C trace Context.
// When exporter is nil, Recorder still generates and propagates trace/span IDs
// for usage.jsonl correlation without buffering spans.
type Recorder struct {
	exporter Exporter
	collect  bool

	mu      sync.Mutex
	traceID string
	spans   []Span
}

// NewRecorder creates a per-request Recorder. If ctx already carries a valid
// trace Context (e.g. parsed from an incoming W3C traceparent header), its
// TraceID is inherited.
func NewRecorder(ctx context.Context, exporter Exporter) *Recorder {
	tid := ""
	if tc, ok := FromContext(ctx); ok {
		tid = tc.TraceID
	} else {
		tid = NewTraceID()
	}
	return &Recorder{
		exporter: exporter,
		collect:  exporter != nil,
		traceID:  tid,
	}
}

// Start begins a span parented under ctx's current span (if any) and returns
// a child context carrying the new span's Context.
func (r *Recorder) Start(ctx context.Context, name string, kind SpanKind, attrs ...Attr) (context.Context, *Span) {
	tid := r.traceID
	parentID := ""
	if tc, ok := FromContext(ctx); ok {
		tid = tc.TraceID
		parentID = tc.SpanID
	}
	sid := NewSpanID()
	s := &Span{
		TraceID:      tid,
		SpanID:       sid,
		ParentSpanID: parentID,
		Name:         name,
		Kind:         kind,
		StartTime:    time.Now(),
	}
	if r.collect && len(attrs) > 0 {
		s.Attrs = append([]Attr(nil), attrs...)
	}
	return WithContext(ctx, Context{TraceID: tid, SpanID: sid}), s
}

// End finishes s and buffers it for export when an exporter is configured.
func (r *Recorder) End(s *Span, err error, attrs ...Attr) {
	if r == nil || s == nil || !r.collect {
		return
	}
	s.EndTime = time.Now()
	if err != nil {
		s.StatusCode = StatusError
		s.StatusMessage = err.Error()
	} else if s.StatusCode == StatusUnset {
		s.StatusCode = StatusOK
	}
	if len(attrs) > 0 {
		s.Attrs = append(s.Attrs, attrs...)
	}
	r.mu.Lock()
	r.spans = append(r.spans, *s)
	r.mu.Unlock()
}

// Flush hands all buffered spans to the exporter and clears the buffer.
func (r *Recorder) Flush() {
	if r == nil || !r.collect || r.exporter == nil {
		return
	}
	r.mu.Lock()
	spans := r.spans
	r.spans = nil
	r.mu.Unlock()
	if len(spans) == 0 {
		return
	}
	r.exporter.ExportAsync(spans)
}

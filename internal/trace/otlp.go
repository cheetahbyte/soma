package trace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	scopeName       = "github.com/cheetahbyte/soma"
	defaultExportTO = 2 * time.Second
)

var (
	defaultMu  sync.RWMutex
	defaultExp Exporter
)

// DefaultExporter returns the process-wide exporter, or nil when OTLP export
// is disabled.
func DefaultExporter() Exporter {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultExp
}

// SetDefaultExporter sets the process-wide exporter (nil disables export).
func SetDefaultExporter(e Exporter) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	defaultExp = e
}

// InitFromEnv configures the default exporter from standard OpenTelemetry
// environment variables (OTEL_EXPORTER_OTLP_TRACES_ENDPOINT,
// OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_HEADERS, OTEL_SERVICE_NAME).
func InitFromEnv(serviceVersion string) {
	exp := FromEnv(serviceVersion)
	if exp == nil {
		SetDefaultExporter(nil)
		return
	}
	SetDefaultExporter(exp)
}

// Wait blocks until any in-flight async exports on the default exporter finish
// or ctx expires.
func Wait(ctx context.Context) error {
	e := DefaultExporter()
	if e == nil {
		return nil
	}
	return e.Wait(ctx)
}

// OTLPExporter sends spans as OTLP/HTTP JSON using only the standard library.
// It runs no background ticker; each ExportAsync spawns one short-lived
// goroutine with a bounded timeout and exits immediately after POSTing.
type OTLPExporter struct {
	endpoint       string
	headers        map[string]string
	serviceName    string
	serviceVersion string
	client         *http.Client

	wg sync.WaitGroup
}

// FromEnv builds an OTLPExporter from standard OTel environment variables.
// Returns nil when no endpoint is configured.
func FromEnv(serviceVersion string) *OTLPExporter {
	endpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"))
	if endpoint == "" {
		base := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
		if base == "" {
			return nil
		}
		endpoint = strings.TrimRight(base, "/") + "/v1/traces"
	}
	serviceName := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	if serviceName == "" {
		serviceName = "soma"
	}
	headers := parseOTLPHeaders(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"))
	return NewOTLPExporter(endpoint, headers, serviceName, serviceVersion)
}

// NewOTLPExporter constructs an OTLP/HTTP JSON exporter for endpoint.
func NewOTLPExporter(endpoint string, headers map[string]string, serviceName, serviceVersion string) *OTLPExporter {
	if serviceName == "" {
		serviceName = "soma"
	}
	hdr := make(map[string]string, len(headers))
	for k, v := range headers {
		hdr[k] = v
	}
	return &OTLPExporter{
		endpoint:       endpoint,
		headers:        hdr,
		serviceName:    serviceName,
		serviceVersion: serviceVersion,
		client:         &http.Client{Timeout: defaultExportTO},
	}
}

// ExportAsync sends spans in one short-lived goroutine and returns immediately.
func (e *OTLPExporter) ExportAsync(spans []Span) {
	if e == nil || len(spans) == 0 {
		return
	}
	body, err := e.encode(spans)
	if err != nil {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), defaultExportTO)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range e.headers {
			req.Header.Set(k, v)
		}
		resp, err := e.client.Do(req)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
	}()
}

// Wait waits for all in-flight exports to finish or ctx to expire.
func (e *OTLPExporter) Wait(ctx context.Context) error {
	if e == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func parseOTLPHeaders(raw string) map[string]string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" {
			continue
		}
		if decoded, err := url.QueryUnescape(v); err == nil {
			v = decoded
		}
		out[k] = v
	}
	return out
}

type otlpPayload struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	Name              string         `json:"name"`
	Kind              int            `json:"kind"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	EndTimeUnixNano   string         `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	Status            otlpStatus     `json:"status"`
}

type otlpStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
}

func (e *OTLPExporter) encode(spans []Span) ([]byte, error) {
	resAttrs := []otlpKeyValue{
		encodeAttr(String("service.name", e.serviceName)),
	}
	if e.serviceVersion != "" {
		resAttrs = append(resAttrs, encodeAttr(String("service.version", e.serviceVersion)))
	}
	wireSpans := make([]otlpSpan, 0, len(spans))
	for _, s := range spans {
		var attrs []otlpKeyValue
		for _, a := range s.Attrs {
			if kv, ok := encodeAttrOK(a); ok {
				attrs = append(attrs, kv)
			}
		}
		wireSpans = append(wireSpans, otlpSpan{
			TraceID:           s.TraceID,
			SpanID:            s.SpanID,
			ParentSpanID:      s.ParentSpanID,
			Name:              s.Name,
			Kind:              int(s.Kind),
			StartTimeUnixNano: strconv.FormatInt(s.StartTime.UnixNano(), 10),
			EndTimeUnixNano:   strconv.FormatInt(s.EndTime.UnixNano(), 10),
			Attributes:        attrs,
			Status: otlpStatus{
				Code:    int(s.StatusCode),
				Message: s.StatusMessage,
			},
		})
	}
	payload := otlpPayload{
		ResourceSpans: []otlpResourceSpans{{
			Resource: otlpResource{Attributes: resAttrs},
			ScopeSpans: []otlpScopeSpans{{
				Scope: otlpScope{Name: scopeName, Version: e.serviceVersion},
				Spans: wireSpans,
			}},
		}},
	}
	return json.Marshal(payload)
}

func encodeAttr(a Attr) otlpKeyValue {
	kv, _ := encodeAttrOK(a)
	return kv
}

func encodeAttrOK(a Attr) (otlpKeyValue, bool) {
	switch v := a.Value.(type) {
	case string:
		return otlpKeyValue{Key: a.Key, Value: otlpAnyValue{StringValue: &v}}, true
	case int:
		s := strconv.Itoa(v)
		return otlpKeyValue{Key: a.Key, Value: otlpAnyValue{IntValue: &s}}, true
	case int64:
		s := strconv.FormatInt(v, 10)
		return otlpKeyValue{Key: a.Key, Value: otlpAnyValue{IntValue: &s}}, true
	case float64:
		return otlpKeyValue{Key: a.Key, Value: otlpAnyValue{DoubleValue: &v}}, true
	case bool:
		return otlpKeyValue{Key: a.Key, Value: otlpAnyValue{BoolValue: &v}}, true
	default:
		return otlpKeyValue{}, false
	}
}

package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// Context holds W3C Trace Context identifiers for correlating spans across
// callers (such as axon), soma's client/server boundary, and usage logs.
type Context struct {
	TraceID string // 32 lowercase hex chars (16 bytes)
	SpanID  string // 16 lowercase hex chars (8 bytes)
}

// Valid reports whether c carries well-formed, non-zero trace and span IDs.
func (c Context) Valid() bool {
	return validHexID(c.TraceID, 32) && validHexID(c.SpanID, 16)
}

// Traceparent formats c as a W3C traceparent header value (version 00, sampled).
// Returns "" when c is not valid.
func (c Context) Traceparent() string {
	if !c.Valid() {
		return ""
	}
	return "00-" + c.TraceID + "-" + c.SpanID + "-01"
}

// ParseTraceparent parses a W3C traceparent header value.
func ParseTraceparent(s string) (Context, bool) {
	parts := strings.Split(strings.TrimSpace(s), "-")
	if len(parts) < 4 || len(parts[0]) != 2 || parts[0] == "ff" {
		return Context{}, false
	}
	tc := Context{
		TraceID: strings.ToLower(parts[1]),
		SpanID:  strings.ToLower(parts[2]),
	}
	if !tc.Valid() {
		return Context{}, false
	}
	return tc, true
}

// NewTraceID returns a random 16-byte trace ID encoded as 32 lowercase hex chars.
func NewTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	if allZero(b[:]) {
		b[15] = 1
	}
	return hex.EncodeToString(b[:])
}

// NewSpanID returns a random 8-byte span ID encoded as 16 lowercase hex chars.
func NewSpanID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	if allZero(b[:]) {
		b[7] = 1
	}
	return hex.EncodeToString(b[:])
}

type contextKey struct{}

// WithContext attaches tc to ctx.
func WithContext(ctx context.Context, tc Context) context.Context {
	if !tc.Valid() {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, tc)
}

// FromContext extracts the trace Context from ctx, if present.
func FromContext(ctx context.Context) (Context, bool) {
	if ctx == nil {
		return Context{}, false
	}
	tc, ok := ctx.Value(contextKey{}).(Context)
	if !ok || !tc.Valid() {
		return Context{}, false
	}
	return tc, true
}

// TraceparentFromContext returns the W3C traceparent header value for ctx,
// or "" when ctx has no valid trace Context.
func TraceparentFromContext(ctx context.Context) string {
	tc, ok := FromContext(ctx)
	if !ok {
		return ""
	}
	return tc.Traceparent()
}

func validHexID(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	nonZero := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
		if c != '0' {
			nonZero = true
		}
	}
	return nonZero
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

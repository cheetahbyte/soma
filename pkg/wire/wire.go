package wire

import (
	"encoding/json"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/soma"
)

const Version = 2
const HeaderProtocol = "Soma-Protocol"
const HeaderTraceparent = "Traceparent"

type Request struct {
	Model     string         `json:"model"`
	System    string         `json:"system"`
	Messages  []soma.Message `json:"messages"`
	Tools     []Tool         `json:"tools"`
	Thinking  string         `json:"thinking"`
	SessionID string         `json:"sessionId"`
	Epoch     string         `json:"epoch"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

type StreamRequest struct {
	Upstream          string            `json:"upstream"`
	Request           Request           `json:"request"`
	Blobs             map[string]string `json:"blobs,omitempty"`
	AfterFailedStream bool              `json:"afterFailedStream,omitempty"`
}

type Line struct {
	Stream    string        `json:"stream,omitempty"`
	Delta     *Delta        `json:"delta,omitempty"`
	KeepAlive bool          `json:"keepAlive,omitempty"`
	Done      bool          `json:"done,omitempty"`
	Message   *soma.Message `json:"message,omitempty"`
	Error     *Error        `json:"error,omitempty"`
}

type Delta struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type Error struct {
	Provider     bool   `json:"provider"`
	Kind         string `json:"kind"`
	Status       int    `json:"status"`
	RetryAfterMS int64  `json:"retryAfterMs"`
	Message      string `json:"message"`
}

type MissingBlobs struct {
	Missing []string `json:"missing"`
}

type Abort struct {
	Stream string `json:"stream"`
}

type EndRun struct {
	Upstream  string `json:"upstream"`
	SessionID string `json:"sessionId"`
}

type Info struct {
	HoldsConversation bool               `json:"holdsConversation"`
	Models            []config.ModelInfo `json:"models"`
}

type Upstreams struct {
	Upstreams []string `json:"upstreams"`
}

// Preferences are an account's defaults for new conversations. Upstream and
// Model are set together; an empty field means no preference.
type Preferences struct {
	Upstream        string `json:"upstream"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"` // one of config.ThinkingLevels
}

type UsageEntry struct {
	Seq          int64           `json:"seq"`
	Time         time.Time       `json:"time"`
	Upstream     string          `json:"upstream"`
	API          string          `json:"api"`
	Model        string          `json:"model"`
	SessionID    string          `json:"sessionId"`
	Usage        soma.Usage      `json:"usage"`
	StopReason   soma.StopReason `json:"stopReason"`
	TraceID      string          `json:"traceId,omitempty"`
	SpanID       string          `json:"spanId,omitempty"`
	ParentSpanID string          `json:"parentSpanId,omitempty"`
	TTFTMS       int64           `json:"ttftMs,omitempty"`
	ElapsedMS    int64           `json:"elapsedMs,omitempty"`
}

type Usage struct {
	ID      string       `json:"id"`
	First   int64        `json:"first"`
	Next    int64        `json:"next"`
	Entries []UsageEntry `json:"entries"`
}

package client

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func TestMarshalStreamPreservesRequestBytes(t *testing.T) {
	req := wire.StreamRequest{
		Upstream: "test", AfterFailedStream: true,
		Blobs: map[string]string{"b": "2", "a": "1"},
		Request: wire.Request{
			System: "\n<instructions>",
			Messages: []soma.Message{{Blocks: []soma.Block{
				{Text: "日本語\t\n\"<&>" + strings.Repeat("\u2028", 4096)},
				{Args: json.RawMessage(`{ "path": "a&b" }`)},
			}}},
			Tools: []wire.Tool{{Name: "read", Schema: json.RawMessage(`{"type":"object"}`)}},
		},
	}
	want, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := marshalStream(req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("stream request differs from json.Marshal")
	}
}

func TestMarshalStreamRejectsInvalidSchema(t *testing.T) {
	req := wire.StreamRequest{Request: wire.Request{Tools: []wire.Tool{{Schema: json.RawMessage(`{`)}}}}
	if body, err := marshalStream(req); err == nil || body != nil {
		t.Fatal("invalid schema must not produce a replayable body")
	}
}

func TestMarshalStreamAvoidsDoubleBuffer(t *testing.T) {
	text := strings.Repeat("plain text\n", 100000)
	var req wire.StreamRequest
	req.Request.Messages = []soma.Message{{Blocks: []soma.Block{{Text: text}}}}
	body, err := marshalStream(req)
	if err != nil {
		t.Fatal(err)
	}
	if cap(body) > len(body)+len(body)/4 {
		t.Fatalf("%d-byte request retained a %d-byte buffer", len(body), cap(body))
	}
}

func BenchmarkMarshalStream(b *testing.B) {
	req := wire.StreamRequest{}
	text := strings.Repeat("\treturn a < b && b > c\n", 100)
	for range 2000 {
		req.Request.Messages = append(req.Request.Messages, soma.Message{Blocks: []soma.Block{{Text: text}}})
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := marshalStream(req); err != nil {
			b.Fatal(err)
		}
	}
}

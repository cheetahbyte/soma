package openai

import (
	"strconv"
	"testing"

	"github.com/cheetahbyte/soma/pkg/config"
)

func TestAbortedReplyKeepsPartialReasoningAndText(t *testing.T) {
	s := newStreamState("m", "responses", config.ModelInfo{}, nil)
	for _, event := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning"}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"first"}`,
		`{"type":"response.reasoning_summary_part.done","output_index":0}`,
		`{"type":"response.reasoning_text.delta","output_index":0,"delta":"second"}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message"}}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"partial "}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"reply"}`,
	} {
		s.handle([]byte(event))
	}
	m := s.message(true)
	if len(m.Blocks) != 2 || m.Blocks[0].Text != "first\n\nsecond" || m.Text() != "partial reply" {
		t.Fatalf("unexpected partial reply: %+v", m.Blocks)
	}
}

func BenchmarkStreamTextDeltas(b *testing.B) {
	added := []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message"}}`)
	delta := []byte(`{"type":"response.output_text.delta","output_index":0,"delta":"word "}`)
	for _, n := range []int{1000, 10000, 40000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				s := newStreamState("m", "responses", config.ModelInfo{}, nil)
				s.handle(added)
				for range n {
					s.handle(delta)
				}
				if got := len(s.message(true).Text()); got != n*len("word ") {
					b.Fatalf("got %d bytes, want %d", got, n*len("word "))
				}
			}
		})
	}
}

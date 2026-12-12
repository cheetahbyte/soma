package claudecode

import (
	"slices"
	"testing"

	"github.com/cheetahbyte/soma/pkg/soma"
)

func TestReplyReportsOnlyObservedClaudeSubscriptionFractions(t *testing.T) {
	lines := make(chan []byte, 10)
	for _, info := range []string{
		`{"rateLimitType":"five_hour","resetsAt":1900000000,"utilization":0.125}`,
		`{"rateLimitType":"seven_day","resetsAt":1900500000,"utilization":0}`,
		`{"rateLimitType":"seven_day_opus","resetsAt":1900600000,"utilization":1}`,
		`{"rateLimitType":"seven_day","resetsAt":1900500000}`,
		`{"rateLimitType":"five_hour","resetsAt":1900000000,"utilization":null}`,
		`{"rateLimitType":"five_hour","resetsAt":1900000000,"utilization":25}`,
		`{"rateLimitType":"unknown","resetsAt":1900000000,"utilization":0.5}`,
	} {
		lines <- []byte(`{"type":"rate_limit_event","rate_limit_info":` + info + `}`)
	}
	lines <- []byte(`{"type":"result"}`)
	close(lines)
	var got []soma.LimitWindow
	ctx := soma.WithLimitReporter(t.Context(), func(w ...soma.LimitWindow) { got = append(got, w...) })
	if _, err := readReply(ctx, &proc{lines: lines}, soma.Request{}, nil); err != nil {
		t.Fatal(err)
	}
	want := []soma.LimitWindow{
		{Name: "primary", UsedPercent: 12.5, WindowMinutes: 300, ResetsAt: 1900000000},
		{Name: "secondary", WindowMinutes: 10080, ResetsAt: 1900500000},
		{Name: "seven_day_opus", UsedPercent: 100, WindowMinutes: 10080, ResetsAt: 1900600000},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("reported %+v, want %+v", got, want)
	}
}

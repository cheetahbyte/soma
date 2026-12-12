package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func TestBuildDashboard(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	e := func(seq int64, ago time.Duration, model string, input, cacheRead int, cost float64, ttft int64, stop soma.StopReason) wire.UsageEntry {
		return wire.UsageEntry{Seq: seq, Time: now.Add(-ago), Upstream: "up", Model: model, StopReason: stop, TTFTMS: ttft,
			Usage: soma.Usage{Input: input, CacheRead: cacheRead, Cost: cost}}
	}
	logs := map[string][]wire.UsageEntry{
		"noah": {
			e(1, time.Hour, "opus", 1000, 3000, 30, 400, soma.StopEnd),
			e(2, 2*time.Hour, "opus", 2000, 0, 10, 800, soma.StopAborted),
			e(3, 9*24*time.Hour, "opus", 1000, 0, 20, 500, soma.StopEnd), // the week before
		},
		"jace": {e(7, 3*24*time.Hour, "sol", 4000, 0, 50, 1200, soma.StopEnd)}, // trimmed log
		"idle": nil,
	}
	d := Build(now, 7, logs, "")

	want := []dashTile{
		{"Cost", "$90.00", "+350%", ""},
		{"Tokens", "10k", "+900%", ""},
		{"Requests", "3", "+200%", ""},
		{"Cache hit", "30%", "+30.0 pts", "good"},
		{"First token, median", "800 ms", "+60%", "bad"},
	}
	for i, w := range want {
		if d.Tiles[i] != w {
			t.Errorf("Tiles[%d] = %+v, want %+v", i, d.Tiles[i], w)
		}
	}
	if d.Metric != "cost" || len(d.People) != 2 || d.People[0].Name != "jace" || d.People[1].Requests != "2" {
		t.Errorf("people = %+v", d.People)
	}
	if len(d.Models) != 2 || d.Models[0].Model != "sol" || d.Models[1].Failed != 1 || d.Models[1].CacheHit != "50%" || d.Models[1].TTFT95 != "800 ms" {
		t.Errorf("models = %+v", d.Models)
	}
	if d.Models[0].FailRate != "—" || d.Models[0].Alarm || d.Models[1].FailRate != "50.0%" || !d.Models[1].Alarm {
		t.Errorf("failure rates = %+v", d.Models)
	}
	if ticks := d.Chart.Ticks; len(ticks) != 3 || ticks[1].Label != "$20" || ticks[2].Label != "$40" || d.Chart.Top < 40 {
		t.Errorf("y axis = %v, %+v", d.Chart.Top, ticks)
	}
	if days := d.Chart.Days; len(days) != 7 || days[6].Date != "2026-12-08" || days[6].Values["noah"] != 40 || days[6].Shown["noah"] != "$40.00" ||
		days[6].Total != "$40.00" || days[3].Values["jace"] != 50 || len(days[0].Values) != 0 || days[6].Label != "Tue 8 Dec" {
		t.Errorf("days = %+v", days)
	}
	if len(d.Notes) != 1 || !strings.HasPrefix(d.Notes[0], "jace's log only reaches back") {
		t.Errorf("notes = %q", d.Notes)
	}
	if d.Period != "2 Dec – 8 Dec 2026" {
		t.Errorf("period = %q", d.Period)
	}

	mine := Build(now, 7, logs, "noah")
	if !mine.Mine || len(mine.People) != 1 || mine.People[0].Name != "noah" || mine.Tiles[0].Value != "$40.00" || len(mine.Notes) != 0 {
		t.Errorf("noah's own dashboard = %+v", mine)
	}
	if mine.People[0].Color != d.People[1].Color {
		t.Errorf("noah's color changes with the view: %s, %s", mine.People[0].Color, d.People[1].Color)
	}
}

func TestBuildDashboardEmpty(t *testing.T) {
	d := Build(time.Now(), 30, map[string][]wire.UsageEntry{"a": nil}, "")
	if d.Chart != nil || d.People == nil || len(d.People) != 0 || len(d.Models) != 0 || d.Tiles[0].Delta != "" || d.Tiles[3].Value != "—" {
		t.Errorf("empty dashboard = %+v", d)
	}
}

func TestFormatting(t *testing.T) {
	for v, want := range map[float64]string{0: "0", 950: "950", 16_300_000: "16.3M", 409_000_000: "409M", 1_100_000_000: "1.1B"} {
		if got := compact(v); got != want {
			t.Errorf("compact(%v) = %q, want %q", v, got, want)
		}
	}
	if Initials("laura-thiel") != "LT" || Initials("leo") != "L" || Initials("a_b.c") != "AB" {
		t.Errorf("initials = %q, %q, %q", Initials("laura-thiel"), Initials("leo"), Initials("a_b.c"))
	}
	if grouped(1062) != "1,062" {
		t.Errorf("grouped(1062) = %q", grouped(1062))
	}
	for v, want := range map[float64]string{0: "$0", 2.5: "$2.50", 20983.4: "$20,983"} {
		if got := money(v); got != want {
			t.Errorf("money(%v) = %q, want %q", v, got, want)
		}
	}
	if duration(420) != "420 ms" || duration(1450) != "1.4 s" {
		t.Errorf("duration = %q, %q", duration(420), duration(1450))
	}
}

func TestTodayUsesServerHoursAndSameCutoffYesterday(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 30, 0, 0, time.FixedZone("server", 7200))
	entry := func(at time.Time, cost float64) wire.UsageEntry {
		return wire.UsageEntry{Time: at.UTC(), Usage: soma.Usage{Cost: cost}}
	}
	yesterday := now.AddDate(0, 0, -1)
	d := Build(now, Days(1), map[string][]wire.UsageEntry{"leo": {
		entry(yesterday, 2), entry(yesterday.Add(time.Minute), 20), entry(now.Add(-10*time.Hour-30*time.Minute), 1), entry(now, 2), entry(now.Add(time.Minute), 40),
	}}, "leo")
	if d.Period != "Tue 8 Dec 2026" || d.Tiles[0].Value != "$3.00" || d.Tiles[0].Delta != "+50%" {
		t.Fatalf("period %s cost %+v", d.Period, d.Tiles[0])
	}
	hours := d.Chart.Days
	if len(hours) != 11 || hours[0].Values["leo"] != 1 || hours[10].Label != "10:00" || hours[10].Values["leo"] != 2 {
		t.Errorf("hourly usage: %+v", hours)
	}
}

// Package dashboard summarizes usage logs for the dashboard API.
package dashboard

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

var dashRanges = []int{1, 7, 30, 90}

// Days returns the requested period if supported, otherwise 30 days.
func Days(requested int) int {
	if slices.Contains(dashRanges, requested) {
		return requested
	}
	return 30
}

// Readable on light and dark backgrounds, at even lightness so no person
// shouts louder than another.
var palette = []string{"#7589ae", "#c2a581", "#64748b", "#b98e99", "#a69ac1", "#7d9eae", "#999f7b", "#bd8e79"}

// Initials shortens an account name such as "laura-thiel" to "LT".
func Initials(name string) string {
	var out []rune
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		out = append(out, []rune(strings.ToUpper(part))[0])
	}
	return string(out[:min(len(out), 2)])
}

// Data is the JSON that GET /dashboard/api returns to the web app in
// web/src/. Numbers arrive formatted, so the app and the tests agree on them.
type Data struct {
	Viewer Viewer       `json:"viewer"`
	Mine   bool         `json:"mine"` // only the viewer's own usage
	Days   int          `json:"days"`
	Ranges []int        `json:"ranges"`
	Period string       `json:"period"`
	Tiles  []dashTile   `json:"tiles"`
	Metric string       `json:"metric"` // "cost" or "tokens"
	Chart  *dashChart   `json:"chart"`  // nil without usage
	People []dashPerson `json:"people"`
	Models []dashModel  `json:"models"`
	Notes  []string     `json:"notes"`
}

type Viewer struct {
	Name     string `json:"name"`
	Avatar   string `json:"avatar,omitempty"` // HTTPS picture URL, else initials show
	Initials string `json:"initials"`
}

type dashTile struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta"`
	Tone  string `json:"tone"` // "good", "bad", or ""
}

type dashTick struct {
	Value float64 `json:"value"`
	Label string  `json:"label"`
}

// dashDay is one day of the chart: each person's amount, also formatted.
type dashDay struct {
	Date   string             `json:"date"`  // 2006-01-02
	Label  string             `json:"label"` // "Mon 2 Jan"
	Total  string             `json:"total"`
	Values map[string]float64 `json:"values"`
	Shown  map[string]string  `json:"shown"`
}

type dashChart struct {
	Top   float64    `json:"top"` // the y-axis maximum
	Ticks []dashTick `json:"ticks"`
	Days  []dashDay  `json:"days"`
}

type dashPerson struct {
	Name       string  `json:"name"`
	Color      string  `json:"color"`
	Requests   string  `json:"requests"`
	Tokens     string  `json:"tokens"`
	Cost       string  `json:"cost"`
	LastActive string  `json:"lastActive"`
	Share      float64 `json:"share"` // percent of the metric
}

type dashModel struct {
	Upstream string `json:"upstream"`
	Model    string `json:"model"`
	Requests string `json:"requests"`
	Tokens   string `json:"tokens"`
	Cost     string `json:"cost"`
	CacheHit string `json:"cacheHit"`
	TTFT50   string `json:"ttft50"`
	TTFT95   string `json:"ttft95"`
	FailRate string `json:"failRate"`
	Failed   int    `json:"failed"`
	Alarm    bool   `json:"alarm"` // failure rate of 5% or more
}

// tally accumulates the usage of one slice of entries.
type tally struct {
	requests, failed           int
	tokens, cost               float64
	input, cacheRead, cacheAll float64
	ttfts                      []int64
	last                       time.Time
}

func (t *tally) add(e wire.UsageEntry) {
	u := e.Usage
	t.requests++
	t.tokens += float64(u.Input + u.Output + u.CacheRead + u.CacheWrite)
	t.cost += u.Cost
	t.cacheRead += float64(u.CacheRead)
	t.cacheAll += float64(u.Input + u.CacheRead + u.CacheWrite)
	if e.StopReason == soma.StopAborted || e.StopReason == soma.StopError {
		t.failed++
	}
	if e.TTFTMS > 0 {
		t.ttfts = append(t.ttfts, e.TTFTMS)
	}
	if e.Time.After(t.last) {
		t.last = e.Time
	}
}

// cacheHit is the share of input tokens read from the cache; ok is false
// without input.
func (t *tally) cacheHit() (float64, bool) {
	if t.cacheAll == 0 {
		return 0, false
	}
	return t.cacheRead / t.cacheAll * 100, true
}

// ttft returns the p-th percentile time to first token by nearest rank.
func (t *tally) ttft(p float64) (int64, bool) {
	if len(t.ttfts) == 0 {
		return 0, false
	}
	s := slices.Clone(t.ttfts)
	slices.Sort(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	return s[max(i, 0)], true
}

// Build summarizes every user's usage log over the days calendar
// days ending today, in now's location, against the days before them.
// A non-empty only limits it to that user's log.
func Build(now time.Time, days int, logs map[string][]wire.UsageEntry, only string) Data {
	loc := now.Location()
	y, m, d := now.Date()
	end := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	start := end.AddDate(0, 0, -days)
	prevStart := start.AddDate(0, 0, -days)

	dash := Data{
		Days:   days,
		Ranges: dashRanges,
		Mine:   only != "",
		Period: start.Format("2 Jan") + " – " + end.AddDate(0, 0, -1).Format("2 Jan 2006"),
		People: []dashPerson{},
		Models: []dashModel{},
		Notes:  []string{},
	}

	slots := days
	prevEnd := start
	if days == 1 {
		// Compare only the elapsed part of today with the same time yesterday.
		dash.Period = now.Format("Mon 2 Jan 2006")
		end = now.Add(time.Nanosecond)
		prevEnd = now.AddDate(0, 0, -1).Add(time.Nanosecond)
		slots = now.Hour() + 1
	}
	var cur, prev tally
	people := map[string]*tally{}
	daily := map[string][]float64{} // per person, tokens and cost per day
	dailyCost := map[string][]float64{}
	models := map[[2]string]*tally{}
	for name, entries := range logs {
		if only != "" && name != only {
			continue
		}
		var first wire.UsageEntry
		for _, e := range entries {
			if first.Seq == 0 || e.Seq < first.Seq {
				first = e
			}
			t := e.Time.In(loc)
			switch {
			case !t.Before(start) && t.Before(end):
				cur.add(e)
				if people[name] == nil {
					people[name] = &tally{}
					daily[name] = make([]float64, slots)
					dailyCost[name] = make([]float64, slots)
				}
				people[name].add(e)
				i := t.Hour()
				if days != 1 {
					i = dayIndex(start, t, days)
				}
				daily[name][i] += float64(e.Usage.Input + e.Usage.Output + e.Usage.CacheRead + e.Usage.CacheWrite)
				dailyCost[name][i] += e.Usage.Cost
				k := [2]string{e.Upstream, e.Model}
				if models[k] == nil {
					models[k] = &tally{}
				}
				models[k].add(e)
			case !t.Before(prevStart) && t.Before(prevEnd):
				prev.add(e)
			}
		}
		// A log that no longer starts at seq 1 was trimmed.
		if first.Seq > 1 && first.Time.After(prevStart) {
			dash.Notes = append(dash.Notes, fmt.Sprintf("%s's log only reaches back to %s.", name, first.Time.In(loc).Format("2 Jan 15:04")))
		}
	}
	slices.Sort(dash.Notes)

	dash.Tiles = tiles(&cur, &prev)

	names := make([]string, 0, len(people))
	for n := range people {
		names = append(names, n)
	}
	dash.Metric = "cost"
	if cur.cost == 0 {
		dash.Metric = "tokens"
	}
	weight := func(t *tally) float64 {
		if dash.Metric == "cost" {
			return t.cost
		}
		return t.tokens
	}
	slices.SortFunc(names, func(a, b string) int {
		if wa, wb := weight(people[a]), weight(people[b]); wa != wb {
			if wa > wb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	// Colors follow the roster, not the ranking, so a person keeps theirs.
	roster := make([]string, 0, len(logs))
	for n := range logs {
		roster = append(roster, n)
	}
	slices.Sort(roster)
	colors := map[string]string{}
	for i, n := range roster {
		colors[n] = palette[i%len(palette)]
	}
	for _, n := range names {
		p := people[n]
		share := 0.0
		if w := weight(&cur); w > 0 {
			share = weight(p) / w * 100
		}
		dash.People = append(dash.People, dashPerson{
			Name: n, Color: colors[n], Requests: grouped(float64(p.requests)),
			Tokens: compact(p.tokens), Cost: money(p.cost), Share: share,
			LastActive: p.last.In(loc).Format("2 Jan 15:04"),
		})
	}

	if len(names) > 0 {
		perDay := daily
		format := compact
		if dash.Metric == "cost" {
			perDay, format = dailyCost, money
		}
		dash.Chart = usageChart(start, slots, days == 1, names, perDay, format)
	}

	keys := make([][2]string, 0, len(models))
	for k := range models {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int {
		if wa, wb := weight(models[a]), weight(models[b]); wa != wb {
			if wa > wb {
				return -1
			}
			return 1
		}
		return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1])
	})
	for _, k := range keys {
		t := models[k]
		row := dashModel{
			Upstream: k[0], Model: k[1], Requests: grouped(float64(t.requests)), Failed: t.failed,
			Tokens: compact(t.tokens), Cost: money(t.cost), CacheHit: "—", TTFT50: "—", TTFT95: "—", FailRate: "—",
		}
		if t.failed > 0 {
			rate := float64(t.failed) / float64(t.requests) * 100
			row.FailRate, row.Alarm = fmt.Sprintf("%.1f%%", rate), rate >= 5
		}
		if h, ok := t.cacheHit(); ok {
			row.CacheHit = fmt.Sprintf("%.0f%%", h)
		}
		if v, ok := t.ttft(50); ok {
			row.TTFT50 = duration(v)
		}
		if v, ok := t.ttft(95); ok {
			row.TTFT95 = duration(v)
		}
		dash.Models = append(dash.Models, row)
	}
	return dash
}

func dayIndex(start, t time.Time, days int) int {
	y, m, d := t.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	// Round, so a day of 23 or 25 hours still counts as one.
	return min(int(math.Round(day.Sub(start).Hours()/24)), days-1)
}

func tiles(cur, prev *tally) []dashTile {
	pct := func(c, p float64, lowerIsBetter bool) (string, string) {
		if p == 0 {
			return "", ""
		}
		ch := math.Round((c - p) / p * 100)
		if ch == 0 {
			return "0%", ""
		}
		// Small swings are noise, not news.
		tone := ""
		if math.Abs(ch) >= 5 && (ch < 0) == lowerIsBetter {
			tone = "good"
		} else if math.Abs(ch) >= 5 {
			tone = "bad"
		}
		return signed(fmt.Sprintf("%+.0f%%", ch)), tone
	}
	t := []dashTile{
		{Label: "Cost", Value: money(cur.cost)},
		{Label: "Tokens", Value: compact(cur.tokens)},
		{Label: "Requests", Value: grouped(float64(cur.requests))},
		{Label: "Cache hit", Value: "—"},
		{Label: "First token, median", Value: "—"},
	}
	// Cost, tokens, and requests going up is neither good nor bad.
	t[0].Delta, _ = pct(cur.cost, prev.cost, false)
	t[1].Delta, _ = pct(cur.tokens, prev.tokens, false)
	t[2].Delta, _ = pct(float64(cur.requests), float64(prev.requests), false)
	if h, ok := cur.cacheHit(); ok {
		t[3].Value = fmt.Sprintf("%.0f%%", h)
		if ph, ok := prev.cacheHit(); ok {
			diff := math.Round((h-ph)*10) / 10
			t[3].Delta = signed(fmt.Sprintf("%+.1f pts", diff))
			if diff == 0 {
				t[3].Delta = "0 pts"
			}
			if diff >= 1 {
				t[3].Tone = "good"
			} else if diff <= -1 {
				t[3].Tone = "bad"
			}
		}
	}
	if v, ok := cur.ttft(50); ok {
		t[4].Value = duration(v)
		if pv, ok := prev.ttft(50); ok {
			t[4].Delta, t[4].Tone = pct(float64(v), float64(pv), true)
		}
	}
	return t
}

// signed uses a real minus sign.
func signed(s string) string { return strings.Replace(s, "-", "−", 1) }

func usageChart(start time.Time, slots int, hourly bool, names []string, perDay map[string][]float64, format func(float64) string) *dashChart {
	c := &dashChart{}
	most := 0.0
	for i := range slots {
		day := start.AddDate(0, 0, i)
		d := dashDay{Date: day.Format("2006-01-02"), Label: day.Format("Mon 2 Jan"), Values: map[string]float64{}, Shown: map[string]string{}}
		if hourly {
			d.Label = fmt.Sprintf("%02d:00", i)
			d.Date = start.Format("2006-01-02") + "T" + d.Label
		}
		total := 0.0
		for _, n := range names {
			if v := perDay[n][i]; v > 0 {
				d.Values[n], d.Shown[n] = v, format(v)
				total += v
			}
		}
		d.Total, most = format(total), max(most, total)
		c.Days = append(c.Days, d)
	}
	c.Top, c.Ticks = yAxis(most, format)
	return c
}

// yAxis scales the chart just above max and puts round ticks below it.
func yAxis(max float64, label func(float64) string) (float64, []dashTick) {
	if max <= 0 {
		max = 1
	}
	raw := max / 3
	exp := math.Pow(10, math.Floor(math.Log10(raw)))
	step := 10 * exp
	for _, f := range []float64{1, 2, 2.5, 5} {
		if f*exp >= raw {
			step = f * exp
			break
		}
	}
	top := max * 1.08
	var ticks []dashTick
	for v := 0.0; v <= top; v += step {
		s := label(v)
		if v == math.Trunc(v) {
			s = strings.TrimSuffix(s, ".00") // $10, not $10.00
		}
		ticks = append(ticks, dashTick{Value: v, Label: s})
	}
	return top, ticks
}

func compact(v float64) string {
	unit := ""
	switch {
	case v >= 1e9:
		v, unit = v/1e9, "B"
	case v >= 1e6:
		v, unit = v/1e6, "M"
	case v >= 1e3:
		v, unit = v/1e3, "k"
	}
	s := fmt.Sprintf("%.1f", v)
	if v >= 100 {
		s = fmt.Sprintf("%.0f", v)
	}
	return strings.TrimSuffix(s, ".0") + unit
}

func money(v float64) string {
	if v > 0 && v < 100 {
		return fmt.Sprintf("$%.2f", v)
	}
	return "$" + grouped(v)
}

// grouped rounds v and separates thousands with commas.
func grouped(v float64) string {
	digits := fmt.Sprintf("%.0f", v)
	var b strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func duration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}

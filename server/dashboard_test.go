package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma"
	"github.com/cheetahbyte/soma/wire"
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
	d := buildDashboard(now, 7, logs, "")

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
	if ticks := d.Chart.YTicks; len(ticks) != 3 || ticks[1].Label != "$20" || ticks[2].Label != "$40" {
		t.Errorf("y ticks = %+v", ticks)
	}
	if len(d.Chart.Bars) != 7 || len(d.Chart.Bars[6].Segs) != 1 || len(d.Chart.Bars[3].Segs) != 1 {
		t.Errorf("bars = %+v", d.Chart.Bars)
	}
	if len(d.Notes) != 1 || !strings.HasPrefix(d.Notes[0], "jace's log only reaches back") {
		t.Errorf("notes = %q", d.Notes)
	}
	if d.Period != "2 Dec – 8 Dec 2026" {
		t.Errorf("period = %q", d.Period)
	}

	mine := buildDashboard(now, 7, logs, "noah")
	if !mine.Mine || len(mine.People) != 1 || mine.People[0].Name != "noah" || mine.Tiles[0].Value != "$40.00" || len(mine.Notes) != 0 {
		t.Errorf("noah's own dashboard = %+v", mine)
	}
	if mine.People[0].Color != d.People[1].Color {
		t.Errorf("noah's color changes with the view: %s, %s", mine.People[0].Color, d.People[1].Color)
	}
}

func TestBuildDashboardEmpty(t *testing.T) {
	d := buildDashboard(time.Now(), 30, map[string][]wire.UsageEntry{"a": nil}, "")
	if d.Chart != nil || d.People != nil || d.Models != nil || d.Tiles[0].Delta != "" || d.Tiles[3].Value != "—" {
		t.Errorf("empty dashboard = %+v", d)
	}
}

func TestFormatting(t *testing.T) {
	for v, want := range map[float64]string{0: "0", 950: "950", 16_300_000: "16.3M", 409_000_000: "409M", 1_100_000_000: "1.1B"} {
		if got := compact(v); got != want {
			t.Errorf("compact(%v) = %q, want %q", v, got, want)
		}
	}
	if initials("laura-thiel") != "LT" || initials("leo") != "L" || initials("a_b.c") != "AB" {
		t.Errorf("initials = %q, %q, %q", initials("laura-thiel"), initials("leo"), initials("a_b.c"))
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

func TestDashboardHandler(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alice", "bob"} {
		if _, err := AddTestUser(root, name); err != nil {
			t.Fatal(err)
		}
	}
	log := `{"id":"x"}` + "\n" + `{"seq":1,"time":"` + time.Now().UTC().Format(time.RFC3339) + `","upstream":"chatgpt","model":"m","usage":{"input":1200,"cost":1.5}}` + "\n"
	if err := os.WriteFile(filepath.Join(UserDir(root, "bob"), "usage.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	viewer := ""
	m, err := NewMulti(MultiOptions{
		Root:            root,
		BrowserUser:     func(*http.Request) (string, error) { return viewer, nil },
		BrowserLoginURL: "/oauth/oidc/login",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(t.Context())

	get := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		return rec
	}
	if rec := get(DashboardPath); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/oauth/oidc/login?return_to=%2Fdashboard" {
		t.Fatalf("signed out: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	viewer = "alice"
	rec := get(DashboardPath + "?days=7")
	if rec.Code != http.StatusOK {
		t.Fatalf("signed in: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, s := range []string{"Signed in as alice.", `href="?days=7" aria-current="page"`, "<td>m<span class=\"up\">chatgpt</span></td>", "$1.50", "<title>bob · "} {
		if !strings.Contains(body, s) {
			t.Errorf("body lacks %q", s)
		}
	}
	if body := get(DashboardPath + "?days=5").Body.String(); !strings.Contains(body, `href="?days=30" aria-current="page"`) {
		t.Error("an unknown range does not fall back to 30 days")
	}
	body = get(DashboardPath + "?days=7&view=me").Body.String()
	for _, s := range []string{"Your usage", "You haven't used soma in the last 7 days.", `href="?days=30&view=me"`, `class="refresh" href="?days=7&view=me"`} {
		if !strings.Contains(body, s) {
			t.Errorf("own view lacks %q", s)
		}
	}
	if strings.Contains(body, "bob") {
		t.Error("own view shows another user")
	}

	if !strings.Contains(body, `<span class="avatar" title="Signed in as alice">A</span>`) {
		t.Error("no initials without a picture")
	}
	if err := SetPicture(root, "alice", "https://cdn.example/alice.png"); err != nil {
		t.Fatal(err)
	}
	rec = get(DashboardPath)
	if !strings.Contains(rec.Body.String(), `<img src="https://cdn.example/alice.png"`) || !strings.HasSuffix(rec.Header().Get("Content-Security-Policy"), "img-src https://cdn.example") {
		t.Errorf("avatar: CSP %q", rec.Header().Get("Content-Security-Policy"))
	}
	for _, path := range []string{"/dashboard/app.js", "/dashboard/scritto.js"} {
		if rec := get(path); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || rec.Body.Len() == 0 {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	noSSO, err := NewMulti(MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer noSSO.Shutdown(t.Context())
	rec = httptest.NewRecorder()
	noSSO.Handler().ServeHTTP(rec, httptest.NewRequest("GET", DashboardPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("without OIDC: %d", rec.Code)
	}
}

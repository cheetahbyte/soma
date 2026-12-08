package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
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
	if rec := get(DashboardPath + "/api"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed-out data: %d", rec.Code)
	}
	viewer = "alice"
	data := func(target string) dashboard {
		t.Helper()
		rec := get(target)
		var d dashboard
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body)
		}
		return d
	}
	d := data(DashboardPath + "/api?days=7")
	if d.Days != 7 || d.Viewer != (dashViewer{Name: "alice", Initials: "A"}) || len(d.Models) != 1 || d.Models[0].Model != "m" || d.Tiles[0].Value != "$1.50" || d.Chart.Days[6].Values["bob"] != 1.5 {
		t.Errorf("data = %+v", d)
	}
	if d := data(DashboardPath + "/api?days=5"); d.Days != 30 {
		t.Error("an unknown range does not fall back to 30 days")
	}
	if d := data(DashboardPath + "/api?days=7&view=me"); !d.Mine || len(d.People) != 0 || d.Chart != nil || d.People == nil {
		t.Errorf("own view = %+v", d)
	}

	// The page needs a build; the files around it are public.
	if rec := get(DashboardPath); rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusOK {
		t.Errorf("page with the real build: %d", rec.Code)
	}
	defer func(orig func() fs.FS) { webApp = orig }(webApp)
	webApp = func() fs.FS {
		return fstest.MapFS{"index.html": {Data: []byte("<!doctype html>app")}, "assets/app-1.js": {Data: []byte("js")}}
	}
	if rec := get(DashboardPath); rec.Code != http.StatusOK || rec.Body.String() != "<!doctype html>app" || !strings.HasSuffix(rec.Header().Get("Content-Security-Policy"), "img-src 'self'; base-uri 'none'; frame-ancestors 'none'") {
		t.Errorf("page: %d %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
	if err := SetPicture(root, "alice", "https://cdn.example/alice.png"); err != nil {
		t.Fatal(err)
	}
	if rec := get(DashboardPath); !strings.Contains(rec.Header().Get("Content-Security-Policy"), "img-src 'self' https://cdn.example;") {
		t.Errorf("avatar CSP %q", rec.Header().Get("Content-Security-Policy"))
	}
	if d := data(DashboardPath + "/api"); d.Viewer.Avatar != "https://cdn.example/alice.png" {
		t.Errorf("viewer = %+v", d.Viewer)
	}
	viewer = ""
	if rec := get(DashboardPath + "/assets/app-1.js"); rec.Code != http.StatusOK || rec.Body.String() != "js" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get(DashboardPath + "/index.html"); rec.Code != http.StatusFound {
		t.Errorf("index.html without a session: %d", rec.Code)
	}

	noSSO, err := NewMulti(MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer noSSO.Shutdown(t.Context())
	rec := httptest.NewRecorder()
	noSSO.Handler().ServeHTTP(rec, httptest.NewRequest("GET", DashboardPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("without OIDC: %d", rec.Code)
	}
}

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

	"github.com/cheetahbyte/soma/internal/dashboard"
)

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
	if rec := get(DashboardPath + "/top-models"); rec.Code != http.StatusNotFound {
		t.Fatalf("public ranking enabled by default: %d", rec.Code)
	}
	if rec := get(DashboardPath); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/oauth/oidc/login?return_to=%2Fdashboard" {
		t.Fatalf("signed out: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get(SettingsPath); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/oauth/oidc/login?return_to=%2Fdashboard%2Fsettings" {
		t.Fatalf("signed-out settings: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get(DashboardPath + "/api"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed-out data: %d", rec.Code)
	}
	viewer = "alice"
	data := func(target string) dashboard.Data {
		t.Helper()
		rec := get(target)
		var d dashboard.Data
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body)
		}
		return d
	}
	d := data(DashboardPath + "/api?days=7")
	if d.Days != 7 || d.Viewer != (dashboard.Viewer{Name: "alice", Initials: "A"}) || len(d.Models) != 1 || d.Models[0].Model != "m" || d.Tiles[0].Value != "$1.50" || d.Chart.Days[6].Values["bob"] != 1.5 {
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

func TestPublicTopModelsRanksRecentRequestsAcrossAccounts(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	for name, models := range map[string][]string{"alice": {"z", "b", "b", "c"}, "bob": {"z", "z", "d", "a", "a", "a", "a"}} {
		if _, err := AddTestUser(root, name); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		enc := json.NewEncoder(&log)
		for i, model := range models {
			at := now.Add(-71 * time.Hour)
			if model == "a" {
				at = now.Add(-73 * time.Hour)
			}
			if err := enc.Encode(map[string]any{"seq": i + 1, "time": at, "model": model, "sessionId": "private"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(UserDir(root, name), "usage.jsonl"), []byte(log.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewMulti(MultiOptions{Root: root, PublicTopModels: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(t.Context())
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", DashboardPath+"/top-models?days=90&view=me", nil))
	if rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != "*" || strings.TrimSpace(rec.Body.String()) != `{"models":["z","b","c"]}` {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

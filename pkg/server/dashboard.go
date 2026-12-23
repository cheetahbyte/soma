package server

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cheetahbyte/soma/internal/dashboard"
	"github.com/cheetahbyte/soma/pkg/wire"
	"github.com/cheetahbyte/soma/web"
)

// DashboardPath serves the instance usage dashboard to signed-in browsers,
// and SettingsPath their own account settings.
const (
	DashboardPath = "/dashboard"
	SettingsPath  = DashboardPath + "/settings"
)

// readUsageEntries reads a usage log without its lock: the log is only
// appended to or replaced by rename, so a reader sees whole lines.
func readUsageEntries(path string) ([]wire.UsageEntry, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []wire.UsageEntry
	for _, line := range bytes.Split(data, []byte("\n")) {
		var e wire.UsageEntry
		if json.Unmarshal(line, &e) == nil && e.Seq > 0 {
			out = append(out, e)
		}
	}
	return out, nil
}

// webApp is a variable so tests can serve a stand-in build.
var webApp = web.App

// dashboard serves the web app's static files to anyone, its page to a
// signed-in browser, and its data at /dashboard/api.
func (m *Multi) dashboard(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, accountAPIPath) {
		m.accountAPI(w, r)
		return
	}
	registrations := r.URL.Path == connectedRegistrationsPath
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !(registrations && r.Method == http.MethodPost) {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == DashboardPath+"/top-models" {
		if !m.o.PublicTopModels {
			http.NotFound(w, r)
			return
		}
		m.publicTopModels(w)
		return
	}
	app := webApp()
	api := r.URL.Path == DashboardPath+"/api"
	if file := strings.TrimPrefix(r.URL.Path, DashboardPath+"/"); !api && !registrations && file != r.URL.Path && file != "" && file != "index.html" {
		if f, err := fs.Stat(app, file); err == nil && !f.IsDir() {
			// Built file names carry a content hash.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, app, file)
			return
		}
	}
	if m.o.BrowserUser == nil {
		http.Error(w, "The dashboard needs a sign-in to be configured.", http.StatusNotFound)
		return
	}
	viewer, err := m.o.BrowserUser(r)
	if err != nil {
		http.Error(w, "Could not read the session", http.StatusInternalServerError)
		return
	}
	users, err := m.loadUsers()
	if err != nil {
		http.Error(w, "Could not read users.json", http.StatusInternalServerError)
		return
	}
	if _, ok := users[viewer]; !ok {
		if api || r.Method == http.MethodPost || m.o.BrowserLoginURL == "" {
			http.Error(w, "Not signed in", http.StatusUnauthorized)
			return
		}
		returnTo := DashboardPath
		if r.URL.Path == SettingsPath || registrations {
			returnTo = r.URL.Path
		}
		http.Redirect(w, r, m.o.BrowserLoginURL+"?return_to="+url.QueryEscape(returnTo), http.StatusFound)
		return
	}
	if registrations {
		m.dashboardRegistrations(w, r, viewer)
		return
	}
	if api {
		m.dashboardData(w, r, viewer, users)
		return
	}
	page, err := fs.ReadFile(app, "index.html")
	if err != nil {
		http.Error(w, "The dashboard's web app is not built: run \"bun run --cwd web build\" at the repository root, then rebuild soma.", http.StatusServiceUnavailable)
		return
	}
	imgSrc := "'self'"
	if u, err := url.Parse(users[viewer].Picture); err == nil && u.Host != "" {
		imgSrc += " https://" + u.Host
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Charts set inline styles; scripts come only from this server.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; font-src 'self'; img-src "+imgSrc+"; base-uri 'none'; frame-ancestors 'none'")
	w.Write(page)
}

func (m *Multi) dashboardData(w http.ResponseWriter, r *http.Request, viewer string, users map[string]UserRecord) {
	requested, _ := strconv.Atoi(r.URL.Query().Get("days"))
	days := dashboard.Days(requested)
	logs := map[string][]wire.UsageEntry{}
	for name := range users {
		entries, err := readUsageEntries(filepath.Join(UserDir(m.o.Root, name), "usage.jsonl"))
		if err != nil {
			http.Error(w, "Could not read a usage log", http.StatusInternalServerError)
			return
		}
		logs[name] = entries
	}
	only := ""
	if r.URL.Query().Get("view") == "me" {
		only = viewer
	}
	d := dashboard.Build(time.Now(), days, logs, only)
	d.Viewer = dashboard.Viewer{Name: viewer, Avatar: users[viewer].Picture, Initials: dashboard.Initials(viewer)}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(d)
}

// Share one log scan per minute across all visitors, regardless of query string.
type topModelsCache struct {
	mu     sync.Mutex
	until  time.Time
	models []string
	err    error
}

func (m *Multi) publicTopModels(w http.ResponseWriter) {
	c := &m.topModels
	c.mu.Lock()
	if now := time.Now(); !now.Before(c.until) {
		c.models, c.err = m.rankModels(now)
		c.until = time.Now().Add(time.Minute)
	}
	models, err := c.models, c.err
	c.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not rank models", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string][]string{"models": models})
}

func (m *Multi) rankModels(now time.Time) ([]string, error) {
	users, err := m.loadUsers()
	if err != nil {
		return nil, err
	}
	since := now.Add(-72 * time.Hour)
	counts := map[string]int{}
	for name := range users {
		entries, err := readUsageEntries(filepath.Join(UserDir(m.o.Root, name), "usage.jsonl"))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Model != "" && !e.Time.Before(since) && !e.Time.After(now) {
				counts[e.Model]++
			}
		}
	}
	models := make([]string, 0, len(counts))
	for model := range counts {
		models = append(models, model)
	}
	slices.SortFunc(models, func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	})
	return models[:min(3, len(models))], nil
}

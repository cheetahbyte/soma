package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/auth"
	_ "github.com/cheetahbyte/soma/pkg/client"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/provider"
	"github.com/cheetahbyte/soma/pkg/provider/claudecode"
	"github.com/cheetahbyte/soma/pkg/provider/openai"
	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/soma"
	testauth "github.com/cheetahbyte/soma/pkg/somatest/auth"
	testmodel "github.com/cheetahbyte/soma/pkg/somatest/model"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func serveRoot(t *testing.T, root string, o server.Options) *gateway {
	t.Helper()
	o.Root = root
	s, err := server.New(o)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(server.TokenHandler(s, token))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		h.Close()
	})
	return &gateway{s: s, srv: h}
}

func remoteUpstream(t *testing.T, g *gateway, upstream string) soma.Provider {
	t.Helper()
	pc := config.ProviderConfig{Name: "home", API: "soma", BaseURL: g.srv.URL, APIKey: token, Upstream: upstream}
	cfg := &config.Config{Root: t.TempDir(), Providers: map[string]config.ProviderConfig{pc.Name: pc}}
	p, err := provider.New(cfg, pc)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func saveLogin(t *testing.T, root string) {
	t.Helper()
	expires := time.Now().Add(time.Hour)
	if err := auth.SaveCodex(root, auth.Codex{Type: "oauth", Access: testauth.JWT("acct_test", expires), Refresh: "rt-1",
		Expires: expires.UnixMilli(), AccountID: "acct_test"}); err != nil {
		t.Fatal(err)
	}
}

func writeModels(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "models.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoginAfterStart(t *testing.T) {
	program := soma.Program
	soma.Program = "soma"
	t.Cleanup(func() { soma.Program = program })
	model := testmodel.Start([]testmodel.Step{{Text: "logged in"}})
	defer model.Close()
	root := t.TempDir()
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(model.URL)+`}}}`)
	g := serveRoot(t, root, server.Options{})
	p := remoteUpstream(t, g, "chatgpt")
	_, _, err := call(t, p, request())
	var pe *soma.ProviderError
	if !errors.As(err, &pe) || pe.Kind != soma.ErrAuth || !strings.Contains(pe.Message, "soma login codex") {
		t.Fatalf("request without a login = %v", err)
	}
	saveLogin(t, root)
	m, _, err := call(t, p, request())
	if err != nil || m.Text() != "logged in" {
		t.Fatalf("request after the login = %+v, %v", m, err)
	}
}

func TestDefaultChatGPTReportsAstraCost(t *testing.T) {
	pricingCatalog(t, http.StatusOK)
	model := testmodel.Start([]testmodel.Step{{Text: "reply", InputTokens: 1000}})
	defer model.Close()
	base := openai.DefaultCodexBaseURL
	openai.DefaultCodexBaseURL = model.URL
	t.Cleanup(func() { openai.DefaultCodexBaseURL = base })
	root := t.TempDir()
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})
	req := request()
	req.Model = "gpt-6.3-astra"
	m, _, err := call(t, remoteUpstream(t, g, "chatgpt"), req)
	if err != nil {
		t.Fatal(err)
	}
	const want = (1000*8 + 10*40) / 1e6
	if m.Usage == nil || m.Usage.Cost != want {
		t.Fatalf("remote usage = %+v, want cost %v", m.Usage, want)
	}
}

func TestNoModelsFileOffersDefaults(t *testing.T) {
	pricingCatalog(t, http.StatusOK)
	t.Setenv("PATH", t.TempDir())
	model := testmodel.Start(nil)
	defer model.Close()
	base := openai.DefaultCodexBaseURL
	openai.DefaultCodexBaseURL = model.URL
	t.Cleanup(func() { openai.DefaultCodexBaseURL = base })
	root := t.TempDir()
	g := serveRoot(t, root, server.Options{})
	info := func() (int, wire.Info) {
		res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
		var out wire.Info
		if res.StatusCode == http.StatusOK {
			if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
		}
		return res.StatusCode, out
	}
	if status, _ := info(); status != http.StatusNotFound {
		t.Fatalf("chatgpt without a login: status %d, want 404", status)
	}
	saveLogin(t, root)
	status, got := info()
	if status != http.StatusOK || len(got.Models) == 0 || got.HoldsConversation {
		t.Fatalf("chatgpt after a login: status %d, %+v", status, got)
	}
	if _, err := os.Stat(filepath.Join(root, "models.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the server wrote models.json: %v", err)
	}
}

const codexModelList = `{"models":[` +
	`{"slug":"later","context_window":272000,"max_context_window":872000,"visibility":"list","priority":3,` +
	`"supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"},{"effort":"max"}]},` +
	`{"slug":"hidden","context_window":272000,"visibility":"hide","priority":0,"supported_reasoning_levels":[{"effort":"low"}]},` +
	`{"slug":"first","context_window":500000,"max_context_window":872000,"visibility":"list","priority":1,"model_messages":{"intro":"long"},` +
	`"supported_reasoning_levels":[{"effort":"low","description":"Fast"},{"effort":"medium"},{"effort":"high"},{"effort":"xhigh"},{"effort":"max"},{"effort":"ultra"}]},` +
	`{"slug":"plain","context_window":128000,"visibility":"list","priority":2,"supported_reasoning_levels":[]}]}`

func TestInfoDiscoversVersionGatedCodexModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Observed upstream behavior: 0.169.0 omits Astra 6.3; 0.177.1 lists it.
		if r.URL.Query().Get("client_version") != "0.177.1" {
			io.WriteString(w, `{"models":[]}`)
			return
		}
		io.WriteString(w, `{"models":[{"slug":"gpt-6.3-astra","visibility":"list","context_window":272000}]}`)
	}))
	defer upstream.Close()
	root := t.TempDir()
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(upstream.URL)+`}}}`)
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})
	res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
	defer res.Body.Close()
	var info wire.Info
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || len(info.Models) != 1 || info.Models[0].ID != "gpt-6.3-astra" {
		t.Fatalf("info status %d, models %+v; want gpt-6.3-astra", res.StatusCode, info.Models)
	}
}

func TestInfoListsCodexModels(t *testing.T) {
	model := testmodel.Start(nil)
	defer model.Close()
	model.SetModels(codexModelList)
	root := t.TempDir()
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(model.URL)+`,"headers":{"X-Extra":"1"}},`+
		`"fixed":{"api":"codex","baseUrl":`+strconv.Quote(model.URL)+`,"models":[{"id":"mine"}]}}}`)
	saveLogin(t, root)
	login, _, err := auth.LoadCodex(root)
	if err != nil {
		t.Fatal(err)
	}
	g := serveRoot(t, root, server.Options{})
	info := func(upstream string) wire.Info {
		t.Helper()
		res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream="+upstream, "", strconv.Itoa(wire.Version), token)
		var out wire.Info
		if res.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(res.Body)
			t.Fatalf("info of %s: status %d, %s", upstream, res.StatusCode, body)
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	off := false
	want := []config.ModelInfo{
		{ID: "first", ContextWindow: 500000, Thinking: []string{"minimal", "low", "medium", "high", "xhigh"}, Effort: map[string]string{"minimal": "low"}},
		{ID: "plain", ContextWindow: 128000, Reasoning: &off},
		{ID: "later", ContextWindow: 272000, Thinking: []string{"medium", "high"}},
	}
	if got := info("chatgpt"); !reflect.DeepEqual(got.Models, want) || got.HoldsConversation {
		t.Fatalf("info = %+v, want models %+v", got, want)
	}
	reqs := model.ModelRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d model list requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.URL.Path != "/codex/models" || r.URL.Query().Get("client_version") != openai.CodexClientVersion {
		t.Errorf("model list request %s, want /codex/models?client_version=%s", r.URL, openai.CodexClientVersion)
	}
	for k, v := range map[string]string{"Authorization": "Bearer " + login.Access, "Chatgpt-Account-Id": "acct_test", "X-Extra": "1"} {
		if got := r.Header.Get(k); got != v {
			t.Errorf("header %s = %q, want %q", k, got, v)
		}
	}
	if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, soma.Program+"/") {
		t.Errorf("User-Agent = %q", ua)
	}
	if got := info("fixed"); len(got.Models) != 1 || got.Models[0].ID != "mine" {
		t.Errorf("explicit models: info = %+v", got)
	}
	info("chatgpt")
	if n := len(model.ModelRequests()); n != 1 || len(model.Requests()) != 0 {
		t.Errorf("%d model list requests and %d model requests after a cached list and explicit models, want 1 and 0", n, len(model.Requests()))
	}
}

func TestInfoRefreshesCodexCatalog(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		cached config.Catalog
	}{
		{"on demand", http.MethodPost, config.Catalog{Fetched: time.Now(), Models: []config.ModelInfo{{ID: "old"}}}},
		{"after fifteen minutes", http.MethodGet, config.Catalog{Fetched: time.Now().Add(-15 * time.Minute), Models: []config.ModelInfo{{ID: "old"}}}},
		{"on demand after failure", http.MethodPost, config.Catalog{Fetched: time.Now(), Error: "previous failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := testmodel.Start(nil)
			defer model.Close()
			model.SetModels(`{"models":[{"slug":"new","visibility":"list","context_window":272000}]}`)
			root := t.TempDir()
			writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(model.URL)+`}}}`)
			saveLogin(t, root)
			if err := config.SaveCatalog(root, "chatgpt", tc.cached); err != nil {
				t.Fatal(err)
			}
			g := serveRoot(t, root, server.Options{})
			if tc.method == http.MethodPost && tc.cached.Error == "" {
				res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
				var info wire.Info
				if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusOK || len(info.Models) != 1 || info.Models[0].ID != "old" {
					t.Fatalf("GET did not retain the fresh cached model: status %d, %+v", res.StatusCode, info.Models)
				}
			}
			for _, method := range []string{tc.method, http.MethodGet} {
				res := rawRequest(t, g, method, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
				var info wire.Info
				if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
					res.Body.Close()
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusOK || len(info.Models) != 1 || info.Models[0].ID != "new" {
					t.Fatalf("%s status %d, models %+v; want refreshed model", method, res.StatusCode, info.Models)
				}
			}
		})
	}
}

func TestInfoRefreshKeepsExplicitModels(t *testing.T) {
	root := t.TempDir()
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":"http://127.0.0.1:1","models":[{"id":"pinned"}]}}}`)
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})
	res := rawRequest(t, g, http.MethodPost, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
	defer res.Body.Close()
	var info wire.Info
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || len(info.Models) != 1 || info.Models[0].ID != "pinned" {
		t.Fatalf("refresh status %d, models %+v; want explicit model", res.StatusCode, info.Models)
	}
}

func TestCodexMaxContext(t *testing.T) {
	model := testmodel.Start(nil)
	model.SetModels(`{"models":[
		{"slug":"gpt-6-sol","context_window":272000,"max_context_window":872000,"visibility":"list"},
		{"slug":"gpt-6.1-sol","context_window":500000,"max_context_window":872000,"visibility":"list"},
		{"slug":"gpt-6.2-sol","context_window":500000,"max_context_window":872000,"visibility":"list"},
		{"slug":"gpt-6-astra","context_window":272000,"max_context_window":872000,"visibility":"list"},
		{"slug":"gpt-6.2-astra","context_window":272000,"max_context_window":872000,"visibility":"list"},
		{"slug":"gpt-6.3-astra","context_window":272000,"max_context_window":900000,"visibility":"list"},
		{"slug":"gpt-6-luna","context_window":272000,"max_context_window":872000,"visibility":"list"}
	]}`)
	defer model.Close()
	root := t.TempDir()
	u := strconv.Quote(model.URL)
	writeModels(t, root, `{"providers":{`+
		`"default":{"api":"codex","baseUrl":`+u+`},`+
		`"off":{"api":"codex","baseUrl":`+u+`,"maxContext":[]},`+
		`"luna":{"api":"codex","baseUrl":`+u+`,"maxContext":["gpt-6-luna"]},`+
		`"pinned":{"api":"codex","baseUrl":`+u+`,"modelOverrides":{"gpt-6.1-sol":{"contextWindow":600000}}}}}`)
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})
	for upstream, want := range map[string]map[string]int{
		"default": {
			"gpt-6-sol": 872000, "gpt-6.1-sol": 872000, "gpt-6.2-sol": 872000,
			"gpt-6-astra": 872000, "gpt-6.2-astra": 872000, "gpt-6.3-astra": 900000,
			"gpt-6-luna": 272000,
		},
		"off":    {"gpt-6.1-sol": 500000, "gpt-6-luna": 272000},
		"luna":   {"gpt-6.1-sol": 500000, "gpt-6-luna": 872000},
		"pinned": {"gpt-6.1-sol": 600000, "gpt-6-luna": 272000},
	} {
		res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream="+upstream, "", strconv.Itoa(wire.Version), token)
		var out wire.Info
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("info of %s: status %d, %v", upstream, res.StatusCode, err)
		}
		got := map[string]int{}
		for _, m := range out.Models {
			got[m.ID] = m.ContextWindow
		}
		for id, window := range want {
			if got[id] != window {
				t.Errorf("%s: %s context window %d, want %d", upstream, id, got[id], window)
			}
		}
	}
}

func TestSomaUpstreamRefused(t *testing.T) {
	var mu sync.Mutex
	reached := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()
	g := startGateway(t, config.ProviderConfig{API: "soma", BaseURL: target.URL, APIKey: token, Upstream: "other"}, server.Options{})
	p, _, _ := remote(t, g, token)
	_, _, err := call(t, p, request())
	var pe *soma.ProviderError
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest || !strings.Contains(pe.Message, "soma") {
		t.Fatalf("stream to a soma upstream = %v", err)
	}
	res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream=test", "", strconv.Itoa(wire.Version), token)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("info of a soma upstream: status %d", res.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if reached != 0 {
		t.Fatalf("the server forwarded %d requests to another soma server", reached)
	}
}

func realPath(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClaudeRunsInWorkDir(t *testing.T) {
	c := newClaude(t, `{}`)
	g := startGateway(t, c.config(), server.Options{})
	p, _, _ := remote(t, g, token)
	if _, _, err := call(t, p, request()); err != nil {
		t.Fatal(err)
	}
	starts := c.starts(t)
	want := filepath.Join(realPath(t, g.cfg.Root), "claude-work")
	if len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	if starts[0].Cwd == "" || realPath(t, starts[0].Cwd) != want {
		t.Fatalf("claude ran in %s, want %s", starts[0].Cwd, want)
	}
}

func TestSecretsNotInChild(t *testing.T) {
	t.Setenv("SOMA_TOKEN", "server-token")
	t.Setenv("TS_AUTHKEY", "tailnet-key")
	c := newClaude(t, `{}`)
	startGateway(t, c.config(), server.Options{})
	g := startGateway(t, c.config(), server.Options{})
	p, _, _ := remote(t, g, token)
	if _, _, err := call(t, p, request()); err != nil {
		t.Fatal(err)
	}
	starts := c.starts(t)
	if len(starts) != 1 || len(starts[0].Env) == 0 {
		t.Fatalf("starts = %+v", starts)
	}
	for _, name := range []string{"SOMA_TOKEN", "TS_AUTHKEY"} {
		if slices.Contains(starts[0].Env, name) {
			t.Errorf("the claude child received %s", name)
		}
		if n := len(slices.DeleteFunc(slices.Clone(claudecode.StripEnv), func(s string) bool { return s != name })); n > 1 {
			t.Errorf("claudecode.StripEnv holds %s %d times after two servers", name, n)
		}
	}
}

// touch marks models.json as changed without depending on the clock's
// resolution.
func touch(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "models.json")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	later := fi.ModTime().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestReloadKeepsHeldProcess(t *testing.T) {
	c := newClaude(t, `{}`)
	g := startGateway(t, c.config(), server.Options{})
	p, _, _ := remote(t, g, token)
	req := request()
	first, _, err := call(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	touch(t, g.cfg.Root)
	req.Messages = append(req.Messages, stamped(first), userMessage("again"))
	if _, _, err := call(t, p, req); err != nil {
		t.Fatal(err)
	}
	other := request()
	other.SessionID = "other"
	if _, _, err := call(t, p, other); err != nil {
		t.Fatal(err)
	}
	starts := c.starts(t)
	if len(starts) != 2 || resumes(starts[1]) {
		t.Fatalf("a reload must keep the held process of a run; starts = %+v", starts)
	}
	touch(t, g.cfg.Root)
	res := rawRequest(t, g, http.MethodPost, "/v1/endrun", `{"upstream":"test","sessionId":"session"}`, strconv.Itoa(wire.Version), token)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("endrun status %d", res.StatusCode)
	}
	waitGone(t, starts[0].Pid, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if running(starts[1].Pid) {
		t.Fatal("Shutdown left the process of a run started before a reload")
	}
}

func TestReloadKeepsAbandonMark(t *testing.T) {
	c := newClaude(t, `{"turns":[[{"text":["first"]}],[{"text":["par"],"hang":true}]]}`)
	g := startGateway(t, c.config(), server.Options{})
	p, _, _ := remote(t, g, token)
	req := request()
	first, _, err := call(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, stamped(first), userMessage("continue"))
	dropStream(t, g, req, "par")
	touch(t, g.cfg.Root)
	retry, _, err := call(t, p, req)
	if err != nil || retry.Text() != "ok" {
		t.Fatalf("retry = %+v, %v", retry, err)
	}
	starts := c.starts(t)
	if len(starts) != 2 || resumes(starts[1]) {
		t.Fatalf("a reload must not let the retry of an abandoned run resume it; starts = %+v", starts)
	}
}

func TestInfoCanceledClientDoesNotPoisonCatalog(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"models":[{"slug":"gpt-6.3-astra","visibility":"list","context_window":272000}]}`)
	}))
	defer upstream.Close()

	root := t.TempDir()
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+strconv.Quote(upstream.URL)+`}}}`)
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.srv.URL+"/v1/info?upstream=chatgpt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	req.Header.Set("Authorization", "Bearer "+token)

	done := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if res != nil {
			res.Body.Close()
		}
		done <- err
	}()

	<-started
	cancel()
	if err := <-done; err == nil {
		t.Fatal("first request succeeded after cancel; want client cancel error")
	}
	close(release)

	res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream=chatgpt", "", strconv.Itoa(wire.Version), token)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("second GET /v1/info status %d (%s); canceled client poisoned catalog cache", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var info wire.Info
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 1 || info.Models[0].ID != "gpt-6.3-astra" {
		t.Fatalf("models = %+v, want gpt-6.3-astra", info.Models)
	}
}

func TestInfoFetchesDifferentUpstreamsConcurrently(t *testing.T) {
	arrived := make(chan struct{}, 2)
	both := make(chan struct{})
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
			http.Error(w, "timed out waiting for concurrent upstream fetch", http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"models":[{"slug":"gpt-6.3-astra","visibility":"list","context_window":272000}]}`)
	}))
	defer upstream.Close()
	go func() {
		<-arrived
		<-arrived
		once.Do(func() { close(both) })
	}()

	root := t.TempDir()
	u := strconv.Quote(upstream.URL)
	writeModels(t, root, `{"providers":{"chatgpt":{"api":"codex","baseUrl":`+u+`},"melious":{"api":"codex","baseUrl":`+u+`}}}`)
	saveLogin(t, root)
	g := serveRoot(t, root, server.Options{})

	var wg sync.WaitGroup
	errs := make(chan string, 2)
	for _, name := range []string{"chatgpt", "melious"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			res := rawRequest(t, g, http.MethodGet, "/v1/info?upstream="+name, "", strconv.Itoa(wire.Version), token)
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(res.Body)
				errs <- name + ": status " + strconv.Itoa(res.StatusCode) + " " + strings.TrimSpace(string(body))
			}
		}(name)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

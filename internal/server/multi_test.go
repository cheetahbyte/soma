package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/internal/auth"
	"github.com/cheetahbyte/soma/internal/server"
	"github.com/cheetahbyte/soma/internal/trace"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/provider"
	"github.com/cheetahbyte/soma/pkg/soma"
	testmodel "github.com/cheetahbyte/soma/pkg/somatest/model"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func TestUserStoreLifecycle(t *testing.T) {
	root := t.TempDir()

	for _, bad := range []string{"", ".", "..", "Alice", "-alice", "a/b", "a b", strings.Repeat("a", 65)} {
		if server.ValidUsername(bad) {
			t.Errorf("ValidUsername(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"a", "alice", "user-1", "user_2", "0abc"} {
		if !server.ValidUsername(good) {
			t.Errorf("ValidUsername(%q) = false, want true", good)
		}
	}

	if _, err := server.AddTestUser(root, "alice"); err != nil {
		t.Fatalf("AddTestUser(alice): %v", err)
	}
	if _, err := server.AddTestUser(root, "bob"); err != nil {
		t.Fatalf("AddTestUser(bob): %v", err)
	}

	fi, err := os.Stat(server.UsersPath(root))
	if err != nil {
		t.Fatalf("stat users.json: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("users.json perm = %o, want 0600", perm)
	}

	list, err := server.ListUsers(root)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(list) != 2 || list[0].Name != "alice" || list[1].Name != "bob" {
		t.Fatalf("ListUsers = %+v, want [alice bob]", list)
	}

	// Remove without purge keeps directory.
	if err := server.RemoveUser(root, "alice", false); err != nil {
		t.Fatalf("RemoveUser(alice, false): %v", err)
	}
	if _, err := os.Stat(server.UserDir(root, "alice")); err != nil {
		t.Errorf("alice dir removed without --purge: %v", err)
	}

	// Remove with purge deletes directory.
	if err := server.RemoveUser(root, "bob", true); err != nil {
		t.Fatalf("RemoveUser(bob, true): %v", err)
	}
	if _, err := os.Stat(server.UserDir(root, "bob")); !os.IsNotExist(err) {
		t.Errorf("bob dir still exists after --purge: %v", err)
	}
}

type recordingExporter struct {
	mu    sync.Mutex
	spans []trace.Span
}

func (e *recordingExporter) ExportAsync(spans []trace.Span) {
	e.mu.Lock()
	e.spans = append(e.spans, spans...)
	e.mu.Unlock()
}

func (e *recordingExporter) Wait(context.Context) error { return nil }

func (e *recordingExporter) snapshot() []trace.Span {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]trace.Span(nil), e.spans...)
}

func TestMultiUserIsolationAndHotReload(t *testing.T) {
	// Upstream fake that records the Authorization header per request.
	var authMu sync.Mutex
	var seenAuth []string
	tm := testmodel.Start([]testmodel.Step{
		{Text: "hello alice"},
		{Text: "hello bob"},
		{Text: "hello alice again"},
	})
	defer tm.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		authMu.Unlock()
		resp, err := http.NewRequestWithContext(r.Context(), r.Method, tm.URL+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.Header = r.Header.Clone()
		out, err := http.DefaultClient.Do(resp)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer out.Body.Close()
		for k, vs := range out.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(out.StatusCode)
		_, _ = io.Copy(w, out.Body)
	}))
	defer upstream.Close()

	root := t.TempDir()
	// Shared base models.json without hardcoded apiKey (each user provides their own in auth.json).
	baseModels := map[string]any{
		"providers": map[string]any{
			"fake": map[string]any{
				"api":     "openai-responses",
				"baseUrl": upstream.URL,
				"models":  []map[string]any{{"id": "m1", "contextWindow": 8000}},
			},
		},
	}
	b, _ := json.Marshal(baseModels)
	if err := os.WriteFile(filepath.Join(root, "models.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	aliceTok, err := server.AddTestUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err := server.AddTestUser(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveAPIKey(server.UserDir(root, "alice"), "fake", "alice-secret-key"); err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveAPIKey(server.UserDir(root, "bob"), "fake", "bob-secret-key"); err != nil {
		t.Fatal(err)
	}

	exp := &recordingExporter{}
	multi, err := server.NewMulti(server.MultiOptions{Root: root, Exporter: exp})
	if err != nil {
		t.Fatalf("NewMulti: %v", err)
	}
	defer multi.Shutdown(context.Background())
	ts := httptest.NewServer(multi.Handler())
	defer ts.Close()

	// Helper to build a soma client provider for a user token.
	makeClient := func(tok string) soma.Provider {
		cfg := &config.Config{Root: t.TempDir()}
		p, err := provider.New(cfg, config.ProviderConfig{
			Name:     "remote",
			API:      "soma",
			BaseURL:  ts.URL,
			APIKey:   tok,
			Upstream: "fake",
		})
		if err != nil {
			t.Fatalf("provider.New: %v", err)
		}
		return p
	}

	// 1. Alice and Bob each stream through the shared base provider using their own auth.json key.
	aliceProv := makeClient(aliceTok)
	bobProv := makeClient(bobTok)

	msgA, err := aliceProv.Stream(context.Background(), soma.Request{
		Model:    "m1",
		Messages: []soma.Message{{Role: soma.RoleUser, Blocks: []soma.Block{{Type: soma.BlockText, Text: "hi"}}}},
	}, nil)
	if err != nil || msgA.Text() != "hello alice" {
		t.Fatalf("alice stream = %q, %v", msgA.Text(), err)
	}

	msgB, err := bobProv.Stream(context.Background(), soma.Request{
		Model:    "m1",
		Messages: []soma.Message{{Role: soma.RoleUser, Blocks: []soma.Block{{Type: soma.BlockText, Text: "hi"}}}},
	}, nil)
	if err != nil || msgB.Text() != "hello bob" {
		t.Fatalf("bob stream = %q, %v", msgB.Text(), err)
	}

	authMu.Lock()
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer alice-secret-key" || seenAuth[1] != "Bearer bob-secret-key" {
		t.Fatalf("upstream auth headers = %v, want [Bearer alice-secret-key Bearer bob-secret-key]", seenAuth)
	}
	authMu.Unlock()

	// 2. Verify soma.user trace attribute recorded for alice and bob.
	spans := exp.snapshot()
	gotUsers := map[string]bool{}
	for _, sp := range spans {
		for _, a := range sp.Attrs {
			if a.Key == trace.AttrSomaUser {
				if s, ok := a.Value.(string); ok {
					gotUsers[s] = true
				}
			}
		}
	}
	if !gotUsers["alice"] || !gotUsers["bob"] {
		t.Fatalf("traced soma.user values = %v, want both alice and bob", gotUsers)
	}

	// 3. Cross-user artifact isolation: Alice uploads an artifact; Bob gets 404.
	reqDo := func(method, path, tok string, body []byte) *http.Response {
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := reqDo(http.MethodPut, "/v1/artifacts/task1/out.txt", aliceTok, []byte("alice-only"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("alice PUT artifact status = %d, want 204", resp.StatusCode)
	}
	resp = reqDo(http.MethodGet, "/v1/artifacts/task1/out.txt", bobTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob GET alice artifact status = %d, want 404", resp.StatusCode)
	}

	// 4. Invalid token is rejected with 401.
	resp = reqDo(http.MethodGet, "/v1/upstreams", "wrong-token", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", resp.StatusCode)
	}

	// 5. Hot reload: revoke Alice's token and mint another -> old token fails, new token succeeds.
	time.Sleep(10 * time.Millisecond) // ensure mtime advances on coarse filesystems
	aliceDir := server.UserDir(root, "alice")
	toks, err := server.ListTokens(aliceDir)
	if err != nil || len(toks) != 1 {
		t.Fatalf("alice tokens = %+v, %v", toks, err)
	}
	if err := server.RevokeToken(aliceDir, toks[0].ID); err != nil {
		t.Fatal(err)
	}
	_, aliceTok2, err := server.MintToken(aliceDir, "test", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	resp = reqDo(http.MethodGet, "/v1/upstreams", aliceTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", resp.StatusCode)
	}
	aliceProv2 := makeClient(aliceTok2)
	msgA2, err := aliceProv2.Stream(context.Background(), soma.Request{
		Model:    "m1",
		Messages: []soma.Message{{Role: soma.RoleUser, Blocks: []soma.Block{{Type: soma.BlockText, Text: "hi"}}}},
	}, nil)
	if err != nil || msgA2.Text() != "hello alice again" {
		t.Fatalf("alice rotated stream = %q, %v", msgA2.Text(), err)
	}

	// 6. Hot reload: remove Bob -> Bob's token is rejected immediately.
	time.Sleep(10 * time.Millisecond)
	if err := server.RemoveUser(root, "bob", false); err != nil {
		t.Fatal(err)
	}
	_, err = bobProv.Stream(context.Background(), soma.Request{
		Model:    "m1",
		Messages: []soma.Message{{Role: soma.RoleUser, Blocks: []soma.Block{{Type: soma.BlockText, Text: "hi"}}}},
	}, nil)
	var pe *soma.ProviderError
	if !errors.As(err, &pe) || pe.Kind != soma.ErrAuth {
		t.Fatalf("removed user error = %v, want ProviderError(ErrAuth)", err)
	}
}

func TestMultiAuthenticationGuardsEveryRoute(t *testing.T) {
	root := t.TempDir()
	if _, err := server.AddTestUser(root, "alice"); err != nil {
		t.Fatal(err)
	}
	// A root token left in users.json by an earlier version grants nothing.
	const oldRootToken = "old-root-token"
	data, err := os.ReadFile(server.UsersPath(root))
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"created"`), []byte(`"tokenHash": "`+server.HashToken(oldRootToken)+`", "created"`), 1)
	if err := os.WriteFile(server.UsersPath(root), data, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := server.NewMulti(server.MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	ts := httptest.NewServer(m.Handler())
	defer ts.Close()
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/v1/stream"},
		{http.MethodGet, "/v1/info?upstream=test"},
		{http.MethodPost, "/v1/info?upstream=test"},
		{http.MethodPost, "/v1/endrun"},
		{http.MethodPost, "/v1/abort"},
		{http.MethodPut, "/v1/blobs/hash"},
		{http.MethodGet, "/v1/usage"},
		{http.MethodGet, "/v1/whoami"},
		{http.MethodPost, "/v1/tokens"},
	} {
		for _, tok := range []string{"", "wrong", oldRootToken} {
			req, _ := http.NewRequest(route.method, ts.URL+route.path, strings.NewReader(`{}`))
			if tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			req.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s with %q: status %d", route.method, route.path, tok, resp.StatusCode)
			}
		}
	}
}

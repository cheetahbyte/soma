package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type versionMetadata struct {
	status int
	body   string
}

func versionServer(t *testing.T, initial versionMetadata) *atomic.Value {
	t.Helper()
	var metadata atomic.Value
	metadata.Store(initial)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := metadata.Load().(versionMetadata)
		w.WriteHeader(m.status)
		fmt.Fprint(w, m.body)
	}))
	oldURL := DefaultCodexVersionURL
	DefaultCodexVersionURL = srv.URL
	t.Cleanup(func() {
		DefaultCodexVersionURL = oldURL
		srv.Close()
	})
	return &metadata
}

func stableMetadata(version string) versionMetadata {
	return versionMetadata{http.StatusOK, fmt.Sprintf(`{"name":"@openai/codex","version":%q}`, version)}
}

func resetSharedVersions(t *testing.T) {
	t.Helper()
	codexVersions.mu.Lock()
	oldVersion := codexVersions.version
	codexVersions.version = ""
	codexVersions.mu.Unlock()
	t.Cleanup(func() {
		codexVersions.mu.Lock()
		codexVersions.version = oldVersion
		codexVersions.mu.Unlock()
	})
}

func TestCodexVersionChecksLatestOnEachFetch(t *testing.T) {
	metadata := versionServer(t, stableMetadata("0.176.0"))
	var cache codexVersionCache
	if got := cache.resolve(context.Background()); got != "0.176.0" {
		t.Fatalf("resolved version = %q", got)
	}
	metadata.Store(stableMetadata("0.178.0"))
	if got := cache.resolve(context.Background()); got != "0.178.0" {
		t.Fatalf("refreshed version = %q", got)
	}
}

func TestCodexVersionFallsBackOnInvalidMetadata(t *testing.T) {
	cases := map[string]versionMetadata{
		"HTTP error":      {http.StatusServiceUnavailable, `unavailable`},
		"invalid JSON":    {http.StatusOK, `{`},
		"wrong package":   {http.StatusOK, `{"name":"codex","version":"0.178.0"}`},
		"missing version": {http.StatusOK, `{"name":"@openai/codex"}`},
		"prerelease":      stableMetadata("0.178.0-beta.1"),
		"build metadata":  stableMetadata("0.178.0+build"),
		"prefix":          stableMetadata("v0.178.0"),
		"leading zero":    stableMetadata("0.0178.0"),
		"incomplete":      stableMetadata("0.178"),
		"whitespace":      stableMetadata("0.178.0\n"),
		"trailing JSON":   {http.StatusOK, stableMetadata("0.178.0").body + `{}`},
		"oversized":       {http.StatusOK, stableMetadata("0.178.0").body + strings.Repeat(" ", maxCodexVersionBytes)},
	}
	for name, metadata := range cases {
		t.Run(name, func(t *testing.T) {
			versionServer(t, metadata)
			var cache codexVersionCache
			if got := cache.resolve(context.Background()); got != CodexClientVersion {
				t.Fatalf("fallback = %q, want %q", got, CodexClientVersion)
			}
		})
	}
}

func TestCodexVersionPreservesLastSuccessAfterFailure(t *testing.T) {
	metadata := versionServer(t, stableMetadata("0.176.0"))
	var cache codexVersionCache
	cache.resolve(context.Background())
	metadata.Store(versionMetadata{http.StatusBadGateway, "unavailable"})
	if got := cache.resolve(context.Background()); got != "0.176.0" {
		t.Fatalf("last good version = %q", got)
	}
}

func TestCodexVersionRecoversImmediatelyAfterFailure(t *testing.T) {
	metadata := versionServer(t, versionMetadata{http.StatusBadGateway, "unavailable"})
	var cache codexVersionCache
	cache.resolve(context.Background())
	metadata.Store(stableMetadata("0.178.0"))
	if got := cache.resolve(context.Background()); got != "0.178.0" {
		t.Fatalf("version after recovery = %q", got)
	}
}

type versionTestTokens struct{}

func (versionTestTokens) Token(context.Context, string) (string, string, error) {
	return "secret-token", "secret-account", nil
}

func TestCodexModelsSendsResolvedVersionWithoutLeakingHeaders(t *testing.T) {
	metadataRequests := make(chan http.Header, 4)
	var metadataVersion atomic.Value
	metadataVersion.Store("0.176.0")
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metadataRequests <- r.Header.Clone()
		fmt.Fprint(w, stableMetadata(metadataVersion.Load().(string)).body)
	}))
	defer metadata.Close()
	old := DefaultCodexVersionURL
	DefaultCodexVersionURL = metadata.URL
	defer func() { DefaultCodexVersionURL = old }()
	resetSharedVersions(t)

	modelRequests := make(chan *http.Request, 2)
	models := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelRequests <- r.Clone(context.Background())
		fmt.Fprint(w, `{"models":[{"slug":"test-model","visibility":"list"}]}`)
	}))
	defer models.Close()
	for _, version := range []string{"0.176.0", "0.178.0"} {
		metadataVersion.Store(version)
		client := NewCodex("test", models.URL, versionTestTokens{}, map[string]string{"X-Provider-Secret": "secret-header"}, nil)
		listed, err := client.codexModels(context.Background(), nil)
		if err != nil || len(listed) != 1 || listed[0].ID != "test-model" {
			t.Fatalf("models = %v, error = %v", listed, err)
		}
		r := <-modelRequests
		if got := r.URL.Query().Get("client_version"); got != version {
			t.Fatalf("model request version = %q, want %q", got, version)
		}
		if r.Header.Get("Authorization") != "Bearer secret-token" || r.Header.Get("X-Provider-Secret") != "secret-header" {
			t.Fatal("model request lost provider credentials or headers")
		}
		h := <-metadataRequests
		for _, key := range []string{"Authorization", "chatgpt-account-id", "X-Provider-Secret", "originator", "OpenAI-Beta", "session-id"} {
			if h.Get(key) != "" {
				t.Errorf("metadata request leaked %s", key)
			}
		}
	}
}

func TestCodexModelsKeepsResolvedVersionAcrossAuthRetry(t *testing.T) {
	metadata := versionServer(t, stableMetadata("0.176.0"))
	resetSharedVersions(t)
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("client_version"); got != "0.176.0" {
			t.Errorf("request version = %q, want original resolved version", got)
		}
		if attempts.Add(1) == 1 {
			metadata.Store(stableMetadata("0.178.0"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"models":[{"slug":"retry-model","visibility":"list"}]}`)
	}))
	defer srv.Close()
	client := NewCodex("test", srv.URL, versionTestTokens{}, nil, nil)
	listed, err := client.codexModels(context.Background(), nil)
	if err != nil || len(listed) != 1 || listed[0].ID != "retry-model" {
		t.Fatalf("models after auth retry = %v, error = %v", listed, err)
	}
}

func TestCodexVersionTimesOutSlowMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	old := DefaultCodexVersionURL
	DefaultCodexVersionURL = srv.URL
	defer func() { DefaultCodexVersionURL = old }()
	var cache codexVersionCache
	start := time.Now()
	if got := cache.resolve(context.Background()); got != CodexClientVersion {
		t.Fatalf("timeout fallback = %q", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("metadata timeout took %v", elapsed)
	}
}

package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// DefaultCodexVersionURL is a variable so that test builds can use local metadata.
var DefaultCodexVersionURL = "https://registry.npmjs.org/@openai/codex/latest"

const maxCodexVersionBytes = 1 << 20

// Discovery never uses the provider's authenticated client or headers.
var codexVersionHTTPClient = &http.Client{Timeout: 2 * time.Second}
var codexVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var codexVersions codexVersionCache

type codexVersionCache struct {
	mu      sync.Mutex
	version string
}

func (c *codexVersionCache) resolve(ctx context.Context) string {
	// Catalog caching owns freshness; each fetch checks npm once. Serialize
	// lookups so failures safely reuse the last success across clients.
	c.mu.Lock()
	defer c.mu.Unlock()
	if version := fetchCodexVersion(ctx); version != "" {
		c.version = version
	}
	if c.version != "" {
		return c.version
	}
	return CodexClientVersion
}

func fetchCodexVersion(ctx context.Context) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, DefaultCodexVersionURL, nil)
	if err != nil {
		return ""
	}
	resp, err := codexVersionHTTPClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCodexVersionBytes+1))
	if err != nil || len(data) > maxCodexVersionBytes {
		return ""
	}
	var metadata struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &metadata) != nil || metadata.Name != "@openai/codex" || !codexVersionPattern.MatchString(metadata.Version) {
		return ""
	}
	return metadata.Version
}

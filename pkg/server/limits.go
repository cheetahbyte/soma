package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cheetahbyte/soma/pkg/provider/claudecode"
	"github.com/cheetahbyte/soma/pkg/soma"
)

const (
	limitTTL           = 15 * time.Minute
	limitCheckInterval = 5 * time.Minute
)

var limitName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type limitSnapshot struct {
	API string `json:"api"`
	soma.LimitWindow
	ObservedAt int64 `json:"observedAt"`
}

type limitKey struct{ api, account, name string }
type limitCache map[limitKey]limitSnapshot

func (c limitCache) record(api string, now int64, windows ...soma.LimitWindow) {
	for _, w := range windows {
		if !limitName.MatchString(w.Name) || !(0 <= w.UsedPercent && w.UsedPercent <= 100) || w.WindowMinutes <= 0 || w.ResetsAt <= now {
			continue
		}
		key := limitKey{api, w.Account, w.Name}
		if now >= c[key].ObservedAt {
			c[key] = limitSnapshot{api, w, now}
		}
	}
}

func (c limitCache) snapshot(now int64) []limitSnapshot {
	out := make([]limitSnapshot, 0, len(c))
	for key, entry := range c {
		if entry.ResetsAt <= now || now-entry.ObservedAt >= int64(limitTTL/time.Second) {
			delete(c, key)
			continue
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b limitSnapshot) int {
		if a.API != b.API {
			return strings.Compare(a.API, b.API)
		}
		if a.Account != b.Account {
			return strings.Compare(a.Account, b.Account)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func (s *Server) withLimits(ctx context.Context, upstream, api string, p soma.Provider) context.Context {
	if !(upstream == "chatgpt" && api == "codex" || upstream == "claude" && api == "claude-code") {
		return ctx
	}
	return soma.WithLimitReporter(ctx, func(windows ...soma.LimitWindow) {
		s.mu.Lock()
		defer s.mu.Unlock()
		// An active run can retain its previous provider across a login change.
		if s.providers[upstream] != p {
			return
		}
		if s.limits == nil {
			s.limits = make(limitCache)
		}
		s.limits.record(api, time.Now().Unix(), windows...)
	})
}

// Claude's stream often reports status without utilization. Probe at most
// once per account every five minutes, outside the inference locks.
func (s *Server) refreshClaudeLimits(ctx context.Context) {
	if s.o.ClaudeConfigDir == "" {
		return
	}
	s.loadMu.Lock()
	pc := s.cfg.Providers["claude"]
	stamp := s.stamp
	if pc.API != "claude-code" || pc.Command != "" || time.Now().Before(s.nextClaudeCheck) || readStamp(s.o.Root, s.o.BaseModelsRoot) != stamp {
		s.loadMu.Unlock()
		return
	}
	s.nextClaudeCheck = time.Now().Add(limitCheckInterval)
	s.loadMu.Unlock()
	accounts, err := claudecode.Accounts(s.o.Root, s.o.ClaudeConfigDir, pc.Accounts)
	if err != nil {
		return
	}
	accounts = claudecode.LoggedIn(accounts)
	found := make([][]soma.LimitWindow, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() {
			found[i] = claudecode.SubscriptionLimits(ctx, a.Dir)
			for j := range found[i] {
				found[i][j].Account = a.Name
			}
		})
	}
	wg.Wait()
	windows := slices.Concat(found...)
	if len(windows) == 0 {
		return
	}
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	if stamp != s.stamp {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits == nil {
		s.limits = make(limitCache)
	}
	s.limits.record("claude-code", time.Now().Unix(), windows...)
}

// Response headers only cover accounts in use. Ask ChatGPT directly at most
// once per account every five minutes, outside the inference locks.
func (s *Server) refreshCodexLimits(ctx context.Context) {
	// A token refresh rewrites auth.json, which drops the provider and its
	// readings; the second pass asks again with the reloaded login.
	for range 2 {
		p, _, pc, _, err := s.upstream("chatgpt")
		if err != nil || pc.API != "codex" {
			return
		}
		r, ok := p.(interface{ RefreshLimits(context.Context) error })
		if !ok {
			return
		}
		s.loadMu.Lock()
		if time.Now().Before(s.nextCodexCheck) {
			s.loadMu.Unlock()
			return
		}
		s.nextCodexCheck = time.Now().Add(limitCheckInterval)
		stamp := s.stamp
		s.loadMu.Unlock()
		rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err = r.RefreshLimits(s.withLimits(rctx, "chatgpt", pc.API, p))
		cancel()
		if err != nil {
			log.Printf("soma: reading ChatGPT limits: %v", err)
		}
		if readStamp(s.o.Root, s.o.BaseModelsRoot) == stamp {
			return
		}
	}
}

func (s *Server) getLimits(w http.ResponseWriter, r *http.Request) {
	s.refreshCodexLimits(r.Context())
	s.refreshClaudeLimits(r.Context())
	s.loadMu.Lock()
	current := readStamp(s.o.Root, s.o.BaseModelsRoot) == s.stamp
	s.mu.Lock()
	if !current {
		s.limits = nil
	}
	limits := s.limits.snapshot(time.Now().Unix())
	s.mu.Unlock()
	s.loadMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Limits []limitSnapshot `json:"limits"`
	}{limits})
}

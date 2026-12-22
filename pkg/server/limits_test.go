package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

type reportingProvider struct{ window soma.LimitWindow }

func (p *reportingProvider) Stream(ctx context.Context, _ soma.Request, _ func(soma.Delta)) (soma.Message, error) {
	soma.ReportLimits(ctx, p.window)
	return soma.Message{}, nil
}

func limitsServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(Options{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Shutdown(context.Background()) })
	return s
}

func limitsRequest(t *testing.T, s *Server, method, path, body string) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	w := httptest.NewRecorder()
	s.handle(w, req)
	if w.Code != 200 {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return strings.TrimSpace(w.Body.String())
}

func TestLimitsReadClaudeWeeklyUsageWithoutInference(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
[ "$CLAUDE_CONFIG_DIR" -ef . ] || exit 1
read -r request
case "$request" in
 *'"type":"control_request"'*'"subtype":"get_usage"'*'"skip_behaviors":true'*) ;;
 *) exit 1;;
esac
printf '%s\n' '{"type":"control_response","response":{"request_id":"usage-check","subtype":"success","response":{"rate_limits_available":true,"rate_limits":{"five_hour":null,"seven_day":{"utilization":33,"utilization_precise":32.5,"resets_at":"2099-12-15T12:59:59.655586+00:00"}}}}}'
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Root: t.TempDir(), ClaudeConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown(context.Background())
	body := limitsRequest(t, s, "GET", "/v1/limits", "")
	var got struct{ Limits []limitSnapshot }
	if json.Unmarshal([]byte(body), &got) != nil || len(got.Limits) != 1 {
		t.Fatalf("want weekly only, got %s", body)
	}
	l := got.Limits[0]
	if l.API != "claude-code" || l.Name != "secondary" || l.UsedPercent != 32.5 || l.WindowMinutes != 10080 || l.ResetsAt != time.Date(2099, 12, 15, 12, 59, 59, 0, time.UTC).Unix() {
		t.Fatal(l)
	}
}

func TestLimitsReadEveryClaudeAccount(t *testing.T) {
	bin, root := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$CLAUDE_CONFIG_DIR" in */second) used=80;; *) used=20;; esac
printf '{"type":"control_response","response":{"request_id":"usage-check","subtype":"success","response":{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":%s,"resets_at":"2099-12-15T12:59:59Z"}}}}}\n' "$used"
`
	models := `{"providers":{"claude":{"api":"claude-code","accounts":["second","never-logged-in"]}}}`
	def := filepath.Join(root, "claude-config")
	for _, d := range []string{def, filepath.Join(root, "claude-accounts", "second")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700), os.WriteFile(filepath.Join(root, "models.json"), []byte(models), 0o600)); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Root: root, ClaudeConfigDir: def})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown(context.Background())
	body := limitsRequest(t, s, "GET", "/v1/limits", "")
	var got struct{ Limits []limitSnapshot }
	if json.Unmarshal([]byte(body), &got) != nil || len(got.Limits) != 2 ||
		got.Limits[0].Account != "" || got.Limits[0].UsedPercent != 20 || got.Limits[1].Account != "second" || got.Limits[1].UsedPercent != 80 {
		t.Fatalf("limits = %s", body)
	}
}

func TestLimitsExposeOnlyDefaultSubscriptionStreams(t *testing.T) {
	s := limitsServer(t)
	now := time.Now().Unix()
	for name, api := range map[string]string{"chatgpt": "codex", "claude": "claude-code", "work": "codex", "personal": "claude-code"} {
		s.cfg.Providers[name] = config.ProviderConfig{Name: name, API: api}
		s.providers[name] = &reportingProvider{soma.LimitWindow{Name: name + "_window", UsedPercent: 23.4, WindowMinutes: 300, ResetsAt: now + 3600}}
		limitsRequest(t, s, "POST", "/v1/stream", `{"upstream":"`+name+`","request":{"model":"test"}}`)
	}
	body := limitsRequest(t, s, "GET", "/v1/limits", "")
	var got struct {
		Limits []struct {
			API, Name            string
			UsedPercent          float64
			WindowMinutes        int
			ResetsAt, ObservedAt int64
		}
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Limits) != 2 {
		t.Fatalf("limits: %s (%v)", body, err)
	}
	want := map[string]string{"codex": "chatgpt_window", "claude-code": "claude_window"}
	for _, w := range got.Limits {
		if want[w.API] != w.Name || w.UsedPercent != 23.4 || w.WindowMinutes != 300 || w.ResetsAt != now+3600 || w.ObservedAt < now || w.ObservedAt > time.Now().Unix() {
			t.Fatalf("unexpected limit: %+v", w)
		}
		delete(want, w.API)
	}
}

func TestLimitsAreLocalToEachServer(t *testing.T) {
	s := limitsServer(t)
	p := &reportingProvider{}
	s.providers["claude"] = p
	soma.ReportLimits(s.withLimits(t.Context(), "claude", "claude-code", p), soma.LimitWindow{Name: "primary", WindowMinutes: 300, ResetsAt: time.Now().Unix() + 100})
	if got := limitsRequest(t, limitsServer(t), "GET", "/v1/limits", ""); got != `{"limits":[]}` {
		t.Fatal(got)
	}
}

func TestLimitCacheKeepsLatestValidObservationPerWindow(t *testing.T) {
	c := make(limitCache)
	first := soma.LimitWindow{Name: "primary", WindowMinutes: 300, ResetsAt: 5000}
	second := soma.LimitWindow{Name: "secondary", WindowMinutes: 10080, ResetsAt: 9000}
	c.record("codex", 100, first, second)
	latest := first
	latest.UsedPercent = 100
	c.record("codex", 110, latest)
	c.record("codex", 105, first)
	for _, pct := range []float64{-1, 101, math.NaN(), math.Inf(1)} {
		bad := first
		bad.UsedPercent = pct
		c.record("codex", 111, bad)
	}
	c.record("codex", 112, soma.LimitWindow{Name: "primary", ResetsAt: 5000}, soma.LimitWindow{Name: "primary", WindowMinutes: 5, ResetsAt: 112}, soma.LimitWindow{Name: "example@example.com", WindowMinutes: 5, ResetsAt: 5000})
	got := c.snapshot(113)
	if len(got) != 2 || got[0].LimitWindow != latest || got[1].LimitWindow != second {
		t.Fatalf("got %+v", got)
	}
}

func TestLimitCacheExpiresAtResetOrTTL(t *testing.T) {
	c := make(limitCache)
	c.record("claude-code", 100, soma.LimitWindow{Name: "primary", WindowMinutes: 300, ResetsAt: 101}, soma.LimitWindow{Name: "seven_day_opus", WindowMinutes: 10080, ResetsAt: 99999})
	if got := c.snapshot(101); len(got) != 1 || got[0].Name != "seven_day_opus" {
		t.Fatalf("after reset: %+v", got)
	}
	if got := c.snapshot(100 + int64(limitTTL/time.Second)); len(got) != 0 {
		t.Fatalf("after TTL: %+v", got)
	}
}

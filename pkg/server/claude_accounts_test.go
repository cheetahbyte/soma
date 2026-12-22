package server_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/provider"
	"github.com/cheetahbyte/soma/pkg/provider/claudecode"
	"github.com/cheetahbyte/soma/pkg/soma"
)

const sessionLimit = "You've hit your session limit · resets 3pm"

func accountProvider(t *testing.T, script string, names ...string) (*fakeClaude, soma.Provider) {
	t.Helper()
	c := newClaude(t, script)
	root := t.TempDir()
	for _, n := range names {
		if err := os.MkdirAll(claudecode.AccountDir(root, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pc := c.config()
	pc.Name, pc.Accounts = "home", names
	cfg := &config.Config{Root: root, ClaudeDir: filepath.Join(root, "work"), ClaudeConfigDir: filepath.Join(root, "claude-config"),
		Providers: map[string]config.ProviderConfig{"home": pc}}
	p, err := provider.New(cfg, pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.(soma.RunEnder).EndRun("other")
		p.(soma.RunEnder).EndRun(request().SessionID)
	})
	return c, p
}

// used lists the login of every started process.
func (c *fakeClaude) used(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(c.log)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(string(data), "\n") {
		var rec struct{ Event, ConfigDir string }
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Event == "start" {
			out = append(out, filepath.Base(rec.ConfigDir))
		}
	}
	return out
}

func wantUsed(t *testing.T, c *fakeClaude, want ...string) {
	t.Helper()
	if got := c.used(t); !slices.Equal(got, want) {
		t.Fatalf("logins used = %v, want %v", got, want)
	}
}

func wantQuota(t *testing.T, err error, reset bool) {
	t.Helper()
	var pe *soma.ProviderError
	if !errors.As(err, &pe) || pe.Kind != soma.ErrQuota {
		t.Fatalf("error = %v, want quota", err)
	}
	if got := pe.RetryAfter > 59*time.Minute && pe.RetryAfter <= time.Hour; got != reset {
		t.Fatalf("RetryAfter = %v, want a reset time: %v", pe.RetryAfter, reset)
	}
}

func TestClaudeLimitIsQuotaWithReset(t *testing.T) {
	for _, tc := range []struct {
		script string
		reset  bool
	}{
		{`{"limits":[{"dir":"claude-config","type":"five_hour","text":"` + sessionLimit + `"}]}`, true},
		{`{"limits":[{"dir":"claude-config","type":"five_hour","text":"some new wording"}]}`, true},
		{`{"limits":[{"dir":"claude-config","text":"` + sessionLimit + `"}]}`, false},
	} {
		c, p := accountProvider(t, tc.script)
		_, _, err := call(t, p, request())
		wantQuota(t, err, tc.reset)
		wantUsed(t, c, "claude-config")
	}
}

func TestClaudeRolloverSkipsLimitedAccount(t *testing.T) {
	c, p := accountProvider(t, `{"limits":[{"dir":"claude-config","type":"five_hour","text":"`+sessionLimit+`"}]}`, "second")
	reply, deltas, err := call(t, p, request())
	if err != nil || reply.Text() != "ok" {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
	if !slices.ContainsFunc(deltas, func(d soma.Delta) bool { return d.Kind == soma.DeltaNotice && strings.Contains(d.Text, `"second"`) }) {
		t.Fatalf("no notice names the new account: %+v", deltas)
	}
	other := request()
	other.SessionID = "other"
	if _, _, err := call(t, p, other); err != nil {
		t.Fatal(err)
	}
	oneShot := request()
	oneShot.Tools = nil
	if _, _, err := call(t, p, oneShot); err != nil {
		t.Fatal(err)
	}
	wantUsed(t, c, "claude-config", "second", "second", "second")
}

func TestClaudeRolloverMidConversationReplaysAndSticks(t *testing.T) {
	c, p := accountProvider(t, `{"turns":[[{"text":["first"]}]],"limits":[{"dir":"claude-config","after":1,"type":"five_hour","text":"`+sessionLimit+`"}]}`, "second")
	req := request()
	first, _, err := call(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, stamped(first), userMessage("continue"))
	second, _, err := call(t, p, req)
	if err != nil || second.Text() != "ok" {
		t.Fatalf("reply after the limit = %+v, %v", second, err)
	}
	log, _ := os.ReadFile(c.log)
	if !strings.Contains(string(log), "conversation_history") {
		t.Fatal("the second account did not get the earlier conversation")
	}
	p.(soma.RunEnder).EndRun(req.SessionID)
	req.Messages = append(req.Messages, stamped(second), userMessage("more"))
	if _, _, err := call(t, p, req); err != nil {
		t.Fatal(err)
	}
	wantUsed(t, c, "claude-config", "second", "second")
	if starts := c.starts(t); resumes(starts[1]) || !resumes(starts[2]) {
		t.Fatalf("want a new conversation on the switch and a resume after it; starts = %+v", starts)
	}
}

func TestClaudeModelLimitBlocksOnlyThatFamily(t *testing.T) {
	c, p := accountProvider(t, `{"limits":[{"dir":"claude-config","type":"seven_day_opus","text":"You've hit your Opus limit"}]}`, "second")
	req := request()
	req.Model = "claude-opus-5-6"
	if _, _, err := call(t, p, req); err != nil {
		t.Fatal(err)
	}
	other := request()
	other.SessionID, other.Model = "other", "claude-sonnet-5-6"
	// The fake refuses every model, so a second start on the default account proves it was asked.
	if _, _, err := call(t, p, other); err != nil {
		t.Fatal(err)
	}
	wantUsed(t, c, "claude-config", "second", "claude-config", "second")
}

func TestClaudeRolloverReportsEarliestResetWhenAllAreLimited(t *testing.T) {
	c, p := accountProvider(t, `{"limits":[{"dir":"claude-config","type":"five_hour","text":"x"},{"dir":"second","type":"five_hour","text":"x"}]}`, "second")
	_, _, err := call(t, p, request())
	wantQuota(t, err, true)
	wantUsed(t, c, "claude-config", "second")
}

func TestClaudeRolloverOnExtraUsage(t *testing.T) {
	c, p := accountProvider(t, `{"overage":true}`, "second")
	if _, _, err := call(t, p, request()); err != nil {
		t.Fatal(err)
	}
	other := request()
	other.SessionID = "other"
	if _, _, err := call(t, p, other); err != nil {
		t.Fatal(err)
	}
	wantUsed(t, c, "claude-config", "second")
}

func TestClaudeAccountNamesAreValidated(t *testing.T) {
	for _, names := range [][]string{{"../x"}, {"default"}, {""}, {"a", "a"}} {
		if _, err := claudecode.Accounts("/r", "/r/c", names); err == nil {
			t.Errorf("accounts %q accepted", names)
		}
	}
}

func TestClaudeRolloverCarriesToolResults(t *testing.T) {
	c, p := accountProvider(t, `{"turns":[[{"calls":[{"name":"read","args":{"path":"a"}}]},{"text":["unreachable"]}]],"limits":[{"dir":"claude-config","after":1,"type":"five_hour","text":"`+sessionLimit+`"}]}`, "second")
	req := request()
	first, _, err := call(t, p, req)
	if err != nil || first.StopReason != soma.StopToolCalls {
		t.Fatalf("first reply = %+v, %v", first, err)
	}
	callID := first.Blocks[len(first.Blocks)-1].CallID
	req.Messages = append(req.Messages, stamped(first), soma.Message{Role: soma.RoleTool, CallID: callID, ToolName: "read",
		Blocks: []soma.Block{{Type: soma.BlockText, Text: "file-contents-42"}}})
	reply, _, err := call(t, p, req)
	if err != nil || reply.Text() != "ok" {
		t.Fatalf("reply after the limit = %+v, %v", reply, err)
	}
	wantUsed(t, c, "claude-config", "second")
	log, _ := os.ReadFile(c.log)
	for line := range strings.SplitSeq(string(log), "\n") {
		if strings.Contains(line, `"event":"stdin"`) && strings.Contains(line, "file-contents-42") {
			return
		}
	}
	t.Fatal("the second account did not get the tool result")
}

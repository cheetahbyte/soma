package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"github.com/cheetahbyte/soma/pkg/soma"
)

// SubscriptionLimits uses the SDK control protocol without a user turn.
// Missing credentials, unsupported versions and empty reports are not zeroes.
func SubscriptionLimits(ctx context.Context, configDir string) []soma.LimitWindow {
	if configDir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, defaultCommand, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence", "--tools", "", "--strict-mcp-config", "--setting-sources", "")
	cmd.Dir = configDir
	cmd.Env = append(childEnv(true), "CLAUDE_CONFIG_DIR="+configDir)
	cmd.Stdin = strings.NewReader(`{"type":"control_request","request_id":"usage-check","request":{"subtype":"get_usage","skip_behaviors":true}}` + "\n")
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return usageWindows(out)
}

type usageWindow struct {
	Used    *float64  `json:"utilization"`
	Precise *float64  `json:"utilization_precise"`
	Reset   time.Time `json:"resets_at"`
}

func usageWindows(out []byte) []soma.LimitWindow {
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				ID      string `json:"request_id"`
				Subtype string `json:"subtype"`
				Report  struct {
					Available bool                       `json:"rate_limits_available"`
					Windows   map[string]json.RawMessage `json:"rate_limits"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(lines.Bytes(), &msg) != nil || msg.Type != "control_response" || msg.Response.ID != "usage-check" || msg.Response.Subtype != "success" || !msg.Response.Report.Available {
			continue
		}
		var result []soma.LimitWindow
		for _, name := range []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"} {
			var w usageWindow
			if json.Unmarshal(msg.Response.Report.Windows[name], &w) != nil || w.Reset.IsZero() {
				continue
			}
			pct := w.Precise
			if pct == nil {
				pct = w.Used
			}
			if pct == nil || *pct < 0 || *pct > 100 {
				continue
			}
			minutes := 7 * 24 * 60
			switch name {
			case "five_hour":
				name = "primary"
				minutes = 300
			case "seven_day":
				name = "secondary"
			}
			result = append(result, soma.LimitWindow{Name: name, UsedPercent: *pct, WindowMinutes: minutes, ResetsAt: w.Reset.Unix()})
		}
		return result
	}
	return nil
}

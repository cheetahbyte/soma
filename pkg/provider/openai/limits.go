package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cheetahbyte/soma/pkg/soma"
)

type codexWindow struct {
	Used    *float64 `json:"used_percent"`
	Seconds int      `json:"limit_window_seconds"`
	ResetAt int64    `json:"reset_at"`
}

// RefreshLimits reports the subscription's usage windows to the context's
// limit reporter without running inference.
func (c *Client) RefreshLimits(ctx context.Context) error {
	if c.tokens == nil {
		return nil
	}
	resp, err := c.codexGet(ctx, func() string { return codexUsageURL(c.baseURL) })
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("usage request failed: HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	var body struct {
		RateLimit struct {
			Primary   *codexWindow `json:"primary_window"`
			Secondary *codexWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return fmt.Errorf("usage answer is not valid JSON: %w", err)
	}
	var windows []soma.LimitWindow
	for _, w := range []struct {
		name string
		*codexWindow
	}{{"primary", body.RateLimit.Primary}, {"secondary", body.RateLimit.Secondary}} {
		if w.codexWindow == nil || w.Used == nil {
			continue
		}
		windows = append(windows, soma.LimitWindow{Name: w.name, UsedPercent: *w.Used, WindowMinutes: (w.Seconds + 59) / 60, ResetsAt: w.ResetAt})
	}
	if len(windows) > 0 {
		soma.ReportLimits(ctx, windows...)
	}
	return nil
}

func codexUsageURL(base string) string {
	base = strings.TrimSuffix(strings.TrimRight(base, "/"), "/responses")
	return strings.TrimSuffix(base, "/codex") + "/wham/usage"
}

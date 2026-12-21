package openai

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cheetahbyte/soma/pkg/soma"
)

func TestCodexReportsSubscriptionWindowsOnQuotaErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-codex-primary-used-percent", "100")
		w.Header().Set("x-codex-primary-window-minutes", "300")
		w.Header().Set("x-codex-primary-reset-at", "1900000000")
		w.Header().Set("x-codex-secondary-used-percent", "31.5")
		w.Header().Set("x-codex-secondary-window-minutes", "10080")
		w.Header().Set("x-codex-secondary-reset-at", "1900500000")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"type":"usage_limit_reached"}}`)
	}))
	defer srv.Close()
	var got []soma.LimitWindow
	ctx := soma.WithLimitReporter(t.Context(), func(w ...soma.LimitWindow) { got = append(got, w...) })
	c := NewCodex("test", srv.URL, versionTestTokens{}, nil, nil)
	if _, err := c.Stream(ctx, soma.Request{}, nil); err == nil {
		t.Fatal("expected quota error")
	}
	want := []soma.LimitWindow{
		{Name: "primary", UsedPercent: 100, WindowMinutes: 300, ResetsAt: 1900000000},
		{Name: "secondary", UsedPercent: 31.5, WindowMinutes: 10080, ResetsAt: 1900500000},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("reported %+v, want %+v", got, want)
	}
}

func TestCodexIgnoresInvalidPercentWithoutLosingZeroUsage(t *testing.T) {
	var got []soma.LimitWindow
	ctx := soma.WithLimitReporter(t.Context(), func(w ...soma.LimitWindow) { got = append(got, w...) })
	h := http.Header{}
	h.Set("x-codex-primary-used-percent", "NaN")
	h.Set("x-codex-secondary-used-percent", "0")
	h.Set("x-codex-secondary-window-minutes", "10080")
	h.Set("x-codex-secondary-reset-at", "1900000000")
	reportCodexLimits(ctx, h)
	want := []soma.LimitWindow{{Name: "secondary", WindowMinutes: 10080, ResetsAt: 1900000000}}
	if !slices.Equal(got, want) {
		t.Fatalf("reported %+v, want %+v", got, want)
	}
}

func TestCodexRefreshLimitsReadsUsageWithoutInference(t *testing.T) {
	for _, suffix := range []string{"", "/", "/codex", "/codex/responses"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/backend-api/wham/usage" || r.Header.Get("Authorization") != "Bearer secret-token" || r.Header.Get("chatgpt-account-id") != "secret-account" {
				http.Error(w, "unexpected request", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":604800,"reset_after_seconds":60,"reset_at":1900000000},"secondary_window":null}}`)
		}))
		var got []soma.LimitWindow
		ctx := soma.WithLimitReporter(t.Context(), func(w ...soma.LimitWindow) { got = append(got, w...) })
		err := NewCodex("test", srv.URL+"/backend-api"+suffix, versionTestTokens{}, nil, nil).RefreshLimits(ctx)
		srv.Close()
		want := []soma.LimitWindow{{Name: "primary", WindowMinutes: 10080, ResetsAt: 1900000000}}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("base %q: reported %+v, %v; want %+v", suffix, got, err, want)
		}
	}
}

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteDrainingReturns503WithThreeSecondRetry(t *testing.T) {
	w := httptest.NewRecorder()
	writeDraining(w)
	res := w.Result()
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", res.StatusCode)
	}
	if got := res.Header.Get("Retry-After"); got != "3" {
		t.Errorf("Retry-After = %q, want 3", got)
	}
	if got := res.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["provider"] != false || body["kind"] != "draining" || body["status"] != 503.0 || body["retryAfterMs"] != 3000.0 {
		t.Errorf("unexpected draining response: %v", body)
	}
}

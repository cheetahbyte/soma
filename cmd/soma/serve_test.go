package main

import (
	"testing"
	"time"
)

func TestDrainLimitLeavesTimeForCleanup(t *testing.T) {
	for input, want := range map[string]time.Duration{"": 120, "invalid": 120, "20": 0, "150": 120, "270": 240, "600": 240} {
		if got := drainLimit(input); got != want*time.Second {
			t.Errorf("%q: got %s, want %d seconds", input, got, want)
		}
	}
}

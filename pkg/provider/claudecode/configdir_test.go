package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/pkg/soma"
)

func TestSpawnSetsClaudeConfigDir(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")
	cfgDir := filepath.Join(dir, "claude-config")
	outFile := filepath.Join(dir, "env.txt")

	// Tiny shell script that records CLAUDE_CONFIG_DIR and exits.
	script := filepath.Join(dir, "fake-claude")
	body := "#!/bin/sh\nprintf '%s' \"$CLAUDE_CONFIG_DIR\" > " + outFile + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	// Ensure any ambient CLAUDE_CONFIG_DIR is overridden, not duplicated.
	t.Setenv("CLAUDE_CONFIG_DIR", "/should/be/overridden")

	pr, err := spawn(script, workDir, Account{Dir: cfgDir}, soma.Request{Model: "test-model"}, "", true, nil)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	<-pr.waited

	if fi, err := os.Stat(cfgDir); err != nil || !fi.IsDir() {
		t.Fatalf("claude-config dir not created: %v", err)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read env output: %v", err)
	}
	if strings.TrimSpace(string(got)) != cfgDir {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want %q", string(got), cfgDir)
	}
}

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cheetahbyte/soma/server"
)

func TestUserAndLoginCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SOMA_HOME", dir)
	t.Setenv("SOMA_TOKEN", "")

	// serveCommand refuses when neither SOMA_TOKEN nor users.json nor SOMA_MULTI_USER exists.
	if code := serveCommand(nil); code != 2 {
		t.Fatalf("serveCommand without token or users.json = %d, want 2", code)
	}

	// serveCommand refuses when both SOMA_MULTI_USER=1 and SOMA_TOKEN are set.
	t.Setenv("SOMA_MULTI_USER", "1")
	t.Setenv("SOMA_TOKEN", "conflict-token")
	if code := serveCommand(nil); code != 2 {
		t.Fatalf("serveCommand with SOMA_MULTI_USER=1 and SOMA_TOKEN = %d, want 2", code)
	}
	t.Setenv("SOMA_MULTI_USER", "")
	t.Setenv("SOMA_TOKEN", "")

	// Add user via CLI.
	if code := userCommand([]string{"add", "alice"}); code != 0 {
		t.Fatalf("userCommand(add alice) = %d, want 0", code)
	}
	if !server.HasUsersFile(dir) {
		t.Fatal("users.json was not created")
	}

	// serveCommand refuses when both users.json and SOMA_TOKEN are set.
	t.Setenv("SOMA_TOKEN", "conflict-token")
	if code := serveCommand(nil); code != 2 {
		t.Fatalf("serveCommand with both users.json and SOMA_TOKEN = %d, want 2", code)
	}
	t.Setenv("SOMA_TOKEN", "")

	// loginDirs requires --user when users.json exists.
	if _, _, code := loginDirs(""); code != 2 {
		t.Fatalf("loginDirs(\"\") with users.json = %d, want 2", code)
	}
	if _, _, code := loginDirs("unknown"); code != 1 {
		t.Fatalf("loginDirs(unknown) = %d, want 1", code)
	}
	base, target, code := loginDirs("alice")
	if code != 0 || base != dir || target != filepath.Join(dir, "users", "alice") {
		t.Fatalf("loginDirs(alice) = (%q, %q, %d)", base, target, code)
	}

	// List, rotate, remove --purge.
	if code := userCommand([]string{"list"}); code != 0 {
		t.Fatalf("userCommand(list) = %d, want 0", code)
	}
	if code := userCommand([]string{"rotate-token", "alice"}); code != 0 {
		t.Fatalf("userCommand(rotate-token alice) = %d, want 0", code)
	}
	if code := userCommand([]string{"remove", "alice", "--purge"}); code != 0 {
		t.Fatalf("userCommand(remove alice --purge) = %d, want 0", code)
	}
	if _, err := os.Stat(server.UserDir(dir, "alice")); !os.IsNotExist(err) {
		t.Fatalf("alice dir still exists after --purge: %v", err)
	}
}

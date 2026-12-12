package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/internal/server"
)

func TestServeRequiresSignIn(t *testing.T) {
	t.Setenv("SOMA_HOME", t.TempDir())
	for _, name := range []string{"SOMA_TOKEN", "SOMA_OIDC_ISSUER", "SOMA_OIDC_CLIENT_ID", "SOMA_OIDC_CLIENT_SECRET", "SOMA_OIDC_REDIRECT_URL"} {
		t.Setenv(name, "")
	}
	if code := serveCommand(nil); code != 2 {
		t.Fatalf("serve without OIDC or SOMA_TOKEN = %d, want 2", code)
	}
	t.Setenv("SOMA_TOKEN", "short-token")
	if code := serveCommand(nil); code != 1 {
		t.Fatalf("serve with a short SOMA_TOKEN = %d, want 1", code)
	}
	if code := serveCommand([]string{"--multi-user"}); code != 2 {
		t.Fatalf("serve --multi-user = %d, want 2", code)
	}
}

func TestServeRefusesUnlinkedAccounts(t *testing.T) {
	f := newOIDCFixture(t) // sets the SOMA_OIDC_* variables
	t.Setenv("SOMA_HOME", f.login.root)
	t.Setenv("SOMA_TOKEN", "")
	data, err := os.ReadFile(server.UsersPath(f.login.root))
	if err != nil {
		t.Fatal(err)
	}
	unlinked := strings.Replace(string(data), `"users": {`, `"users": {"old": {"tokenHash": "sha256:aa", "created": "2026-12-07T10:00:00Z"},`, 1)
	if err := os.WriteFile(server.UsersPath(f.login.root), []byte(unlinked), 0o600); err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	code := serveCommand([]string{"--listen", "127.0.0.1:0"})
	os.Stderr = stderr
	w.Close()
	msg, _ := io.ReadAll(r)
	if code != 1 || !strings.Contains(string(msg), "no OIDC identity") || !strings.Contains(string(msg), "old") {
		t.Fatalf("serve with an unlinked account = %d: %s", code, msg)
	}
	if after, _ := os.ReadFile(server.UsersPath(f.login.root)); string(after) != unlinked {
		t.Fatal("users.json changed although serve refused to start")
	}
}

func TestUserAndLoginCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SOMA_HOME", dir)
	if _, err := server.OIDCUser(dir, "https://idp.example", "alice-subject", "alice"); err != nil {
		t.Fatal(err)
	}

	// Credentials always go to an account.
	if _, _, code := loginDirs(""); code != 2 {
		t.Fatalf("loginDirs(\"\") = %d, want 2", code)
	}
	if _, _, code := loginDirs("unknown"); code != 1 {
		t.Fatalf("loginDirs(unknown) = %d, want 1", code)
	}
	base, target, code := loginDirs("alice")
	if code != 0 || base != dir || target != filepath.Join(dir, "users", "alice") {
		t.Fatalf("loginDirs(alice) = (%q, %q, %d)", base, target, code)
	}

	// Accounts are no longer managed locally.
	for _, args := range [][]string{{"add", "bob"}, {"passwd", "alice"}, {"rotate-token", "alice"}, {"link-oidc", "alice", "https://idp.example", "s"}, {"unlink-oidc", "alice"}} {
		if code := userCommand(args); code != 2 {
			t.Errorf("userCommand(%q) = %d, want 2", args, code)
		}
	}
	if store, _ := server.LoadUsers(dir); len(store.Users) != 1 {
		t.Fatalf("users = %v", store.Users)
	}

	if code := userCommand([]string{"list"}); code != 0 {
		t.Fatalf("userCommand(list) = %d, want 0", code)
	}
	ct, _, err := server.MintToken(server.UserDir(dir, "alice"), "axon", "test-laptop", 0)
	if err != nil {
		t.Fatal(err)
	}
	if code := userCommand([]string{"tokens", "alice"}); code != 0 {
		t.Fatalf("userCommand(tokens alice) = %d, want 0", code)
	}
	if code := userCommand([]string{"revoke", "alice", ct.ID}); code != 0 {
		t.Fatalf("userCommand(revoke alice %s) = %d, want 0", ct.ID, code)
	}
	toks, err := server.ListTokens(server.UserDir(dir, "alice"))
	if err != nil || len(toks) != 1 || toks[0].RevokedAt == nil {
		t.Fatalf("tokens after CLI revoke = %+v, %v", toks, err)
	}
	if code := userCommand([]string{"remove", "alice", "--purge"}); code != 0 {
		t.Fatalf("userCommand(remove alice --purge) = %d, want 0", code)
	}
	if _, err := os.Stat(server.UserDir(dir, "alice")); !os.IsNotExist(err) {
		t.Fatalf("alice dir still exists after --purge: %v", err)
	}
}

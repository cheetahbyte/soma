package main

import (
	"testing"

	"github.com/cheetahbyte/soma/server"
)

func TestUserOIDCCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SOMA_HOME", root)
	if _, err := server.AddUser(root, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := server.AddUser(root, "bob"); err != nil {
		t.Fatal(err)
	}
	const issuer = "https://identity.example"
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"link-oidc"}, 2},
		{[]string{"link-oidc", "alice", issuer}, 2},
		{[]string{"link-oidc", "alice", issuer, "subject", "extra"}, 2},
		{[]string{"unlink-oidc"}, 2},
		{[]string{"unlink-oidc", "alice", "extra"}, 2},
		{[]string{"link-oidc", "missing", issuer, "subject"}, 1},
		{[]string{"unlink-oidc", "missing"}, 1},
		{[]string{"link-oidc", "alice", "http://remote.example", "subject"}, 1},
		{[]string{"link-oidc", "alice", issuer, ""}, 1},
		{[]string{"link-oidc", "alice", issuer, "subject"}, 0},
		{[]string{"link-oidc", "alice", issuer, "subject"}, 0},
		{[]string{"link-oidc", "bob", issuer, "subject"}, 1},
		{[]string{"link-oidc", "alice", issuer, "replacement"}, 1},
	} {
		if got := userCommand(tc.args); got != tc.code {
			t.Fatalf("userCommand(%q) = %d, want %d", tc.args, got, tc.code)
		}
	}
	if name, err := server.FindOIDCUser(root, issuer, "subject"); err != nil || name != "alice" {
		t.Fatalf("CLI link = %q, %v", name, err)
	}
	if code := userCommand([]string{"unlink-oidc", "alice"}); code != 0 {
		t.Fatalf("unlink = %d", code)
	}
	if name, err := server.FindOIDCUser(root, issuer, "subject"); err == nil || name != "" {
		t.Fatalf("CLI unlink = %q, %v", name, err)
	}
	if code := userCommand([]string{"link-oidc", "alice", issuer, "replacement"}); code != 0 {
		t.Fatalf("relink = %d", code)
	}
	if name, err := server.FindOIDCUser(root, issuer, "replacement"); err != nil || name != "alice" {
		t.Fatalf("CLI replacement = %q, %v", name, err)
	}
}

package server

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestUserOIDCLifecycle(t *testing.T) {
	root := t.TempDir()
	token, err := AddUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddUser(root, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := SetUserPassword(root, "alice", "secret"); err != nil {
		t.Fatal(err)
	}
	dataPath := filepath.Join(UserDir(root, "alice"), "data")
	if err := os.WriteFile(dataPath, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://identity.example/tenant"
	for i := 0; i < 2; i++ {
		if err := LinkUserOIDC(root, "alice", issuer, "subject"); err != nil {
			t.Fatal(err)
		}
	}
	if name, err := FindOIDCUser(root, issuer, "subject"); err != nil || name != "alice" {
		t.Fatalf("lookup = %q, %v", name, err)
	}
	linked, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := linked.Users["alice"].OIDC; got == nil || got.Issuer != issuer || got.Subject != "subject" || got.ID == "" {
		t.Fatalf("link = %+v", got)
	}
	for _, tc := range []struct{ name, issuer, subject string }{
		{"bob", issuer, "subject"},
		{"alice", issuer, "other"},
		{"alice", "https://other.example", "subject"},
	} {
		if err := LinkUserOIDC(root, tc.name, tc.issuer, tc.subject); err == nil {
			t.Fatalf("accepted conflicting link: %+v", tc)
		}
	}
	after, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(linked, after) {
		t.Fatal("rejected links changed store")
	}
	rec := after.Users["alice"]
	rec.OIDC = nil
	if !reflect.DeepEqual(rec, before.Users["alice"]) {
		t.Fatal("link changed existing fields")
	}
	if !VerifyUserCredentials(after.Users["alice"], token) || !VerifyUserCredentials(after.Users["alice"], "secret") {
		t.Fatal("link broke credentials")
	}
	for i := 0; i < 2; i++ {
		if err := UnlinkUserOIDC(root, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	after, err = LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("unlink did not restore original records")
	}
	if name, err := FindOIDCUser(root, issuer, "subject"); err == nil || name != "" {
		t.Fatalf("unlinked lookup = %q, %v", name, err)
	}
	if data, err := os.ReadFile(dataPath); err != nil || string(data) != "keep me" {
		t.Fatalf("data = %q, %v", data, err)
	}
	if err := LinkUserOIDC(root, "alice", issuer, "subject"); err != nil {
		t.Fatal(err)
	}
	relinked, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	if relinked.Users["alice"].OIDC.ID == linked.Users["alice"].OIDC.ID {
		t.Fatal("relink reused the revoked link ID")
	}
	if err := UnlinkUserOIDC(root, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := LinkUserOIDC(root, "alice", issuer, "new-subject"); err != nil {
		t.Fatal(err)
	}
	if err := LinkUserOIDC(root, "bob", issuer, "subject"); err != nil {
		t.Fatal(err)
	}
}

func TestUserOIDCValidation(t *testing.T) {
	root := t.TempDir()
	if _, err := AddUser(root, "alice"); err != nil {
		t.Fatal(err)
	}
	for _, issuer := range []string{"https://identity.example", "https://identity.example/path", "http://localhost:8080", "http://127.0.0.1:8080/path", "http://[::1]:8080"} {
		if err := LinkUserOIDC(root, "alice", issuer, "subject"); err != nil {
			t.Errorf("%q: %v", issuer, err)
		}
		if err := UnlinkUserOIDC(root, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	for _, issuer := range []string{"", "identity.example", "https://", "http://identity.example", "http://localhost.example", "http://127.0.0.2", "http://[::2]", "ftp://localhost", "https://user@identity.example", "https://identity.example?query", "https://identity.example#fragment", "https://identity.example?", "https://identity.example#"} {
		if err := LinkUserOIDC(root, "alice", issuer, "subject"); err == nil {
			t.Errorf("accepted issuer %q", issuer)
		}
	}
	if err := LinkUserOIDC(root, "alice", "https://identity.example", ""); err == nil {
		t.Fatal("accepted empty subject")
	}
	for _, name := range []string{"../alice", "missing"} {
		if err := LinkUserOIDC(root, name, "https://identity.example", "subject"); err == nil {
			t.Errorf("linked %q", name)
		}
		if err := UnlinkUserOIDC(root, name); err == nil {
			t.Errorf("unlinked %q", name)
		}
	}
}

func TestFindOIDCUserFailsClosed(t *testing.T) {
	root := t.TempDir()
	const issuer = "https://identity.example"
	if _, err := AddUser(root, "alice"); err != nil {
		t.Fatal(err)
	}
	// A subject matching a username must never create an implicit link.
	if name, err := FindOIDCUser(root, issuer, "alice"); err == nil || name != "" {
		t.Fatalf("implicit lookup = %q, %v", name, err)
	}
	if err := LinkUserOIDC(root, "alice", issuer, "subject"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []OIDCIdentity{{Issuer: issuer, Subject: "unknown"}, {Issuer: "https://other.example", Subject: "subject"}, {Issuer: issuer + "/", Subject: "subject"}} {
		if name, err := FindOIDCUser(root, tc.Issuer, tc.Subject); err == nil || name != "" {
			t.Fatalf("unknown lookup = %q, %v", name, err)
		}
	}
	store, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	store.Users["bob"] = store.Users["alice"]
	// Model an externally corrupted store with duplicate mappings.
	if err := writeUsersLocked(root, store); err != nil {
		t.Fatal(err)
	}
	if name, err := FindOIDCUser(root, issuer, "subject"); err == nil || name != "" {
		t.Fatalf("ambiguous lookup = %q, %v", name, err)
	}
	if err := LinkUserOIDC(root, "alice", issuer, "subject"); err == nil {
		t.Fatal("accepted duplicate even for an idempotent link")
	}
	if err := os.WriteFile(UsersPath(root), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if name, err := FindOIDCUser(root, issuer, "subject"); err == nil || name != "" {
		t.Fatalf("corrupt lookup = %q, %v", name, err)
	}
}

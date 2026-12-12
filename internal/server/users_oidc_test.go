package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOIDCUserCreatesThenReusesAccount(t *testing.T) {
	root := t.TempDir()
	const issuer = "https://identity.example/tenant"
	name, err := OIDCUser(root, issuer, "subject-1", "Laura.Thiel")
	if err != nil || name != "laura-thiel" {
		t.Fatalf("first sign-in = %q, %v", name, err)
	}
	if fi, err := os.Stat(UserDir(root, name)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("account folder: %v", err)
	}
	if err := os.WriteFile(filepath.Join(UserDir(root, name), "data"), []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	link := store.Users[name].OIDC
	if link == nil || link.Issuer != issuer || link.Subject != "subject-1" || link.ID == "" || store.Users[name].Created.IsZero() {
		t.Fatalf("record = %+v", store.Users[name])
	}

	// The same identity reaches the same account, even after a rename upstream.
	again, err := OIDCUser(root, issuer, "subject-1", "laura.renamed")
	if err != nil || again != name {
		t.Fatalf("second sign-in = %q, %v", again, err)
	}
	if data, err := os.ReadFile(filepath.Join(UserDir(root, name), "data")); err != nil || string(data) != "keep me" {
		t.Fatalf("data = %q, %v", data, err)
	}

	// Another identity with the same name, or the same subject at another
	// issuer, gets its own account; matching names never link.
	for _, tc := range []struct{ issuer, subject, want string }{
		{issuer, "subject-2", "laura-thiel-2"},
		{"https://other.example", "subject-1", "laura-thiel-3"},
		{issuer + "/", "subject-1", "laura-thiel-4"},
	} {
		if got, err := OIDCUser(root, tc.issuer, tc.subject, "laura.thiel"); err != nil || got != tc.want {
			t.Errorf("%+v: %q, %v", tc, got, err)
		}
	}
}

func TestOIDCUserNeverAdoptsLeftoverFolder(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(UserDir(root, "leo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := OIDCUser(root, "https://identity.example", "s", "leo"); err != nil || got != "leo-2" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestOIDCUserNewAccountInvalidatesOldSessions(t *testing.T) {
	root := t.TempDir()
	const issuer = "https://identity.example"
	if _, err := OIDCUser(root, issuer, "s", "leo"); err != nil {
		t.Fatal(err)
	}
	first, _ := LoadUsers(root)
	if err := RemoveUser(root, "leo", true); err != nil {
		t.Fatal(err)
	}
	if got, err := OIDCUser(root, issuer, "s", "leo"); err != nil || got != "leo" {
		t.Fatalf("recreated = %q, %v", got, err)
	}
	second, _ := LoadUsers(root)
	if first.Users["leo"].OIDC.ID == second.Users["leo"].OIDC.ID {
		t.Fatal("recreated account reused the link ID, so old sessions stay valid")
	}
}

func TestAccountName(t *testing.T) {
	none := func(string) bool { return false }
	for preferred, want := range map[string]string{
		"leo":                   "leo",
		"Laura.Thiel":           "laura-thiel",
		"laura@example.com":     "laura",
		"__x__":                 "x__",
		"a  b":                  "a-b",
		strings.Repeat("a", 70): strings.Repeat("a", 64),
	} {
		if got := accountName(preferred, "https://i", "s", none); got != want {
			t.Errorf("accountName(%q) = %q, want %q", preferred, got, want)
		}
	}
	// Unusable claims fall back to a stable hashed name.
	for _, preferred := range []string{"", "@", "...", "日本"} {
		got := accountName(preferred, "https://i", "s", none)
		if !strings.HasPrefix(got, "user-") || len(got) != 13 || !ValidUsername(got) || got != accountName(preferred, "https://i", "s", none) {
			t.Errorf("accountName(%q) = %q", preferred, got)
		}
	}
	// Suffixes keep long names within the limit.
	long := strings.Repeat("a", 64)
	got := accountName(long, "https://i", "s", func(n string) bool { return n == long })
	if got != strings.Repeat("a", 62)+"-2" || !ValidUsername(got) {
		t.Errorf("suffixed long name = %q", got)
	}
}

func TestOIDCUserValidation(t *testing.T) {
	root := t.TempDir()
	for _, issuer := range []string{"https://identity.example", "https://identity.example/path", "http://localhost:8080", "http://127.0.0.1:8080/path", "http://[::1]:8080"} {
		if _, err := OIDCUser(root, issuer, "subject", "a"); err != nil {
			t.Errorf("%q: %v", issuer, err)
		}
	}
	for _, issuer := range []string{"", "identity.example", "https://", "http://identity.example", "http://localhost.example", "http://127.0.0.2", "http://[::2]", "ftp://localhost", "https://user@identity.example", "https://identity.example?query", "https://identity.example#fragment", "https://identity.example?", "https://identity.example#"} {
		if _, err := OIDCUser(root, issuer, "subject", "a"); err == nil {
			t.Errorf("accepted issuer %q", issuer)
		}
	}
	if _, err := OIDCUser(root, "https://identity.example", "", "a"); err == nil {
		t.Fatal("accepted empty subject")
	}
}

func TestOIDCUserFailsClosed(t *testing.T) {
	root := t.TempDir()
	const issuer = "https://identity.example"
	if _, err := OIDCUser(root, issuer, "subject", "alice"); err != nil {
		t.Fatal(err)
	}
	store, err := LoadUsers(root)
	if err != nil {
		t.Fatal(err)
	}
	// Model an externally corrupted store with duplicate mappings.
	store.Users["bob"] = store.Users["alice"]
	if err := writeUsersLocked(root, store); err != nil {
		t.Fatal(err)
	}
	if name, err := OIDCUser(root, issuer, "subject", "alice"); err == nil || name != "" {
		t.Fatalf("ambiguous identity = %q, %v", name, err)
	}
	if err := os.WriteFile(UsersPath(root), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if name, err := OIDCUser(root, issuer, "other", "carol"); err == nil || name != "" {
		t.Fatalf("corrupt store = %q, %v", name, err)
	}
}

func TestMigrateUsers(t *testing.T) {
	root := t.TempDir()
	if unlinked, err := MigrateUsers(root); err != nil || unlinked != nil {
		t.Fatalf("no users.json: %q, %v", unlinked, err)
	}
	old := `{"users":{
  "leo":{"tokenHash":"sha256:aa","passwordHash":"pbkdf2-sha256:1$aa$bb","created":"2026-12-07T10:00:00Z","oidc":{"issuer":"https://i.example","subject":"s1","id":"x"}},
  "bob":{"tokenHash":"sha256:bb","created":"2026-12-07T10:00:00Z"},
  "amy":{"tokenHash":"sha256:cc","created":"2026-12-07T10:00:00Z"}}}`
	if err := os.WriteFile(UsersPath(root), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	unlinked, err := MigrateUsers(root)
	if err != nil || strings.Join(unlinked, ",") != "amy,bob" {
		t.Fatalf("unlinked = %q, %v", unlinked, err)
	}
	if data, _ := os.ReadFile(UsersPath(root)); string(data) != old {
		t.Fatal("users.json was rewritten while accounts were unlinked")
	}

	// Only the linked account remains, still carrying an old secret.
	for _, secret := range []string{`"tokenHash":"sha256:aa"`, `"passwordHash":"pbkdf2-sha256:1$aa$bb"`} {
		linkedOnly := `{"users":{"leo":{` + secret + `,"created":"2026-12-07T10:00:00Z","oidc":{"issuer":"https://i.example","subject":"s1","id":"x"}}}}`
		if err := os.WriteFile(UsersPath(root), []byte(linkedOnly), 0o600); err != nil {
			t.Fatal(err)
		}
		if unlinked, err := MigrateUsers(root); err != nil || unlinked != nil {
			t.Fatalf("after removal: %q, %v", unlinked, err)
		}
		data, err := os.ReadFile(UsersPath(root))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "tokenHash") || strings.Contains(string(data), "passwordHash") {
			t.Fatalf("secret kept: %s", data)
		}
		store, err := LoadUsers(root)
		if err != nil || store.Users["leo"].OIDC == nil || store.Users["leo"].OIDC.Subject != "s1" || store.Users["leo"].Created.IsZero() {
			t.Fatalf("leo = %+v, %v", store.Users["leo"], err)
		}
	}
	if name, err := OIDCUser(root, "https://i.example", "s1", "someone-else"); err != nil || name != "leo" {
		t.Fatalf("migrated account sign-in = %q, %v", name, err)
	}
}

func TestSetPicture(t *testing.T) {
	root := t.TempDir()
	if _, err := OIDCUser(root, "https://identity.example", "s", "leo"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{"https://cdn.example/a.png", "https://cdn.example/a.png"},
		{"data:image/svg+xml;base64,PHN2Zz4=", ""}, // a generated avatar
		{"http://cdn.example/a.png", ""},
	} {
		if err := SetPicture(root, "leo", tc.in); err != nil {
			t.Fatal(err)
		}
		if store, err := LoadUsers(root); err != nil || store.Users["leo"].Picture != tc.want || store.Users["leo"].OIDC == nil {
			t.Errorf("SetPicture(%q): record = %+v, %v", tc.in, store.Users["leo"], err)
		}
	}
}

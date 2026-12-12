package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const UsersFileName = "users.json"

// UserRecord is one entry in users.json.
type UserRecord struct {
	Created time.Time     `json:"created"`
	OIDC    *OIDCIdentity `json:"oidc,omitempty"`
	Picture string        `json:"picture,omitempty"` // HTTPS avatar URL from the last sign-in
}

// OIDCIdentity identifies an external account by its exact issuer and subject.
type OIDCIdentity struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	ID      string `json:"id"` // New for each account, so a recreated account invalidates old browser sessions.
}

// UserStore is the on-disk schema of <SOMA_HOME>/users.json.
type UserStore struct {
	Users map[string]UserRecord `json:"users"`
}

// UserInfo summarizes a registered user for listing.
type UserInfo struct {
	Name    string
	Created time.Time
}

// UsersPath returns the path to users.json under the instance root.
func UsersPath(root string) string { return filepath.Join(root, UsersFileName) }

// UserDir returns the isolated root directory for user name under root.
func UserDir(root, name string) string { return filepath.Join(root, "users", name) }

// ValidUsername reports whether name is a valid soma username:
// 1 to 64 lowercase ASCII letters, digits, '-' or '_', starting with a letter or digit.
func ValidUsername(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for i, c := range name {
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// HashToken returns the stored hash form ("sha256:<hex>") for a bearer token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// GenerateToken returns a 32-byte random hex token.
func GenerateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// LoadUsers reads <root>/users.json. A missing file returns an empty store.
func LoadUsers(root string) (*UserStore, error) {
	store := &UserStore{Users: map[string]UserRecord{}}
	data, err := os.ReadFile(UsersPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, store); err != nil {
		return nil, fmt.Errorf("%s: %w", UsersPath(root), err)
	}
	if store.Users == nil {
		store.Users = map[string]UserRecord{}
	}
	for name := range store.Users {
		if !ValidUsername(name) {
			return nil, fmt.Errorf("%s: invalid username %q", UsersPath(root), name)
		}
	}
	return store, nil
}

// ListUsers returns all registered users sorted by name.
func ListUsers(root string) ([]UserInfo, error) {
	store, err := LoadUsers(root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(store.Users))
	for name := range store.Users {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]UserInfo, 0, len(names))
	for _, name := range names {
		out = append(out, UserInfo{Name: name, Created: store.Users[name].Created})
	}
	return out, nil
}

// RemoveUser removes name from users.json. When purge is true, the user's
// directory under <root>/users/<name> is also deleted.
func RemoveUser(root, name string, purge bool) error {
	if !ValidUsername(name) {
		return fmt.Errorf("soma: invalid username %q", name)
	}
	unlock, err := lockUsers(root)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := LoadUsers(root)
	if err != nil {
		return err
	}
	if _, exists := store.Users[name]; !exists {
		return fmt.Errorf("soma: user %q does not exist", name)
	}
	delete(store.Users, name)
	if err := writeUsersLocked(root, store); err != nil {
		return err
	}
	if purge {
		if err := os.RemoveAll(UserDir(root, name)); err != nil {
			return fmt.Errorf("soma: removing user directory: %w", err)
		}
	}
	return nil
}

func lockUsers(root string) (func(), error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(root, "users.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("locking %s: %w", f.Name(), err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func writeUsersLocked(root string, store *UserStore) error {
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(root, ".users-*.json")
	if err != nil {
		return err
	}
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), UsersPath(root))
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("saving %s: %w", UsersPath(root), err)
	}
	return nil
}

// OIDCUser returns the account linked to the identity, creating one on its
// first sign-in. The new account's name comes from preferredUsername; see
// accountName. Access is decided by the identity provider, not here.
func OIDCUser(root, issuer, subject, preferredUsername string) (string, error) {
	if err := validateOIDCIdentity(issuer, subject); err != nil {
		return "", err
	}
	unlock, err := lockUsers(root)
	if err != nil {
		return "", err
	}
	defer unlock()
	store, err := LoadUsers(root)
	if err != nil {
		return "", err
	}
	found := ""
	for name, rec := range store.Users {
		if rec.OIDC == nil || rec.OIDC.Issuer != issuer || rec.OIDC.Subject != subject {
			continue
		}
		if found != "" {
			return "", errors.New("soma: OIDC identity is linked to more than one account")
		}
		found = name
	}
	if found != "" {
		return found, nil
	}
	id, err := GenerateToken()
	if err != nil {
		return "", err
	}
	name := accountName(preferredUsername, issuer, subject, func(n string) bool {
		_, taken := store.Users[n]
		if !taken {
			// A removed account's folder may remain; never adopt it.
			_, err := os.Stat(UserDir(root, n))
			taken = err == nil
		}
		return taken
	})
	if err := os.MkdirAll(UserDir(root, name), 0o700); err != nil {
		return "", err
	}
	store.Users[name] = UserRecord{
		Created: time.Now().UTC().Truncate(time.Second),
		OIDC:    &OIDCIdentity{Issuer: issuer, Subject: subject, ID: id},
	}
	if err := writeUsersLocked(root, store); err != nil {
		return "", err
	}
	return name, nil
}

// SetPicture records the avatar URL from name's latest sign-in. Anything but
// an HTTPS URL, such as the data: URIs some providers send for generated
// avatars, clears it.
func SetPicture(root, name, picture string) error {
	if u, err := url.Parse(picture); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(picture) > 2048 {
		picture = ""
	}
	unlock, err := lockUsers(root)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := LoadUsers(root)
	if err != nil {
		return err
	}
	rec, ok := store.Users[name]
	if !ok || rec.Picture == picture {
		return nil
	}
	rec.Picture = picture
	store.Users[name] = rec
	return writeUsersLocked(root, store)
}

// SingleUser prepares users.json for single-user mode: it creates the
// account name, without an OIDC identity, unless it exists. It fails while
// users.json holds any other account, whose client tokens would otherwise
// keep working without its identity provider.
func SingleUser(root, name string) error {
	if !ValidUsername(name) {
		return fmt.Errorf("soma: invalid username %q", name)
	}
	unlock, err := lockUsers(root)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := LoadUsers(root)
	if err != nil {
		return err
	}
	var others []string
	for n := range store.Users {
		if n != name {
			others = append(others, n)
		}
	}
	if len(others) > 0 {
		slices.Sort(others)
		return fmt.Errorf("soma: single-user mode serves only %q, but users.json also has %s; remove them with \"soma user remove <name>\" or use OIDC", name, strings.Join(others, ", "))
	}
	if _, ok := store.Users[name]; ok {
		return nil
	}
	if err := os.MkdirAll(UserDir(root, name), 0o700); err != nil {
		return err
	}
	store.Users[name] = UserRecord{Created: time.Now().UTC().Truncate(time.Second)}
	return writeUsersLocked(root, store)
}

// accountName derives a valid, untaken account name from a preferred_username
// claim: the part before any '@', lowercased, with other characters replaced
// by '-'. Without a usable claim it is "user-" and 8 hex digits of the
// identity's hash. A taken name gets "-2", "-3", and so on.
func accountName(preferred, issuer, subject string, taken func(string) bool) string {
	preferred, _, _ = strings.Cut(strings.ToLower(preferred), "@")
	var b strings.Builder
	for _, c := range preferred {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteRune(c)
		} else if s := b.String(); s != "" && !strings.HasSuffix(s, "-") {
			b.WriteByte('-')
		}
	}
	base := strings.TrimRight(strings.TrimLeft(b.String(), "-_"), "-")
	if len(base) > 64 {
		base = strings.TrimRight(base[:64], "-")
	}
	if !ValidUsername(base) {
		sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
		base = "user-" + hex.EncodeToString(sum[:4])
	}
	name := base
	for i := 2; taken(name); i++ {
		suffix := "-" + strconv.Itoa(i)
		name = base[:min(len(base), 64-len(suffix))] + suffix
	}
	return name
}

// MigrateUsers prepares users.json for OIDC-only sign-in. It returns the
// accounts without an OIDC link, which can no longer be reached and would be
// shadowed by a new account at their owner's next sign-in; the caller must
// refuse to serve until they are removed. Otherwise it drops root token and
// password hashes left by earlier versions.
func MigrateUsers(root string) (unlinked []string, err error) {
	unlock, err := lockUsers(root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	data, err := os.ReadFile(UsersPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var raw struct {
		Users map[string]map[string]json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", UsersPath(root), err)
	}
	store, err := LoadUsers(root)
	if err != nil {
		return nil, err
	}
	for name, rec := range store.Users {
		if rec.OIDC == nil {
			unlinked = append(unlinked, name)
		}
	}
	if len(unlinked) > 0 {
		slices.Sort(unlinked)
		return unlinked, nil
	}
	for _, fields := range raw.Users {
		if _, ok := fields["tokenHash"]; ok {
			return nil, writeUsersLocked(root, store)
		}
		if _, ok := fields["passwordHash"]; ok {
			return nil, writeUsersLocked(root, store)
		}
	}
	return nil, nil
}

func validateOIDCIdentity(issuer, subject string) error {
	if subject == "" {
		return errors.New("soma: OIDC subject must not be empty")
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(issuer, "#") {
		return errors.New("soma: OIDC issuer must be an HTTPS URL without user info, query or fragment")
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return errors.New("soma: OIDC issuer must use HTTPS (HTTP is allowed only on localhost)")
	}
	return nil
}

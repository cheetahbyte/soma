package server

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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

const (
	UsersFileName      = "users.json"
	passwordIterations = 210000
	passwordSaltBytes  = 16
	passwordKeyBytes   = 32
	passwordHashPrefix = "pbkdf2-sha256:"
)

// UserRecord is one entry in users.json.
type UserRecord struct {
	TokenHash    string        `json:"tokenHash"`
	PasswordHash string        `json:"passwordHash,omitempty"`
	Created      time.Time     `json:"created"`
	OIDC         *OIDCIdentity `json:"oidc,omitempty"`
}

// OIDCIdentity identifies an external account by its exact issuer and subject.
type OIDCIdentity struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	ID      string `json:"id"` // Changes on relink to invalidate existing browser sessions.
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

// HasUsersFile reports whether <root>/users.json exists.
func HasUsersFile(root string) bool {
	_, err := os.Stat(UsersPath(root))
	return err == nil
}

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

// HashPassword derives a salted PBKDF2-HMAC-SHA256 hash string for password.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("soma: password must not be empty")
	}
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, passwordKeyBytes)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%d$%s$%s", passwordHashPrefix, passwordIterations, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPassword checks password against a stored HashPassword value in constant time.
func VerifyPassword(storedHash, password string) bool {
	if storedHash == "" || password == "" {
		return false
	}
	rest, ok := strings.CutPrefix(storedHash, passwordHashPrefix)
	if !ok {
		return false
	}
	parts := strings.Split(rest, "$")
	if len(parts) != 3 {
		return false
	}
	iter, err := strconv.Atoi(parts[0])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := hex.DecodeString(parts[2])
	if err != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// VerifyUserCredentials reports whether secret matches either rec's root token
// hash or (when set) rec's password hash.
func VerifyUserCredentials(rec UserRecord, secret string) bool {
	if secret == "" {
		return false
	}
	if rec.TokenHash != "" && subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(HashToken(secret))) == 1 {
		return true
	}
	if rec.PasswordHash != "" && VerifyPassword(rec.PasswordHash, secret) {
		return true
	}
	return false
}

// SetUserPassword updates name's passwordHash in users.json.
func SetUserPassword(root, name, password string) error {
	if !ValidUsername(name) {
		return fmt.Errorf("soma: invalid username %q", name)
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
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
	rec, exists := store.Users[name]
	if !exists {
		return fmt.Errorf("soma: user %q does not exist", name)
	}
	rec.PasswordHash = hash
	store.Users[name] = rec
	return writeUsersLocked(root, store)
}

// LinkUserOIDC links an existing account to an explicitly selected OIDC identity.
// A different existing link must be unlinked before it can be replaced.
func LinkUserOIDC(root, name, issuer, subject string) error {
	if !ValidUsername(name) {
		return fmt.Errorf("soma: invalid username %q", name)
	}
	if err := validateOIDCIdentity(issuer, subject); err != nil {
		return err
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
	rec, exists := store.Users[name]
	if !exists {
		return fmt.Errorf("soma: user %q does not exist", name)
	}
	if rec.OIDC != nil && (rec.OIDC.Issuer != issuer || rec.OIDC.Subject != subject) {
		return fmt.Errorf("soma: user %q already has an OIDC link; unlink it first", name)
	}
	for other, user := range store.Users {
		if other != name && user.OIDC != nil && user.OIDC.Issuer == issuer && user.OIDC.Subject == subject {
			return errors.New("soma: OIDC identity is already linked to another user")
		}
	}
	if rec.OIDC == nil || rec.OIDC.ID == "" {
		id, err := GenerateToken()
		if err != nil {
			return err
		}
		rec.OIDC = &OIDCIdentity{Issuer: issuer, Subject: subject, ID: id}
	}
	store.Users[name] = rec
	return writeUsersLocked(root, store)
}

// UnlinkUserOIDC removes only the OIDC link from an existing account.
func UnlinkUserOIDC(root, name string) error {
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
	rec, exists := store.Users[name]
	if !exists {
		return fmt.Errorf("soma: user %q does not exist", name)
	}
	rec.OIDC = nil
	store.Users[name] = rec
	return writeUsersLocked(root, store)
}

// FindOIDCUser resolves an explicit link, rejecting unknown or ambiguous identities.
// Usernames and other claims are never used to infer a link.
func FindOIDCUser(root, issuer, subject string) (string, error) {
	if err := validateOIDCIdentity(issuer, subject); err != nil {
		return "", err
	}
	store, err := LoadUsers(root)
	if err != nil {
		return "", err
	}
	name := ""
	for candidate, rec := range store.Users {
		if rec.OIDC == nil || rec.OIDC.Issuer != issuer || rec.OIDC.Subject != subject {
			continue
		}
		if name != "" {
			return "", errors.New("soma: ambiguous OIDC identity")
		}
		name = candidate
	}
	if name == "" {
		return "", errors.New("soma: unknown OIDC identity")
	}
	return name, nil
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

// AddUser creates a new user directory, registers a hashed token in users.json,
// and returns the plaintext bearer token.
func AddUser(root, name string) (string, error) {
	if !ValidUsername(name) {
		return "", fmt.Errorf("soma: invalid username %q (use 1-64 lowercase letters, digits, '-' or '_')", name)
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
	if _, exists := store.Users[name]; exists {
		return "", fmt.Errorf("soma: user %q already exists", name)
	}
	tok, err := GenerateToken()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(UserDir(root, name), 0o700); err != nil {
		return "", err
	}
	store.Users[name] = UserRecord{
		TokenHash: HashToken(tok),
		Created:   time.Now().UTC().Truncate(time.Second),
	}
	if err := writeUsersLocked(root, store); err != nil {
		return "", err
	}
	return tok, nil
}

// RotateUserToken replaces name's token hash in users.json and returns the new
// plaintext bearer token.
func RotateUserToken(root, name string) (string, error) {
	if !ValidUsername(name) {
		return "", fmt.Errorf("soma: invalid username %q", name)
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
	rec, exists := store.Users[name]
	if !exists {
		return "", fmt.Errorf("soma: user %q does not exist", name)
	}
	tok, err := GenerateToken()
	if err != nil {
		return "", err
	}
	rec.TokenHash = HashToken(tok)
	store.Users[name] = rec
	if err := writeUsersLocked(root, store); err != nil {
		return "", err
	}
	return tok, nil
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

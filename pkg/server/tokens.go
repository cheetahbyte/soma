package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const TokensFileName = "tokens.json"

// Token scopes. A token without one has full API access.
const (
	scopeInference = "inference"
	scopeUsage     = "usage:read"
)

// lastUsedStep limits how often a token's use is written to tokens.json.
const lastUsedStep = time.Minute

var errReservedClient = errors.New("soma: usage-export requires browser authorization")

// ErrTokenNotFound is returned when a token ID does not exist in tokens.json.
var ErrTokenNotFound = errors.New("soma: token not found")

// ClientToken is one revocable per-client token entry in <userRoot>/tokens.json.
type ClientToken struct {
	ID        string     `json:"id"`
	Client    string     `json:"client"`
	Label     string     `json:"label,omitempty"`
	Scope     string     `json:"scope,omitempty"`
	TokenHash string     `json:"tokenHash"`
	Created   time.Time  `json:"created"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
	LastUsed  *time.Time `json:"lastUsed,omitempty"` // to the nearest minute or so
}

// Active reports whether the token is neither revoked nor expired at now.
func (t ClientToken) Active(now time.Time) bool {
	if t.RevokedAt != nil {
		return false
	}
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return false
	}
	return true
}

// scope is the token's restriction. The reserved reporting client is
// restricted by its ID, which tokens from before scopes also carry.
func (t ClientToken) scope() string {
	if t.Client == usageClientID {
		return scopeUsage
	}
	return t.Scope
}

// TokenInfo is the public view of a ClientToken (never includes TokenHash or plaintext).
type TokenInfo struct {
	ID        string     `json:"id"`
	Client    string     `json:"client"`
	Label     string     `json:"label,omitempty"`
	Scope     string     `json:"scope,omitempty"`
	Created   time.Time  `json:"created"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
	LastUsed  *time.Time `json:"lastUsed,omitempty"` // to the nearest minute or so
}

// Info returns the public metadata view of t without its hash.
func (t ClientToken) Info() TokenInfo {
	return TokenInfo{
		ID:        t.ID,
		Client:    t.Client,
		Label:     t.Label,
		Scope:     t.scope(),
		Created:   t.Created,
		ExpiresAt: t.ExpiresAt,
		RevokedAt: t.RevokedAt,
		LastUsed:  t.LastUsed,
	}
}

// TokenStore is the on-disk schema of <userRoot>/tokens.json.
type TokenStore struct {
	Tokens []ClientToken `json:"tokens"`
}

// TokensPath returns the path to tokens.json under userRoot.
func TokensPath(userRoot string) string { return filepath.Join(userRoot, TokensFileName) }

func generateTokenID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "tok_" + hex.EncodeToString(b[:]), nil
}

// LoadTokens reads <userRoot>/tokens.json. A missing file returns an empty store.
func LoadTokens(userRoot string) (*TokenStore, error) {
	store := &TokenStore{Tokens: []ClientToken{}}
	data, err := os.ReadFile(TokensPath(userRoot))
	if errors.Is(err, fs.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, store); err != nil {
		return nil, fmt.Errorf("%s: %w", TokensPath(userRoot), err)
	}
	if store.Tokens == nil {
		store.Tokens = []ClientToken{}
	}
	return store, nil
}

// MintToken creates a new revocable per-client token under userRoot, persists
// its SHA-256 hash in tokens.json, and returns the record and plaintext token.
// A zero ttl creates a non-expiring token.
func MintToken(userRoot, client, label string, ttl time.Duration) (ClientToken, string, error) {
	if strings.TrimSpace(client) == usageClientID {
		return ClientToken{}, "", errReservedClient
	}
	return mintToken(userRoot, client, label, "", ttl)
}

func mintToken(userRoot, client, label, scope string, ttl time.Duration) (ClientToken, string, error) {
	client = strings.TrimSpace(client)
	label = strings.TrimSpace(label)
	if client == "" {
		return ClientToken{}, "", errors.New("soma: client is required")
	}
	if len(client) > 128 {
		return ClientToken{}, "", errors.New("soma: client name is too long")
	}
	if len(label) > 256 {
		return ClientToken{}, "", errors.New("soma: label is too long")
	}
	if ttl < 0 {
		return ClientToken{}, "", errors.New("soma: ttlSeconds must not be negative")
	}
	id, err := generateTokenID()
	if err != nil {
		return ClientToken{}, "", err
	}
	plaintext, err := GenerateToken()
	if err != nil {
		return ClientToken{}, "", err
	}
	now := time.Now().UTC()
	rec := ClientToken{
		ID:        id,
		Client:    client,
		Label:     label,
		Scope:     scope,
		TokenHash: HashToken(plaintext),
		Created:   now.Truncate(time.Second),
	}
	if ttl > 0 {
		exp := now.Add(ttl)
		rec.ExpiresAt = &exp
	}

	unlock, err := lockTokens(userRoot)
	if err != nil {
		return ClientToken{}, "", err
	}
	defer unlock()

	store, err := LoadTokens(userRoot)
	if err != nil {
		return ClientToken{}, "", err
	}
	store.Tokens = append(store.Tokens, rec)
	if err := writeTokensLocked(userRoot, store); err != nil {
		return ClientToken{}, "", err
	}
	return rec, plaintext, nil
}

// ListTokens returns public metadata for all tokens stored under userRoot.
func ListTokens(userRoot string) ([]TokenInfo, error) {
	store, err := LoadTokens(userRoot)
	if err != nil {
		return nil, err
	}
	out := make([]TokenInfo, 0, len(store.Tokens))
	for _, t := range store.Tokens {
		out = append(out, t.Info())
	}
	return out, nil
}

// RevokeToken marks token id under userRoot as revoked.
func RevokeToken(userRoot, id string) error {
	if id == "" {
		return ErrTokenNotFound
	}
	unlock, err := lockTokens(userRoot)
	if err != nil {
		return err
	}
	defer unlock()

	store, err := LoadTokens(userRoot)
	if err != nil {
		return err
	}
	idx := -1
	for i := range store.Tokens {
		if store.Tokens[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrTokenNotFound
	}
	if store.Tokens[idx].RevokedAt == nil {
		now := time.Now().UTC().Truncate(time.Second)
		store.Tokens[idx].RevokedAt = &now
		if err := writeTokensLocked(userRoot, store); err != nil {
			return err
		}
	}
	return nil
}

// touchToken records that token id was used at now, unless a recent use is
// already recorded.
func touchToken(userRoot, id string, now time.Time) error {
	unlock, err := lockTokens(userRoot)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := LoadTokens(userRoot)
	if err != nil {
		return err
	}
	for i := range store.Tokens {
		t := &store.Tokens[i]
		if t.ID != id {
			continue
		}
		if !t.useIsStale(now) {
			return nil
		}
		used := now.UTC().Truncate(time.Second)
		t.LastUsed = &used
		return writeTokensLocked(userRoot, store)
	}
	return ErrTokenNotFound
}

func (t ClientToken) useIsStale(now time.Time) bool {
	return t.LastUsed == nil || now.Sub(*t.LastUsed) >= lastUsedStep
}

func lockTokens(userRoot string) (func(), error) {
	return lockStore(userRoot, "tokens.lock")
}

func lockStore(userRoot, name string) (func(), error) {
	if err := os.MkdirAll(userRoot, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(userRoot, name), os.O_RDWR|os.O_CREATE, 0o600)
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

func writeTokensLocked(userRoot string, store *TokenStore) error {
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	return replaceStore(TokensPath(userRoot), data)
}

func replaceStore(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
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
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("saving %s: %w", path, err)
	}
	return nil
}

// tokenCache caches parsed tokens.json per user root and hot-reloads on mtime/size changes.
type tokenCache struct {
	mu      sync.Mutex
	entries map[string]cachedTokens
}

type cachedTokens struct {
	stamp  fileStamp
	tokens []ClientToken
}

func newTokenCache() *tokenCache {
	return &tokenCache{entries: map[string]cachedTokens{}}
}

func (c *tokenCache) load(userRoot string) ([]ClientToken, error) {
	st := statFile(TokensPath(userRoot))
	c.mu.Lock()
	if cur, ok := c.entries[userRoot]; ok && cur.stamp == st {
		toks := cur.tokens
		c.mu.Unlock()
		return toks, nil
	}
	c.mu.Unlock()

	if !st.exists {
		c.mu.Lock()
		c.entries[userRoot] = cachedTokens{stamp: st, tokens: nil}
		c.mu.Unlock()
		return nil, nil
	}
	store, err := LoadTokens(userRoot)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.entries[userRoot] = cachedTokens{stamp: st, tokens: store.Tokens}
	c.mu.Unlock()
	return store.Tokens, nil
}

func (c *tokenCache) evict(userRoot string) {
	c.mu.Lock()
	delete(c.entries, userRoot)
	c.mu.Unlock()
}

// authIdentity describes the authenticated caller attached to a request context.
type authIdentity struct {
	User           string
	Client         string
	TokenID        string
	RegistrationID string
	Scope          string
}

func isSelfRevocation(r *http.Request, id string) bool {
	return id != "" && r.Method == http.MethodDelete && r.URL.Path == "/v1/tokens/"+id
}

// checkScope returns an error unless the token's scope allows r. Scopes list
// what they allow, so a new route or an unknown scope is refused.
func (id authIdentity) checkScope(r *http.Request) error {
	if id.Scope == "" {
		return nil
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" ||
		isSelfRevocation(r, id.TokenID) || isSelfRevocation(r, id.RegistrationID) {
		return nil
	}
	route := r.Method + " " + r.URL.Path
	switch id.Scope {
	case scopeUsage:
		switch route {
		case "GET /v1/usage", "GET /v1/limits":
			return nil
		}
		return errors.New("soma: token restricted to usage reporting")
	case scopeInference:
		switch route {
		case "GET /v1/upstreams", "GET /v1/info", "POST /v1/info", "GET /v1/preferences",
			"POST /v1/stream", "POST /v1/abort", "POST /v1/endrun":
			return nil
		}
		if strings.HasPrefix(route, "PUT /v1/blobs/") {
			return nil
		}
		return errors.New("soma: token restricted to inference")
	}
	return errors.New("soma: token has an unknown scope")
}

type authIdentityKey struct{}

func withAuthIdentity(ctx context.Context, id authIdentity) context.Context {
	return context.WithValue(ctx, authIdentityKey{}, id)
}

func authIdentityFromContext(ctx context.Context) (authIdentity, bool) {
	id, ok := ctx.Value(authIdentityKey{}).(authIdentity)
	return id, ok
}

type createTokenRequest struct {
	Client     string `json:"client"`
	Label      string `json:"label"`
	TTLSeconds int64  `json:"ttlSeconds"`
}

type createTokenResponse struct {
	ID        string     `json:"id"`
	Token     string     `json:"token"`
	Client    string     `json:"client"`
	Label     string     `json:"label,omitempty"`
	Created   time.Time  `json:"created"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

type listTokensResponse struct {
	Tokens []TokenInfo `json:"tokens"`
}

type whoamiResponse struct {
	User           string `json:"user"`
	Client         string `json:"client"`
	TokenID        string `json:"token_id"`
	RegistrationID string `json:"registration_id,omitempty"`
	Scope          string `json:"scope,omitempty"`
}

func (s *Server) postToken(w http.ResponseWriter, r *http.Request) {
	var body createTokenRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, false, fmt.Errorf("soma: invalid token request: %w", err))
		return
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: expected one JSON object"))
		return
	}
	if strings.TrimSpace(body.Client) == "" {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: client is required"))
		return
	}
	if body.TTLSeconds < 0 {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: ttlSeconds must not be negative"))
		return
	}
	rec, plaintext, err := MintToken(s.o.Root, body.Client, body.Label, time.Duration(body.TTLSeconds)*time.Second)
	if errors.Is(err, errReservedClient) {
		writeError(w, http.StatusBadRequest, false, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(createTokenResponse{
		ID:        rec.ID,
		Token:     plaintext,
		Client:    rec.Client,
		Label:     rec.Label,
		Created:   rec.Created,
		ExpiresAt: rec.ExpiresAt,
	})
}

func (s *Server) getTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := ListTokens(s.o.Root)
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(listTokensResponse{Tokens: tokens})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := RevokeToken(s.o.Root, id)
	if errors.Is(err, ErrTokenNotFound) {
		writeError(w, http.StatusNotFound, false, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	id, ok := authIdentityFromContext(r.Context())
	if !ok {
		id = authIdentity{User: s.o.User}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(whoamiResponse{
		User:           id.User,
		Client:         id.Client,
		TokenID:        id.TokenID,
		RegistrationID: id.RegistrationID,
		Scope:          id.Scope,
	})
}

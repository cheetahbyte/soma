package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const oidcLoginPath = "/oauth/oidc/login"
const oidcCallbackPath = "/oauth/oidc/callback"
const oidcSessionTTL = 10 * time.Minute

// OIDC stays in the CLI module so the Soma library remains dependency-free.
// Cookies use a process-local key: restarting Soma requires signing in again.
// In single-user mode, token is set and browsers sign in with it instead;
// see token_login.go.
type oidcLogin struct {
	root     string
	config   oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
	cookies  cipher.AEAD
	secure   bool
	token    string
}

type oidcCookie struct {
	Expires  int64  `json:"exp"`
	State    string `json:"state,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
	Verifier string `json:"verifier,omitempty"`
	ReturnTo string `json:"returnTo,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	Subject  string `json:"subject,omitempty"`
	User     string `json:"user,omitempty"`
	LinkID   string `json:"linkID,omitempty"`
}

func oidcFromEnv(ctx context.Context, root string) (*oidcLogin, error) {
	issuer := os.Getenv("SOMA_OIDC_ISSUER")
	clientID := os.Getenv("SOMA_OIDC_CLIENT_ID")
	secret := os.Getenv("SOMA_OIDC_CLIENT_SECRET")
	redirect := os.Getenv("SOMA_OIDC_REDIRECT_URL")
	if issuer == "" && clientID == "" && secret == "" && redirect == "" {
		return nil, nil
	}
	if issuer == "" || clientID == "" || secret == "" || redirect == "" {
		return nil, errors.New("OIDC requires SOMA_OIDC_ISSUER, SOMA_OIDC_CLIENT_ID, SOMA_OIDC_CLIENT_SECRET, and SOMA_OIDC_REDIRECT_URL")
	}
	if !oidcTrustedURL(issuer) || !oidcTrustedURL(redirect) {
		return nil, errors.New("OIDC issuer and redirect URL must use HTTPS (HTTP is allowed only on loopback)")
	}
	u, _ := url.Parse(redirect)
	if u.Path != oidcCallbackPath || u.RawQuery != "" || u.RawPath != "" {
		return nil, fmt.Errorf("OIDC redirect URL must end in %s without a query", oidcCallbackPath)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery failed: %w", err)
	}
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, err
	}
	endpoint := provider.Endpoint()
	if !oidcTrustedURL(endpoint.AuthURL) || !oidcTrustedURL(endpoint.TokenURL) || !oidcTrustedURL(metadata.JWKS) {
		return nil, errors.New("OIDC discovery returned an insecure endpoint")
	}
	cookies, err := newCookieCipher()
	if err != nil {
		return nil, err
	}
	return &oidcLogin{
		root: root, client: client, cookies: cookies, secure: u.Scheme == "https",
		config: oauth2.Config{
			ClientID: clientID, ClientSecret: secret, Endpoint: endpoint,
			RedirectURL: redirect, Scopes: []string{oidc.ScopeOpenID, "profile"},
		},
		verifier: provider.VerifierContext(ctx, &oidc.Config{ClientID: clientID}),
	}, nil
}

func newCookieCipher() (cipher.AEAD, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func oidcTrustedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" &&
		(u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
}

func oidcReturnTo(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 1500 && u.Scheme == "" && u.Host == "" && u.User == nil &&
		u.Fragment == "" && u.RawPath == "" && (u.Path == "/oauth/authorize" || u.Path == "/oauth/device" || u.Path == server.DashboardPath || u.Path == server.SettingsPath)
}

func (o *oidcLogin) cookieName(kind string) string { return o.cookieNameFor(nil, kind) }

// secureFor reports whether cookies need HTTPS. OIDC knows from its redirect
// URL; single-user mode has no configured URL and follows the request.
func (o *oidcLogin) secureFor(r *http.Request) bool {
	if o.token == "" || r == nil {
		return o.secure
	}
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (o *oidcLogin) cookieNameFor(r *http.Request, kind string) string {
	if o.secureFor(r) {
		return "__Host-soma-oidc-" + kind
	}
	return "soma-oidc-" + kind
}

func (o *oidcLogin) setCookie(w http.ResponseWriter, r *http.Request, kind string, value oidcCookie) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	nonce := make([]byte, o.cookies.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := o.cookies.Seal(nonce, nonce, payload, []byte(kind))
	encoded := base64.RawURLEncoding.EncodeToString(sealed)
	if len(encoded) > 3500 {
		return errors.New("OIDC cookie is too large")
	}
	http.SetCookie(w, &http.Cookie{
		Name: o.cookieNameFor(r, kind), Value: encoded, Path: "/", HttpOnly: true,
		Secure: o.secureFor(r), SameSite: http.SameSiteLaxMode, MaxAge: int(oidcSessionTTL.Seconds()),
	})
	return nil
}

func (o *oidcLogin) readCookie(r *http.Request, kind string) (oidcCookie, error) {
	var value oidcCookie
	cookie, err := r.Cookie(o.cookieNameFor(r, kind))
	if err != nil {
		return value, err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil || len(sealed) < o.cookies.NonceSize() || len(cookie.Value) > 3500 {
		return value, errors.New("invalid OIDC cookie")
	}
	n := o.cookies.NonceSize()
	payload, err := o.cookies.Open(nil, sealed[:n], sealed[n:], []byte(kind))
	if err != nil {
		return value, errors.New("invalid OIDC cookie")
	}
	if err := json.Unmarshal(payload, &value); err != nil {
		return value, err
	}
	if time.Now().Unix() >= value.Expires {
		return value, errors.New("expired OIDC cookie")
	}
	return value, nil
}

func (o *oidcLogin) browserUser(r *http.Request) (string, error) {
	session, err := o.readCookie(r, "session")
	if err != nil {
		// An expired/tampered cookie is not an authenticated identity.
		return "", nil
	}
	if o.token != "" {
		if session.User != singleUserName || session.Subject != "" {
			return "", nil
		}
		return session.User, nil
	}
	users, err := server.LoadUsers(o.root)
	if err != nil {
		return "", err
	}
	rec := users.Users[session.User]
	if rec.OIDC == nil || session.LinkID == "" || *rec.OIDC != (server.OIDCIdentity{Issuer: session.Issuer, Subject: session.Subject, ID: session.LinkID}) {
		return "", nil
	}
	return session.User, nil
}

func (o *oidcLogin) wrap(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	if o.token != "" {
		mux.HandleFunc("GET "+tokenLoginPath, o.tokenLoginPage)
		mux.HandleFunc("POST "+tokenLoginPath, o.tokenLogin)
	} else {
		mux.HandleFunc("GET "+oidcLoginPath, o.login)
		mux.HandleFunc("GET "+oidcCallbackPath, o.callback)
	}
	mux.Handle("/", next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		mux.ServeHTTP(w, r)
	})
}

func (o *oidcLogin) login(w http.ResponseWriter, r *http.Request) {
	returnTo := r.URL.Query().Get("return_to")
	if !oidcReturnTo(returnTo) {
		http.Error(w, "Invalid OIDC return path", http.StatusBadRequest)
		return
	}
	state, err := server.GenerateToken()
	if err != nil {
		http.Error(w, "Could not start sign-in", http.StatusInternalServerError)
		return
	}
	nonce, err := server.GenerateToken()
	if err != nil {
		http.Error(w, "Could not start sign-in", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()
	err = o.setCookie(w, r, "flow", oidcCookie{
		Expires: time.Now().Add(oidcSessionTTL).Unix(), State: state,
		Nonce: nonce, Verifier: verifier, ReturnTo: returnTo,
	})
	if err != nil {
		http.Error(w, "Could not start sign-in", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, o.config.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (o *oidcLogin) callback(w http.ResponseWriter, r *http.Request) {
	flow, err := o.readCookie(r, "flow")
	if err != nil || flow.State == "" || subtle.ConstantTimeCompare([]byte(flow.State), []byte(r.URL.Query().Get("state"))) != 1 {
		http.Error(w, "Invalid or expired sign-in; start again", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: o.cookieName("flow"), Path: "/", MaxAge: -1, HttpOnly: true, Secure: o.secure, SameSite: http.SameSiteLaxMode})
	if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		http.Error(w, "Sign-in was not completed", http.StatusUnauthorized)
		return
	}
	ctx := oidc.ClientContext(r.Context(), o.client)
	token, err := o.config.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		http.Error(w, "Sign-in code exchange failed", http.StatusBadGateway)
		return
	}
	raw, _ := token.Extra("id_token").(string)
	identity, err := o.verifier.Verify(ctx, raw)
	if err != nil || identity.Subject == "" || flow.Nonce == "" || subtle.ConstantTimeCompare([]byte(identity.Nonce), []byte(flow.Nonce)) != 1 {
		http.Error(w, "Invalid sign-in identity", http.StatusUnauthorized)
		return
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
		Picture           string `json:"picture"`
	}
	_ = identity.Claims(&claims)
	user, err := server.OIDCUser(o.root, identity.Issuer, identity.Subject, claims.PreferredUsername)
	if err != nil {
		http.Error(w, "Could not open your Soma account", http.StatusInternalServerError)
		return
	}
	if err := server.SetPicture(o.root, user, claims.Picture); err != nil {
		http.Error(w, "Could not open your Soma account", http.StatusInternalServerError)
		return
	}
	users, err := server.LoadUsers(o.root)
	if err != nil {
		http.Error(w, "Could not read account links", http.StatusInternalServerError)
		return
	}
	link := users.Users[user].OIDC
	if link == nil || link.ID == "" || link.Issuer != identity.Issuer || link.Subject != identity.Subject {
		http.Error(w, "Account link changed; start sign-in again", http.StatusForbidden)
		return
	}
	if !oidcReturnTo(flow.ReturnTo) {
		http.Error(w, "Invalid OIDC return path", http.StatusBadRequest)
		return
	}
	err = o.setCookie(w, r, "session", oidcCookie{
		Expires: time.Now().Add(oidcSessionTTL).Unix(), Issuer: identity.Issuer, Subject: identity.Subject,
		User: user, LinkID: link.ID,
	})
	if err != nil {
		http.Error(w, "Could not complete sign-in", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, flow.ReturnTo, http.StatusFound)
}

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/cheetahbyte/soma/internal/server"
)

// Single-user mode: SOMA_TOKEN signs browsers in as the one account, in
// place of OIDC. The session cookie is the same as OIDC's, so approving
// clients and the dashboard work unchanged.
const (
	singleUserName  = "owner"
	tokenLoginPath  = "/oauth/login"
	minTokenLength  = 16
	failedLoginWait = 500 * time.Millisecond
)

func tokenLoginFor(root, token string) (*oidcLogin, error) {
	if len(token) < minTokenLength {
		return nil, errors.New("SOMA_TOKEN must be at least 16 characters; it is the only password to this server")
	}
	if err := server.SingleUser(root, singleUserName); err != nil {
		return nil, err
	}
	cookies, err := newCookieCipher()
	if err != nil {
		return nil, err
	}
	return &oidcLogin{root: root, cookies: cookies, token: token}, nil
}

// loginPath is where the server sends a browser without a session.
func (o *oidcLogin) loginPath() string {
	if o.token != "" {
		return tokenLoginPath
	}
	return oidcLoginPath
}

var tokenLoginTmpl = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Soma — Sign in</title>
<style>
  body { font: 14px/1.5 system-ui, -apple-system, sans-serif; max-width: 360px; margin: 96px auto; padding: 0 16px; -webkit-font-smoothing: antialiased; }
  h1 { font-size: 1.25rem; font-weight: 600; margin: 0 0 4px; }
  p { color: #737373; margin: 0 0 20px; }
  .err { color: #dc2626; margin: 0 0 12px; }
  input { width: 100%; box-sizing: border-box; padding: 9px 11px; border: 1px solid #d4d4d4; border-radius: 8px; font: inherit; background: transparent; color: inherit; }
  button { margin-top: 12px; width: 100%; padding: 9px; border: 0; border-radius: 8px; background: #0a0a0a; color: #fff; font: inherit; font-weight: 500; cursor: pointer; }
  @media (prefers-color-scheme: dark) { body { background: #0a0a0a; color: #ededed; } input { border-color: #333; } button { background: #ededed; color: #0a0a0a; } }
</style>
</head>
<body>
  <h1>Sign in to Soma</h1>
  <p>Enter the server's token, the value of <code>SOMA_TOKEN</code>.</p>
  {{if .Error}}<p class="err">{{.Error}}</p>{{end}}
  <form method="POST" action="` + tokenLoginPath + `">
    <input type="hidden" name="return_to" value="{{.ReturnTo}}">
    <input type="password" name="token" autocomplete="current-password" aria-label="Token" required autofocus>
    <button type="submit">Sign in</button>
  </form>
</body>
</html>
`))

func (o *oidcLogin) renderTokenLogin(w http.ResponseWriter, status int, returnTo, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	tokenLoginTmpl.Execute(w, struct{ ReturnTo, Error string }{returnTo, message})
}

// tokenReturnTo defaults to the dashboard, so the page also works on its own.
func tokenReturnTo(raw string) (string, bool) {
	if raw == "" {
		return server.DashboardPath, true
	}
	return raw, oidcReturnTo(raw)
}

func (o *oidcLogin) tokenLoginPage(w http.ResponseWriter, r *http.Request) {
	returnTo, ok := tokenReturnTo(r.URL.Query().Get("return_to"))
	if !ok {
		http.Error(w, "Invalid return path", http.StatusBadRequest)
		return
	}
	o.renderTokenLogin(w, http.StatusOK, returnTo, "")
}

func (o *oidcLogin) tokenLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	scheme := "http"
	if o.secureFor(r) {
		scheme = "https"
	}
	if r.Header.Get("Origin") != scheme+"://"+r.Host {
		http.Error(w, "Invalid sign-in origin", http.StatusForbidden)
		return
	}
	returnTo, ok := tokenReturnTo(r.PostForm.Get("return_to"))
	if !ok {
		http.Error(w, "Invalid return path", http.StatusBadRequest)
		return
	}
	// Hashing first keeps the comparison constant-time in the length too.
	got, want := sha256.Sum256([]byte(r.PostForm.Get("token"))), sha256.Sum256([]byte(o.token))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		time.Sleep(failedLoginWait)
		o.renderTokenLogin(w, http.StatusUnauthorized, returnTo, "That token is not right.")
		return
	}
	err := o.setCookie(w, r, "session", oidcCookie{Expires: time.Now().Add(oidcSessionTTL).Unix(), User: singleUserName})
	if err != nil {
		http.Error(w, "Could not complete sign-in", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	authCodeTTL         = 60 * time.Second
	deviceCodeTTL       = 10 * time.Minute
	devicePollInterval  = 2
	maxPendingGrants    = 10000
	grantTypeAuthCode   = "authorization_code"
	grantTypeDeviceCode = "urn:ietf:params:oauth:grant-type:device_code"
	userCodeAlphabet    = "BCDFGHJKLMNPQRSTVWXZ23456789"
)

type oauthBackend struct {
	multiUser       bool
	verify          func(username, secret string) (user string, userRoot string, ok bool, err error)
	browserUser     func(*http.Request) (string, error)
	browserLoginURL string
}

type authCodeEntry struct {
	User          string
	UserRoot      string
	ClientID      string
	Label         string
	RedirectURI   string
	CodeChallenge string
	ExpiresAt     time.Time
}

type deviceGrantEntry struct {
	DeviceCode string
	UserCode   string // normalized (uppercase, no hyphen)
	ClientID   string
	Label      string
	ExpiresAt  time.Time
	Approved   bool
	User       string
	UserRoot   string
}

type oauthHandler struct {
	backend oauthBackend
	mux     *http.ServeMux
	now     func() time.Time

	mu        sync.Mutex
	codes     map[string]authCodeEntry
	devices   map[string]*deviceGrantEntry
	userCodes map[string]string // normalized user_code -> device_code
}

func newOAuthHandler(backend oauthBackend) *oauthHandler {
	h := &oauthHandler{
		backend:   backend,
		mux:       http.NewServeMux(),
		now:       time.Now,
		codes:     map[string]authCodeEntry{},
		devices:   map[string]*deviceGrantEntry{},
		userCodes: map[string]string{},
	}
	h.mux.HandleFunc("GET /oauth/authorize", h.getAuthorize)
	h.mux.HandleFunc("POST /oauth/authorize", h.postAuthorize)
	h.mux.HandleFunc("GET /oauth/device", h.getDevice)
	h.mux.HandleFunc("POST /oauth/device", h.postDevice)
	h.mux.HandleFunc("POST /oauth/token", h.postToken)
	return h
}

// verify gives explicit credentials priority. An empty secret reaches the
// backend only after a trusted browser identity has been established.
func (h *oauthHandler) verify(r *http.Request, username, secret string) (string, string, bool, error) {
	if secret != "" {
		return h.backend.verify(username, secret)
	}
	if h.backend.browserUser == nil {
		return "", "", false, nil
	}
	user, err := h.backend.browserUser(r)
	if err != nil {
		return "", "", false, err
	}
	if user == "" {
		return "", "", false, nil
	}
	if r.Method == http.MethodPost && r.Header.Get("Origin") != requestScheme(r)+"://"+r.Host {
		return "", "", false, errors.New("invalid approval origin")
	}
	if !ValidUsername(user) {
		return "", "", false, errors.New("invalid browser identity")
	}
	user, root, ok, err := h.backend.verify(user, "")
	if err == nil && !ok {
		err = errors.New("invalid browser identity")
	}
	return user, root, ok, err
}

func (h *oauthHandler) loginURL(r *http.Request) string {
	if h.backend.browserLoginURL == "" {
		return ""
	}
	u, err := url.Parse(h.backend.browserLoginURL)
	if err != nil {
		return ""
	}
	returnTo := r.URL.RequestURI()
	if r.Method == http.MethodPost {
		// Preserve the approval request, never credentials, after a failed POST.
		params := url.Values{}
		for _, key := range []string{"response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "label", "user_code"} {
			if value := r.Form.Get(key); value != "" {
				params.Set(key, value)
			}
		}
		returnTo = r.URL.Path + "?" + params.Encode()
	}
	q := u.Query()
	q.Set("return_to", returnTo)
	u.RawQuery = q.Encode()
	return u.String()
}

func (h *oauthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	h.mux.ServeHTTP(w, r)
}

func (h *oauthHandler) pruneLocked(now time.Time) {
	for k, c := range h.codes {
		if now.After(c.ExpiresAt) {
			delete(h.codes, k)
		}
	}
	for k, d := range h.devices {
		if now.After(d.ExpiresAt) {
			delete(h.devices, k)
			delete(h.userCodes, d.UserCode)
		}
	}
}

func validateLoopbackRedirectURI(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("redirect_uri is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid redirect_uri")
	}
	if u.Scheme != "http" {
		return nil, errors.New("redirect_uri must use http loopback")
	}
	if u.User != nil {
		return nil, errors.New("redirect_uri must not contain userinfo")
	}
	if u.Fragment != "" {
		return nil, errors.New("redirect_uri must not contain fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return nil, errors.New("redirect_uri host must be 127.0.0.1 or localhost")
	}
	portStr := u.Port()
	if portStr == "" {
		return nil, errors.New("redirect_uri must include a port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("redirect_uri has invalid port")
	}
	return u, nil
}

type authorizeParams struct {
	ResponseType        string
	ClientID            string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	State               string
	Label               string
}

func validateAuthorizeParams(p authorizeParams) (*url.URL, error) {
	if p.ResponseType != "code" {
		return nil, errors.New("response_type must be code")
	}
	if strings.TrimSpace(p.ClientID) == "" {
		return nil, errors.New("client_id is required")
	}
	if len(p.ClientID) > 128 {
		return nil, errors.New("client_id is too long")
	}
	if len(p.Label) > 256 {
		return nil, errors.New("label is too long")
	}
	if p.CodeChallengeMethod != "S256" {
		return nil, errors.New("code_challenge_method must be S256")
	}
	if strings.TrimSpace(p.CodeChallenge) == "" {
		return nil, errors.New("code_challenge is required")
	}
	return validateLoopbackRedirectURI(p.RedirectURI)
}

var authorizeTmpl = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Soma — Authorize Client</title>
<style>
  body { font-family: system-ui, -apple-system, sans-serif; max-width: 420px; margin: 48px auto; padding: 0 16px; color: #111; }
  h1 { font-size: 1.25rem; margin-bottom: 0.5rem; }
  .meta { background: #f5f5f5; padding: 12px; border-radius: 6px; margin: 16px 0; font-size: 0.9rem; }
  .err { color: #b91c1c; background: #fee2e2; padding: 10px 12px; border-radius: 6px; margin: 12px 0; font-size: 0.9rem; }
  label { display: block; margin-top: 12px; font-size: 0.9rem; font-weight: 500; }
  input[type=text], input[type=password] { width: 100%; box-sizing: border-box; padding: 8px 10px; margin-top: 4px; border: 1px solid #ccc; border-radius: 6px; font-size: 1rem; }
  button { margin-top: 16px; width: 100%; padding: 10px; background: #111; color: #fff; border: 0; border-radius: 6px; font-size: 1rem; cursor: pointer; }
</style>
</head>
<body>
  <h1>Authorize access to Soma</h1>
  <div class="meta">
    <div><strong>Client:</strong> {{.ClientID}}</div>
    {{if .Label}}<div><strong>Label:</strong> {{.Label}}</div>{{end}}
  </div>
  {{if .Error}}<div class="err">{{.Error}}</div>{{end}}
  <form method="POST" action="/oauth/authorize">
    <input type="hidden" name="response_type" value="{{.ResponseType}}">
    <input type="hidden" name="client_id" value="{{.ClientID}}">
    <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
    <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
    <input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
    <input type="hidden" name="state" value="{{.State}}">
    <input type="hidden" name="label" value="{{.Label}}">
    {{if .BrowserUser}}
    {{else if .MultiUser}}
    <label for="username">Username</label>
    <input id="username" name="username" type="text" autocomplete="username" required autofocus>
    <label for="password">Password or Root Token</label>
    <input id="password" name="password" type="password" autocomplete="current-password" required>
    {{else}}
    <label for="password">Server Token</label>
    <input id="password" name="password" type="password" required autofocus>
    {{end}}
    <button type="submit">Approve{{if .BrowserUser}} as {{.BrowserUser}}{{end}}</button>
    {{if .LoginURL}}<a href="{{.LoginURL}}">Sign in with SSO</a>{{end}}
  </form>
</body>
</html>
`))

type authorizeView struct {
	authorizeParams
	MultiUser   bool
	Error       string
	BrowserUser string
	LoginURL    string
}

func (h *oauthHandler) getAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := authorizeParams{
		ResponseType:        q.Get("response_type"),
		ClientID:            strings.TrimSpace(q.Get("client_id")),
		RedirectURI:         q.Get("redirect_uri"),
		CodeChallenge:       q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"),
		State:               q.Get("state"),
		Label:               strings.TrimSpace(q.Get("label")),
	}
	if _, err := validateAuthorizeParams(p); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	user, _, _, err := h.verify(r, "", "")
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = authorizeTmpl.Execute(w, authorizeView{
		BrowserUser:     user,
		LoginURL:        h.loginURL(r),
		authorizeParams: p,
		MultiUser:       h.backend.multiUser,
	})
}

func (h *oauthHandler) postAuthorize(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	p := authorizeParams{
		ResponseType:        r.FormValue("response_type"),
		ClientID:            strings.TrimSpace(r.FormValue("client_id")),
		RedirectURI:         r.FormValue("redirect_uri"),
		CodeChallenge:       r.FormValue("code_challenge"),
		CodeChallengeMethod: r.FormValue("code_challenge_method"),
		State:               r.FormValue("state"),
		Label:               strings.TrimSpace(r.FormValue("label")),
	}
	redir, err := validateAuthorizeParams(p)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	secret := r.FormValue("password")
	if secret == "" {
		secret = r.FormValue("token")
	}
	user, userRoot, ok, err := h.verify(r, username, secret)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	if !ok {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = authorizeTmpl.Execute(w, authorizeView{
			authorizeParams: p,
			MultiUser:       h.backend.multiUser,
			Error:           "Invalid credentials.",
			LoginURL:        h.loginURL(r),
		})
		return
	}

	code, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate authorization code")
		return
	}
	now := h.now()
	h.mu.Lock()
	h.pruneLocked(now)
	if len(h.codes) >= maxPendingGrants {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "too many pending authorizations")
		return
	}
	h.codes[code] = authCodeEntry{
		User:          user,
		UserRoot:      userRoot,
		ClientID:      p.ClientID,
		Label:         p.Label,
		RedirectURI:   p.RedirectURI,
		CodeChallenge: p.CodeChallenge,
		ExpiresAt:     now.Add(authCodeTTL),
	}
	h.mu.Unlock()

	q := redir.Query()
	q.Set("code", code)
	if p.State != "" {
		q.Set("state", p.State)
	}
	redir.RawQuery = q.Encode()
	http.Redirect(w, r, redir.String(), http.StatusFound)
}

var deviceTmpl = template.Must(template.New("device").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Soma — Device Authorization</title>
<style>
  body { font-family: system-ui, -apple-system, sans-serif; max-width: 420px; margin: 48px auto; padding: 0 16px; color: #111; }
  h1 { font-size: 1.25rem; margin-bottom: 0.5rem; }
  .err { color: #b91c1c; background: #fee2e2; padding: 10px 12px; border-radius: 6px; margin: 12px 0; font-size: 0.9rem; }
  .ok { color: #166534; background: #dcfce7; padding: 12px; border-radius: 6px; margin: 16px 0; font-size: 0.95rem; }
  label { display: block; margin-top: 12px; font-size: 0.9rem; font-weight: 500; }
  input[type=text], input[type=password] { width: 100%; box-sizing: border-box; padding: 8px 10px; margin-top: 4px; border: 1px solid #ccc; border-radius: 6px; font-size: 1rem; }
  button { margin-top: 16px; width: 100%; padding: 10px; background: #111; color: #fff; border: 0; border-radius: 6px; font-size: 1rem; cursor: pointer; }
</style>
</head>
<body>
  <h1>Authorize a device</h1>
  {{if .Approved}}
  <div class="ok">Device approved. You may close this window and return to your terminal.</div>
  {{else}}
  {{if .Error}}<div class="err">{{.Error}}</div>{{end}}
  <form method="POST" action="/oauth/device">
    <label for="user_code">Device Code</label>
    <input id="user_code" name="user_code" type="text" placeholder="XXXX-XXXX" value="{{.UserCode}}" required autofocus>
    {{if .BrowserUser}}
    {{else if .MultiUser}}
    <label for="username">Username</label>
    <input id="username" name="username" type="text" autocomplete="username" required>
    <label for="password">Password or Root Token</label>
    <input id="password" name="password" type="password" autocomplete="current-password" required>
    {{else}}
    <label for="password">Server Token</label>
    <input id="password" name="password" type="password" required>
    {{end}}
    <button type="submit">Approve{{if .BrowserUser}} as {{.BrowserUser}}{{end}}</button>
    {{if .LoginURL}}<a href="{{.LoginURL}}">Sign in with SSO</a>{{end}}
  </form>
  {{end}}
</body>
</html>
`))

type deviceView struct {
	BrowserUser string
	LoginURL    string
	MultiUser   bool
	UserCode    string
	Error       string
	Approved    bool
}

func (h *oauthHandler) getDevice(w http.ResponseWriter, r *http.Request) {
	user, _, _, err := h.verify(r, "", "")
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = deviceTmpl.Execute(w, deviceView{
		BrowserUser: user,
		LoginURL:    h.loginURL(r),
		MultiUser:   h.backend.multiUser,
		UserCode:    strings.TrimSpace(r.URL.Query().Get("user_code")),
	})
}

type devicePostPayload struct {
	ClientID string `json:"client_id"`
	Label    string `json:"label"`
	UserCode string `json:"user_code"`
	Username string `json:"username"`
	Password string `json:"password"`
	Token    string `json:"token"`
}

func parseDevicePost(r *http.Request) (devicePostPayload, bool, error) {
	var p devicePostPayload
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
		if err := dec.Decode(&p); err != nil {
			return p, true, err
		}
		return p, true, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		return p, false, err
	}
	p.ClientID = r.FormValue("client_id")
	p.Label = r.FormValue("label")
	p.UserCode = r.FormValue("user_code")
	p.Username = r.FormValue("username")
	p.Password = r.FormValue("password")
	p.Token = r.FormValue("token")
	return p, false, nil
}

func generateUserCode() (formatted string, normalized string, err error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	var out [8]byte
	n := byte(len(userCodeAlphabet))
	for i := range out {
		out[i] = userCodeAlphabet[raw[i]%n]
	}
	norm := string(out[:])
	return norm[:4] + "-" + norm[4:], norm, nil
}

func normalizeUserCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return "https"
	}
	return "http"
}

func (h *oauthHandler) postDevice(w http.ResponseWriter, r *http.Request) {
	p, isJSON, err := parseDevicePost(r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}

	// Browser/user approval carries user_code; device authorization initiation carries client_id.
	if strings.TrimSpace(p.UserCode) != "" {
		h.approveDevice(w, r, p, isJSON)
		return
	}

	clientID := strings.TrimSpace(p.ClientID)
	label := strings.TrimSpace(p.Label)
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}
	if len(clientID) > 128 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id is too long")
		return
	}
	if len(label) > 256 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "label is too long")
		return
	}

	deviceCode, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate device code")
		return
	}
	userCodeFormatted, userCodeNorm, err := generateUserCode()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate user code")
		return
	}

	now := h.now()
	h.mu.Lock()
	h.pruneLocked(now)
	if len(h.devices) >= maxPendingGrants {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "too many pending device authorizations")
		return
	}
	h.devices[deviceCode] = &deviceGrantEntry{
		DeviceCode: deviceCode,
		UserCode:   userCodeNorm,
		ClientID:   clientID,
		Label:      label,
		ExpiresAt:  now.Add(deviceCodeTTL),
	}
	h.userCodes[userCodeNorm] = deviceCode
	h.mu.Unlock()

	host := r.Host
	if host == "" {
		host = "localhost"
	}
	verificationURI := requestScheme(r) + "://" + host + "/oauth/device"

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"device_code":      deviceCode,
		"user_code":        userCodeFormatted,
		"verification_uri": verificationURI,
		"expires_in":       int(deviceCodeTTL / time.Second),
		"interval":         devicePollInterval,
	})
}

func (h *oauthHandler) approveDevice(w http.ResponseWriter, r *http.Request, p devicePostPayload, isJSON bool) {
	username := strings.TrimSpace(p.Username)
	secret := p.Password
	if secret == "" {
		secret = p.Token
	}
	user, userRoot, ok, err := h.verify(r, username, secret)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	if !ok {
		if isJSON {
			writeOAuthError(w, http.StatusUnauthorized, "access_denied", "invalid credentials")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = deviceTmpl.Execute(w, deviceView{
			MultiUser: h.backend.multiUser,
			UserCode:  p.UserCode,
			Error:     "Invalid credentials.",
			LoginURL:  h.loginURL(r),
		})
		return
	}

	norm := normalizeUserCode(p.UserCode)
	now := h.now()
	h.mu.Lock()
	h.pruneLocked(now)
	deviceCode, exists := h.userCodes[norm]
	var grant *deviceGrantEntry
	if exists {
		grant = h.devices[deviceCode]
	}
	if grant == nil || now.After(grant.ExpiresAt) || grant.Approved {
		h.mu.Unlock()
		if isJSON {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired user code")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = deviceTmpl.Execute(w, deviceView{
			MultiUser:   h.backend.multiUser,
			UserCode:    p.UserCode,
			Error:       "Invalid or expired device code.",
			LoginURL:    h.loginURL(r),
			BrowserUser: user,
		})
		return
	}
	grant.Approved = true
	grant.User = user
	grant.UserRoot = userRoot
	h.mu.Unlock()

	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "approved"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = deviceTmpl.Execute(w, deviceView{
		MultiUser: h.backend.multiUser,
		Approved:  true,
	})
}

type tokenExchangeRequest struct {
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
	CodeVerifier string `json:"code_verifier"`
	RedirectURI  string `json:"redirect_uri"`
	ClientID     string `json:"client_id"`
	DeviceCode   string `json:"device_code"`
}

func parseTokenExchange(r *http.Request) (tokenExchangeRequest, error) {
	var req tokenExchangeRequest
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
		if err := dec.Decode(&req); err != nil {
			return req, err
		}
		return req, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		return req, err
	}
	req.GrantType = r.FormValue("grant_type")
	req.Code = r.FormValue("code")
	req.CodeVerifier = r.FormValue("code_verifier")
	req.RedirectURI = r.FormValue("redirect_uri")
	req.ClientID = r.FormValue("client_id")
	req.DeviceCode = r.FormValue("device_code")
	return req, nil
}

type tokenExchangeResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	TokenID     string `json:"token_id"`
	User        string `json:"user"`
	Client      string `json:"client"`
}

func (h *oauthHandler) postToken(w http.ResponseWriter, r *http.Request) {
	req, err := parseTokenExchange(r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid token request")
		return
	}
	switch req.GrantType {
	case grantTypeAuthCode:
		h.exchangeAuthCode(w, req)
	case grantTypeDeviceCode:
		h.exchangeDeviceCode(w, req)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported grant_type")
	}
}

func (h *oauthHandler) exchangeAuthCode(w http.ResponseWriter, req tokenExchangeRequest) {
	if req.Code == "" || req.CodeVerifier == "" || req.RedirectURI == "" || strings.TrimSpace(req.ClientID) == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code, code_verifier, redirect_uri, and client_id are required")
		return
	}
	now := h.now()
	h.mu.Lock()
	h.pruneLocked(now)
	entry, ok := h.codes[req.Code]
	if ok {
		delete(h.codes, req.Code) // single-use
	}
	h.mu.Unlock()

	if !ok || now.After(entry.ExpiresAt) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired authorization code")
		return
	}
	if entry.ClientID != strings.TrimSpace(req.ClientID) || entry.RedirectURI != req.RedirectURI {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "client_id or redirect_uri mismatch")
		return
	}
	sum := sha256.Sum256([]byte(req.CodeVerifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(computed), []byte(entry.CodeChallenge)) != 1 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid code_verifier")
		return
	}

	ct, plaintext, err := MintToken(entry.UserRoot, entry.ClientID, entry.Label, 0)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to issue token")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tokenExchangeResponse{
		AccessToken: plaintext,
		TokenType:   "Bearer",
		TokenID:     ct.ID,
		User:        entry.User,
		Client:      entry.ClientID,
	})
}

func (h *oauthHandler) exchangeDeviceCode(w http.ResponseWriter, req tokenExchangeRequest) {
	if req.DeviceCode == "" || strings.TrimSpace(req.ClientID) == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "device_code and client_id are required")
		return
	}
	now := h.now()
	h.mu.Lock()
	grant, ok := h.devices[req.DeviceCode]
	if !ok {
		h.pruneLocked(now)
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "unknown device_code")
		return
	}
	if grant.ClientID != strings.TrimSpace(req.ClientID) {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		return
	}
	if now.After(grant.ExpiresAt) {
		delete(h.devices, req.DeviceCode)
		delete(h.userCodes, grant.UserCode)
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "expired_token", "device_code has expired")
		return
	}
	if !grant.Approved {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "authorization_pending", "authorization is pending")
		return
	}
	// Approved: consume single-use device grant.
	user, userRoot, clientID, label := grant.User, grant.UserRoot, grant.ClientID, grant.Label
	delete(h.devices, req.DeviceCode)
	delete(h.userCodes, grant.UserCode)
	h.mu.Unlock()

	ct, plaintext, err := MintToken(userRoot, clientID, label, 0)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to issue token")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tokenExchangeResponse{
		AccessToken: plaintext,
		TokenType:   "Bearer",
		TokenID:     ct.ID,
		User:        user,
		Client:      clientID,
	})
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

// ComputePKCEChallenge returns the RFC 7636 S256 code_challenge for verifier.
func ComputePKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

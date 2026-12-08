package server

import (
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
)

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

//go:embed oauth_authorize.html
var authorizeHTML string

var authorizeTmpl = template.Must(template.New("authorize").Parse(authorizeHTML))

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

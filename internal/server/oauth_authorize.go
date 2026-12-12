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

func (h *oauthHandler) validateAuthorizeParams(p authorizeParams) (*url.URL, error) {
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
	callback := h.backend.usageRedirectURL
	if p.UsageOnly() {
		if callback == "" || p.RedirectURI != callback || strings.ContainsAny(callback, "?# ") {
			return nil, errors.New("invalid usage redirect_uri")
		}
		u, err := url.Parse(callback)
		if err != nil || u.Hostname() == "" || u.User != nil {
			return nil, errors.New("invalid usage redirect_uri")
		}
		if u.Scheme == "https" {
			return u, nil
		}
		return validateLoopbackRedirectURI(callback)
	}
	u, err := validateLoopbackRedirectURI(p.RedirectURI)
	if err == nil && callback != "" {
		// A query string must not turn the reporting callback into a full-access one.
		if registered, err := url.Parse(callback); err == nil && registered.Scheme == u.Scheme && strings.EqualFold(registered.Host, u.Host) && registered.Path == u.Path {
			return nil, errors.New("redirect_uri reserved for usage-export")
		}
	}
	return u, err
}

func (p authorizeParams) UsageOnly() bool { return p.ClientID == usageClientID }

//go:embed oauth_authorize.html
var authorizeHTML string

var authorizeTmpl = template.Must(template.New("authorize").Parse(authorizeHTML))

type authorizeView struct {
	authorizeParams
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
	if _, err := h.validateAuthorizeParams(p); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	user, _, _, err := h.verify(r)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = authorizeTmpl.Execute(w, authorizeView{
		BrowserUser:     user,
		LoginURL:        h.loginURL(r),
		authorizeParams: p,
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
	redir, err := h.validateAuthorizeParams(p)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	user, userRoot, ok, err := h.verify(r)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	if !ok {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = authorizeTmpl.Execute(w, authorizeView{
			authorizeParams: p,
			Error:           "Sign in to approve.",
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

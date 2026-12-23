package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	usageClientID       = "usage-export"
	authCodeTTL         = 60 * time.Second
	deviceCodeTTL       = 10 * time.Minute
	devicePollInterval  = 2
	maxPendingGrants    = 10000
	grantTypeAuthCode   = "authorization_code"
	grantTypeDeviceCode = "urn:ietf:params:oauth:grant-type:device_code"
	userCodeAlphabet    = "BCDFGHJKLMNPQRSTVWXZ23456789"
)

type oauthBackend struct {
	registry registrationStore
	// browserUser is the trusted SSO session lookup; "" means no session.
	browserUser func(*http.Request) (string, error)
	// userRoot resolves a signed-in user's account; ok is false when it is gone.
	userRoot         func(user string) (root string, ok bool, err error)
	browserLoginURL  string
	usageRedirectURL string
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
	DeviceCode   string
	UserCode     string // normalized (uppercase, no hyphen)
	ClientID     string
	Label        string
	Scope        string // "" grants full access
	ExpiresAt    time.Time
	Approved     bool
	User         string
	UserRoot     string
	Registration *registrationIntent
}

type oauthHandler struct {
	backend oauthBackend
	mux     *http.ServeMux
	now     func() time.Time

	mu               sync.Mutex
	codes            map[string]authCodeEntry
	devices          map[string]*deviceGrantEntry
	userCodes        map[string]string            // normalized user_code -> device_code
	approvals        map[string]*deviceGrantEntry // inference approval ID -> grant
	enrollmentMisses map[string]int               // authenticated authority ID -> misses this minute
	enrollmentWindow int64
}

func newOAuthHandler(backend oauthBackend) *oauthHandler {
	h := &oauthHandler{
		backend:          backend,
		mux:              http.NewServeMux(),
		now:              time.Now,
		codes:            map[string]authCodeEntry{},
		devices:          map[string]*deviceGrantEntry{},
		userCodes:        map[string]string{},
		approvals:        map[string]*deviceGrantEntry{},
		enrollmentMisses: map[string]int{},
	}
	h.mux.HandleFunc("GET /oauth/authorize", h.getAuthorize)
	h.mux.HandleFunc("POST /oauth/authorize", h.postAuthorize)
	h.mux.HandleFunc("GET /oauth/device", h.getDevice)
	h.mux.HandleFunc("POST /oauth/device", h.postDevice)
	h.mux.HandleFunc("POST /oauth/token", h.postToken)
	h.mux.HandleFunc("POST /oauth/device/register", h.postRegister)
	h.mux.HandleFunc("POST /oauth/device/complete", h.postComplete)
	h.mux.HandleFunc("POST /oauth/enroll", h.postEnroll)
	return h
}

// verify returns the account of the request's SSO session. A POST must also
// come from this origin.
func (h *oauthHandler) verify(r *http.Request) (string, string, bool, error) {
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
	if r.Method == http.MethodPost && !sameOrigin(r) {
		return "", "", false, errors.New("invalid approval origin")
	}
	if !ValidUsername(user) {
		return "", "", false, errors.New("invalid browser identity")
	}
	root, ok, err := h.backend.userRoot(user)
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
	for _, d := range h.devices {
		if !now.Before(d.ExpiresAt) || (d.Registration != nil && expiredRegistration(d.Registration.CredentialExpiresAt, now)) {
			h.removeDeviceLocked(d)
		}
	}
}

func (h *oauthHandler) removeDeviceLocked(d *deviceGrantEntry) {
	delete(h.devices, d.DeviceCode)
	delete(h.userCodes, d.UserCode)
	if d.Registration != nil {
		delete(h.approvals, d.Registration.ApprovalID)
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

// sameOrigin reports whether a browser sent r from a page of this server.
func sameOrigin(r *http.Request) bool {
	return r.Header.Get("Origin") == requestScheme(r)+"://"+r.Host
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

package server

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"strings"
	"time"
)

//go:embed oauth_device.html
var deviceHTML string

var deviceTmpl = template.Must(template.New("device").Parse(deviceHTML))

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

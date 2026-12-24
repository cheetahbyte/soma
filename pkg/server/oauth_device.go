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
	BrowserUser        string
	LoginURL           string
	UserCode           string
	Error              string
	Approved           bool
	EnrollmentApproved bool
	Request            *deviceRequest // the pending request a signed-in person reviews
}

// deviceRequest is what the approval page shows about a pending grant.
type deviceRequest struct {
	ClientID            string
	Label               string
	InferenceOnly       bool
	Thumbprint          string
	CredentialExpiresAt string
}

func renderDevice(w http.ResponseWriter, status int, v deviceView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Not no-referrer: browsers then send "Origin: null" with the approval, which
	// verify refuses. The code in the link still never leaves this origin.
	w.Header().Set("Referrer-Policy", "same-origin")
	// A link opens this page with the code filled in, so it must not be framed.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = deviceTmpl.Execute(w, v)
}

// pendingLocked returns the grant awaiting approval under userCode, or nil.
func (h *oauthHandler) pendingLocked(userCode string) *deviceGrantEntry {
	h.pruneLocked(h.now())
	grant := h.devices[h.userCodes[normalizeUserCode(userCode)]]
	if grant == nil || grant.Approved || (grant.Registration != nil && grant.Registration.Role != roleEnroll) {
		return nil
	}
	return grant
}

// getDevice asks for a code, or shows the request behind the code in the
// link. It never approves; only the POST from that page does.
func (h *oauthHandler) getDevice(w http.ResponseWriter, r *http.Request) {
	user, _, _, err := h.verify(r)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	v := deviceView{
		BrowserUser: user,
		LoginURL:    h.loginURL(r),
		UserCode:    strings.TrimSpace(r.URL.Query().Get("user_code")),
	}
	status := http.StatusOK
	if user != "" && v.UserCode != "" {
		h.mu.Lock()
		if grant := h.pendingLocked(v.UserCode); grant != nil {
			v.UserCode = formatUserCode(grant.UserCode)
			v.Request = &deviceRequest{ClientID: grant.ClientID, Label: grant.Label, InferenceOnly: grant.Scope == scopeInference}
			if reg := grant.Registration; reg != nil {
				v.Request.Thumbprint = reg.Thumbprint
				if reg.CredentialExpiresAt != 0 {
					v.Request.CredentialExpiresAt = time.Unix(reg.CredentialExpiresAt, 0).UTC().Format(time.RFC3339)
				}
			}
		} else {
			status, v.Error = http.StatusBadRequest, "Invalid or expired device code."
		}
		h.mu.Unlock()
	}
	renderDevice(w, status, v)
}

type devicePostPayload struct {
	ClientID string `json:"client_id"`
	Label    string `json:"label"`
	Scope    string `json:"scope"`
	UserCode string `json:"user_code"`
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
	p.Scope = r.FormValue("scope")
	p.UserCode = r.FormValue("user_code")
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
	return formatUserCode(norm), norm, nil
}

// newUserCodeLocked avoids assigning a code to two live grants.
func (h *oauthHandler) newUserCodeLocked() (string, string, error) {
	for {
		formatted, norm, err := generateUserCode()
		if err != nil || h.userCodes[norm] == "" {
			return formatted, norm, err
		}
	}
}

func formatUserCode(norm string) string { return norm[:4] + "-" + norm[4:] }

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
	if clientID == usageClientID {
		writeOAuthError(w, http.StatusBadRequest, "unauthorized_client", errReservedClient.Error())
		return
	}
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

	scope := strings.TrimSpace(p.Scope)
	if scope != "" && scope != scopeInference {
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "the only device scope is "+scopeInference)
		return
	}

	deviceCode, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate device code")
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
	userCodeFormatted, userCodeNorm, err := h.newUserCodeLocked()
	if err != nil {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate user code")
		return
	}
	h.devices[deviceCode] = &deviceGrantEntry{
		DeviceCode: deviceCode,
		UserCode:   userCodeNorm,
		ClientID:   clientID,
		Label:      label,
		Scope:      scope,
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
		"device_code":               deviceCode,
		"user_code":                 userCodeFormatted,
		"verification_uri":          verificationURI,
		"verification_uri_complete": verificationURI + "?user_code=" + userCodeFormatted,
		"expires_in":                int(deviceCodeTTL / time.Second),
		"interval":                  devicePollInterval,
	})
}

func (h *oauthHandler) approveDevice(w http.ResponseWriter, r *http.Request, p devicePostPayload, isJSON bool) {
	user, userRoot, ok, err := h.verify(r)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "authentication check failed")
		return
	}
	if !ok {
		if isJSON {
			writeOAuthError(w, http.StatusUnauthorized, "access_denied", "sign in to approve")
			return
		}
		renderDevice(w, http.StatusUnauthorized, deviceView{
			UserCode: p.UserCode,
			Error:    "Sign in to approve.",
			LoginURL: h.loginURL(r),
		})
		return
	}

	h.mu.Lock()
	grant := h.pendingLocked(p.UserCode)
	if grant == nil {
		h.mu.Unlock()
		if isJSON {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired user code")
			return
		}
		renderDevice(w, http.StatusBadRequest, deviceView{
			UserCode:    p.UserCode,
			Error:       "Invalid or expired device code.",
			LoginURL:    h.loginURL(r),
			BrowserUser: user,
		})
		return
	}
	enrollment := grant.Registration != nil
	if enrollment && (isJSON || r.Header.Get("Authorization") != "" ||
		r.PostForm.Get("approve_enrollment") != grant.Registration.Thumbprint || r.PostForm.Get("account") != user ||
		expiredRegistration(grant.Registration.CredentialExpiresAt, h.now())) {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "explicit browser consent is required")
		return
	}
	if !enrollment && r.PostForm.Get("approve_enrollment") != "" {
		h.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "not an enrollment request")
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
	renderDevice(w, http.StatusOK, deviceView{Approved: true, EnrollmentApproved: enrollment})
}

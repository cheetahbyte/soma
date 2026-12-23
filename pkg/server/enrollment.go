package server

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	roleEnroll           = "enroll"
	roleInference        = "inference"
	maxInferenceLifetime = 24 * time.Hour
	maxEnrollmentMisses  = 10
)

type registrationIntent struct {
	ApprovalID          string
	Thumbprint          string
	Role                string
	CredentialExpiresAt int64
	ApprovedBy          string
	NextPoll            time.Time
}

// registrationPeer takes the identity from a full TLS handshake, never from
// proxy headers. TLS validates proof of possession; the leaf is a key container,
// not a CA assertion about the account.
// A verified request proof (see requestproof.go) supplies the key instead.
func registrationPeer(r *http.Request, now time.Time) (string, bool) {
	if key, ok := proofThumbprint(r); ok {
		return key, len(r.Header.Values("Authorization")) == 0
	}
	state := r.TLS
	if state == nil || !state.HandshakeComplete || state.Version != tls.VersionTLS13 || state.DidResume || len(state.PeerCertificates) != 1 || len(r.Header.Values("Authorization")) != 0 {
		return "", false
	}
	leaf := state.PeerCertificates[0]
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) || (leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return "", false
	}
	return HashToken(string(leaf.RawSubjectPublicKeyInfo)), true
}

func readRegistrationJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	d.DisallowUnknownFields()
	return d.Decode(into) == nil && errors.Is(d.Decode(new(json.RawMessage)), io.EOF)
}

func (h *oauthHandler) postRegister(w http.ResponseWriter, r *http.Request) {
	now := h.now()
	key, ok := registrationPeer(r, now)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ClientID  string `json:"client_id"`
		Label     string `json:"label"`
		Role      string `json:"role"`
		ExpiresAt *int64 `json:"credential_expires_at"`
	}
	if !readRegistrationJSON(w, r, &req) || req.ClientID != "callosum" || (req.Role != roleEnroll && req.Role != roleInference) || (req.Role == roleInference && req.ExpiresAt == nil) || len(req.Label) > 256 {
		writeOAuthError(w, 400, "invalid_request", "expected a callosum registration request with valid role, label and expiry")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now = h.now()
	var expires int64
	if req.ExpiresAt != nil {
		expires = *req.ExpiresAt
	}
	if !validRegistrationExpiry(req.Role, expires, now) {
		writeOAuthError(w, 400, "invalid_request", "credential expiry is outside the permitted lifetime")
		return
	}
	h.pruneLocked(now)
	if len(h.devices) >= maxPendingGrants {
		writeOAuthError(w, 503, "temporarily_unavailable", "too many pending device authorizations")
		return
	}
	used, err := h.backend.registry.hasKey(key)
	if err != nil {
		writeOAuthError(w, 500, "server_error", "could not read registrations")
		return
	}
	if used {
		writeOAuthError(w, 400, "invalid_grant", "key has already been registered")
		return
	}
	deviceCode, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, 500, "server_error", "could not start registration")
		return
	}
	approvalID, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, 500, "server_error", "could not start registration")
		return
	}
	var userCode, normalized string
	if req.Role == roleEnroll {
		userCode, normalized, err = h.newUserCodeLocked()
		if err != nil {
			writeOAuthError(w, 500, "server_error", "could not start registration")
			return
		}
	}
	grant := &deviceGrantEntry{
		DeviceCode: deviceCode, UserCode: normalized, ClientID: req.ClientID, Label: strings.TrimSpace(req.Label), ExpiresAt: now.Add(deviceCodeTTL),
		Registration: &registrationIntent{ApprovalID: approvalID, Thumbprint: key, Role: req.Role, CredentialExpiresAt: expires},
	}
	h.devices[deviceCode] = grant
	out := map[string]any{
		"device_code": deviceCode, "approval_id": approvalID, "thumbprint": key,
		"expires_in": int(deviceCodeTTL / time.Second), "expires_at": grant.ExpiresAt.Unix(),
		"credential_expires_at": expires, "interval": devicePollInterval,
	}
	if req.Role == roleEnroll {
		h.userCodes[normalized] = deviceCode
		out["user_code"] = userCode
	} else {
		h.approvals[approvalID] = grant
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func expiredRegistration(expires int64, now time.Time) bool {
	return expires != 0 && expires <= now.Unix()
}

func validRegistrationExpiry(role string, expires int64, now time.Time) bool {
	return !expiredRegistration(expires, now) && (role != roleInference || expires == 0 || expires <= now.Add(maxInferenceLifetime).Unix())
}

func (h *oauthHandler) postEnroll(w http.ResponseWriter, r *http.Request) {
	key, ok := registrationPeer(r, h.now())
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ApprovalID string `json:"approval_id"`
		Thumbprint string `json:"thumbprint"`
		ExpiresAt  *int64 `json:"credential_expires_at"`
	}
	if !readRegistrationJSON(w, r, &req) {
		writeOAuthError(w, 400, "invalid_request", "invalid approval request")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	authority, err := h.backend.registry.active(key, now)
	if err != nil && !errors.Is(err, errRegistrationNotFound) {
		writeOAuthError(w, 500, "server_error", "could not read registrations")
		return
	}
	if err != nil || authority.Role != roleEnroll {
		writeOAuthError(w, 403, "access_denied", "an active enrollment authority is required")
		return
	}
	// Charge unsuccessful matches to the verified authority, not a
	// caller-chosen identifier. Reset the budget without retaining old windows.
	if window := now.Unix() / 60; window != h.enrollmentWindow {
		clear(h.enrollmentMisses)
		h.enrollmentWindow = window
	}
	if h.enrollmentMisses[authority.ID] >= maxEnrollmentMisses {
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, 429, "slow_down", "too many unsuccessful approvals")
		return
	}
	g := h.approvals[req.ApprovalID]
	if req.ExpiresAt == nil || g == nil || g.Approved || !now.Before(g.ExpiresAt) ||
		g.Registration.Thumbprint != req.Thumbprint || g.Registration.CredentialExpiresAt != *req.ExpiresAt ||
		!validRegistrationExpiry(roleInference, *req.ExpiresAt, now) {
		h.enrollmentMisses[authority.ID]++
		writeOAuthError(w, 400, "invalid_grant", "no matching pending inference registration")
		return
	}
	if _, active, err := h.backend.userRoot(authority.User); err != nil || !active {
		writeOAuthError(w, 403, "access_denied", "authority account is unavailable")
		return
	}
	g.Approved = true
	g.User = authority.User
	g.Registration.ApprovedBy = authority.ID
	w.WriteHeader(http.StatusNoContent)
}

func (h *oauthHandler) postComplete(w http.ResponseWriter, r *http.Request) {
	now := h.now()
	key, ok := registrationPeer(r, now)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !readRegistrationJSON(w, r, &req) || req.DeviceCode == "" {
		writeOAuthError(w, 400, "invalid_request", "device_code is required")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now = h.now()
	g := h.devices[req.DeviceCode]
	if g == nil || g.Registration == nil || g.Registration.Thumbprint != key {
		writeOAuthError(w, 400, "invalid_grant", "invalid device registration")
		return
	}
	intent := g.Registration
	if !now.Before(g.ExpiresAt) || expiredRegistration(intent.CredentialExpiresAt, now) {
		h.removeDeviceLocked(g)
		writeOAuthError(w, 400, "expired_token", "registration has expired")
		return
	}
	if !g.Approved {
		if now.Before(intent.NextPoll) {
			intent.NextPoll = now.Add((devicePollInterval + 5) * time.Second)
			writeOAuthError(w, 400, "slow_down", "polling too quickly")
			return
		}
		intent.NextPoll = now.Add(devicePollInterval * time.Second)
		writeOAuthError(w, 400, "authorization_pending", "registration approval is pending")
		return
	}
	if _, active, err := h.backend.userRoot(g.User); err != nil || !active {
		writeOAuthError(w, 400, "invalid_grant", "approved account is unavailable")
		return
	}
	id, err := GenerateToken()
	if err != nil {
		writeOAuthError(w, 500, "server_error", "could not complete registration")
		return
	}
	approvedBy := intent.ApprovedBy
	if intent.Role == roleEnroll {
		approvedBy = "browser"
	}
	record := registration{ID: "reg_" + id, User: g.User, Role: intent.Role, Thumbprint: key, Label: g.Label, ApprovalID: intent.ApprovalID,
		CreatedAt: now.Unix(), CredentialExpiresAt: intent.CredentialExpiresAt, ApprovedBy: approvedBy}
	if err := h.backend.registry.issue(&record, g.ExpiresAt, h.now); err != nil {
		if errors.Is(err, errRegisteredKey) {
			writeOAuthError(w, 400, "invalid_grant", "key has already been registered")
		} else if errors.Is(err, errRegistrationNotFound) {
			h.removeDeviceLocked(g)
			writeOAuthError(w, 400, "invalid_grant", "enrollment authority is no longer active")
		} else if errors.Is(err, errRegistrationExpired) {
			h.removeDeviceLocked(g)
			writeOAuthError(w, 400, "expired_token", "registration has expired or is outside the permitted lifetime")
		} else {
			writeOAuthError(w, 500, "server_error", "could not persist registration")
		}
		return
	}
	h.removeDeviceLocked(g)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(record)
}

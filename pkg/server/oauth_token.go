package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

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
	Scope       string `json:"scope,omitempty"`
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

	ct, plaintext, err := mintToken(entry.UserRoot, entry.ClientID, entry.Label, "", 0)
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
		Scope:       ct.scope(),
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
	if !ok || grant.Registration != nil {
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
	user, userRoot, clientID, label, scope := grant.User, grant.UserRoot, grant.ClientID, grant.Label, grant.Scope
	delete(h.devices, req.DeviceCode)
	delete(h.userCodes, grant.UserCode)
	h.mu.Unlock()

	ct, plaintext, err := mintToken(userRoot, clientID, label, scope, 0)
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
		Scope:       ct.scope(),
	})
}

package server

import (
	"errors"
	"html/template"
	"net/http"
	"time"
)

const connectedRegistrationsPath = DashboardPath + "/connected-apps"

var registrationsPage = template.Must(template.New("registrations").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="color-scheme" content="light dark"><title>Soma — Connected Apps</title>
<style>body{font-family:system-ui,sans-serif;max-width:42rem;margin:3rem auto;padding:0 1rem}li{margin-block:1.5rem}code{overflow-wrap:anywhere}button{padding:.5rem .75rem}</style></head>
<body><nav><a href="/dashboard/settings">Account settings</a></nav><h1>Connected Apps</h1>
<h2>Registered devices</h2><p>Revoking an authority stops new approvals. Revoke existing runtime access separately. Manage ordinary client tokens in Account settings.</p>
{{if .}}<ul>{{range .}}<li>
<strong><bdi>{{or .Label "Unnamed device"}}</bdi></strong> — {{.Role}} · {{.Status}}
<br>Registration: <code>{{.ID}}</code>
{{if eq .Role "inference"}}<br>Enrolled by: <code>{{.ApprovedBy}}</code>{{end}}
<br>Attempt: <code>{{.ApprovalID}}</code>
<br>Key fingerprint: <code>{{.Thumbprint}}</code>
{{if .Expires}}<br>Expires: {{.Expires}}{{end}}
{{if not .RevokedAt}}<form method="POST"><button name="registration_id" value="{{.ID}}">{{if eq .Role "inference"}}Revoke inference access{{else}}Revoke authority{{end}}</button></form>{{end}}
</li>{{end}}</ul>{{else}}<p>No devices registered.</p>{{end}}</body></html>`))

// dashboardRegistrations displays and revokes only the account's own public
// registrations. It does not go through the bearer token API.
func (m *Multi) dashboardRegistrations(w http.ResponseWriter, r *http.Request, viewer string) {
	store := m.oauth.backend.registry
	now := time.Now()
	if r.Method == http.MethodPost {
		if !sameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid revocation request", http.StatusBadRequest)
			return
		}
		switch err := store.revoke(viewer, r.PostForm.Get("registration_id"), now); {
		case errors.Is(err, errRegistrationNotFound):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, "Could not revoke registration", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, connectedRegistrationsPath, http.StatusSeeOther)
		}
		return
	}
	registry, err := store.load()
	if err != nil {
		http.Error(w, "Could not read registrations", http.StatusInternalServerError)
		return
	}
	type row struct {
		registration
		Status  string
		Expires string
	}
	var rows []row
	for _, rec := range registry.Registrations {
		if rec.User != viewer {
			continue
		}
		item := row{registration: rec, Status: "Active"}
		if rec.CredentialExpiresAt != 0 {
			item.Expires = time.Unix(rec.CredentialExpiresAt, 0).UTC().Format(time.RFC3339)
		}
		if rec.RevokedAt != 0 {
			item.Status = "Revoked"
		} else if expiredRegistration(rec.CredentialExpiresAt, now) {
			item.Status = "Expired"
		}
		rows = append(rows, item)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	_ = registrationsPage.Execute(w, rows)
}

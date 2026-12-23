package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// registrations.json contains public metadata only and is never read by
// bearer authentication. Keys are unique instance-wide, including tombstones.
type registration struct {
	ID                  string `json:"registration_id"`
	User                string `json:"user"`
	Role                string `json:"role"`
	Thumbprint          string `json:"thumbprint"`
	Label               string `json:"label"`
	ApprovalID          string `json:"approval_id"`
	CreatedAt           int64  `json:"created_at"`
	CredentialExpiresAt int64  `json:"credential_expires_at"`
	ApprovedBy          string `json:"approved_by"`
	RevokedAt           int64  `json:"revoked_at,omitempty"`
}

type registrationStore struct{ root string }

type registrationRegistry struct {
	Registrations []registration `json:"registrations"`
}

var errRegisteredKey = errors.New("key already registered")

func (s registrationStore) path() string { return filepath.Join(s.root, "registrations.json") }

func (s registrationStore) load() (registrationRegistry, error) {
	var registry registrationRegistry
	data, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return registry, nil
	}
	if err != nil {
		return registry, err
	}
	err = json.Unmarshal(data, &registry)
	return registry, err
}

func (s registrationStore) hasKey(key string) (bool, error) {
	r, err := s.load()
	if err != nil {
		return false, err
	}
	for _, rec := range r.Registrations {
		if rec.Thumbprint == key {
			return true, nil
		}
	}
	return false, nil
}

// active returns the current registration for a key, excluding expired and
// revoked records. The on-disk snapshot is published atomically by update.
func (s registrationStore) active(key string, now time.Time) (registration, error) {
	r, err := s.load()
	if err != nil {
		return registration{}, err
	}
	for _, rec := range r.Registrations {
		if rec.Thumbprint == key && rec.isActive(now) {
			return rec, nil
		}
	}
	return registration{}, errRegistrationNotFound
}

func (rec registration) isActive(now time.Time) bool {
	return rec.RevokedAt == 0 && !expiredRegistration(rec.CredentialExpiresAt, now)
}

var errRegistrationExpired = errors.New("registration expired or outside permitted lifetime")

// issue checks the deadline and authority under the same lock as revoke. Once
// issued, a registration is independent of its approving authority.
func (s registrationStore) issue(rec *registration, grantExpires time.Time, clock func() time.Time) error {
	return s.update(func(r *registrationRegistry) error {
		now := clock()
		if !now.Before(grantExpires) || !validRegistrationExpiry(rec.Role, rec.CredentialExpiresAt, now) {
			return errRegistrationExpired
		}
		authorized := rec.Role == roleEnroll && rec.ApprovedBy == "browser"
		for _, old := range r.Registrations {
			if old.Thumbprint == rec.Thumbprint {
				return errRegisteredKey
			}
			if rec.Role == roleInference && old.ID == rec.ApprovedBy && old.Role == roleEnroll && old.User == rec.User && old.isActive(now) {
				authorized = true
			}
		}
		if !authorized {
			return errRegistrationNotFound
		}
		rec.CreatedAt = now.Unix()
		r.Registrations = append(r.Registrations, *rec)
		return nil
	})
}

func (s registrationStore) update(fn func(*registrationRegistry) error) error {
	unlock, err := lockStore(s.root, "registrations.lock")
	if err != nil {
		return err
	}
	defer unlock()
	r, err := s.load()
	if err != nil {
		return err
	}
	if err := fn(&r); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return replaceStore(s.path(), data)
}

var errRegistrationNotFound = errors.New("registration not found")

func (s registrationStore) revoke(user, id string, now time.Time) error {
	return s.update(func(r *registrationRegistry) error {
		for i := range r.Registrations {
			rec := &r.Registrations[i]
			if rec.User == user && rec.ID == id {
				if rec.RevokedAt == 0 {
					rec.RevokedAt = now.Unix()
				}
				return nil
			}
		}
		return errRegistrationNotFound
	})
}

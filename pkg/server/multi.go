package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cheetahbyte/soma/internal/trace"
	"github.com/cheetahbyte/soma/pkg/wire"
)

// MultiOptions configures a multi-user soma server rooted at Root.
type MultiOptions struct {
	Root               string
	KeepAlive          time.Duration
	Grace              time.Duration
	BlobCacheBytes     int64
	ArtifactCacheBytes int64
	UsageLogBytes      int64
	Exporter           trace.Exporter // nil falls back to trace.DefaultExporter()
	// BrowserUser is the trusted SSO session lookup; an empty user means no
	// session. Without it, nobody can approve clients or open the dashboard.
	BrowserUser     func(*http.Request) (string, error)
	BrowserLoginURL string
	PublicTopModels bool // Publish the instance-wide model ranking without authentication.
	// PublicOrigin is the trusted https origin clients sign request proofs
	// for (SOMA_PUBLIC_ORIGIN). Empty disables request proof.
	PublicOrigin string
}

// Multi routes authenticated HTTP requests to per-user *Server instances.
type Multi struct {
	o         MultiOptions
	tokens    *tokenCache
	oauth     *oauthHandler
	proof     *proofVerifier
	topModels topModelsCache

	loadMu sync.Mutex
	stamp  fileStamp
	users  map[string]UserRecord

	mu       sync.Mutex
	closed   bool
	draining chan struct{}
	idle     chan struct{} // non-nil once draining begins
	servers  map[string]*Server
	wg       sync.WaitGroup
	done     chan struct{}
}

// NewMulti creates the router backed by <o.Root>/users.json. Requests
// authenticate with client tokens; accounts are created by OIDCUser.
func NewMulti(o MultiOptions) (*Multi, error) {
	if o.Root == "" {
		return nil, errors.New("soma: root is not set")
	}
	if o.PublicOrigin != "" {
		origin, err := ParsePublicOrigin(o.PublicOrigin)
		if err != nil {
			return nil, err
		}
		o.PublicOrigin = origin
	}
	st := statFile(UsersPath(o.Root))
	store, err := LoadUsers(o.Root)
	if err != nil {
		return nil, err
	}
	m := &Multi{
		o:        o,
		tokens:   newTokenCache(),
		draining: make(chan struct{}),
		stamp:    st,
		users:    store.Users,
		servers:  map[string]*Server{},
		done:     make(chan struct{}),
		proof:    newProofVerifier(o.PublicOrigin, time.Now),
	}
	m.oauth = newOAuthHandler(oauthBackend{
		registry:         registrationStore{root: o.Root},
		browserUser:      o.BrowserUser,
		browserLoginURL:  o.BrowserLoginURL,
		usageRedirectURL: os.Getenv("SOMA_USAGE_REDIRECT_URL"),
		userRoot: func(user string) (string, bool, error) {
			users, err := m.loadUsers()
			if err != nil {
				return "", false, err
			}
			if _, ok := users[user]; !ok {
				return "", false, nil
			}
			return UserDir(m.o.Root, user), true, nil
		},
	})
	return m, nil
}

func (m *Multi) Handler() http.Handler { return http.HandlerFunc(m.handle) }

func (m *Multi) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	w.Header().Set("Cache-Control", "no-store")

	m.mu.Lock()
	if m.closed || m.idle != nil {
		m.mu.Unlock()
		writeDraining(w)
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	// Deployment probes need no credentials and share the drain gate above.
	if r.URL.Path == "/readyz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Request proof selects its own authentication exclusively; an invalid
	// proof never falls back to a certificate or bearer token.
	if hasProofHeaders(r) {
		m.handleProof(w, r)
		return
	}

	// Registration OAuth endpoints validate the TLS peer themselves.
	if isRegistrationOAuthPath(r.URL.Path) {
		m.oauth.ServeHTTP(w, r)
		return
	}

	// A presented certificate selects registration authentication exclusively,
	// even when the certificate is invalid or a legacy credential is supplied.
	if r.TLS != nil && len(r.TLS.PeerCertificates) != 0 {
		m.handleRegistration(w, r)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/oauth/") {
		m.oauth.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == DashboardPath || strings.HasPrefix(r.URL.Path, DashboardPath+"/") {
		m.dashboard(w, r)
		return
	}

	users, err := m.loadUsers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, fmt.Errorf("soma: reading users.json: %w", err))
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		writeError(w, http.StatusUnauthorized, false, errors.New("soma: invalid server token"))
		return
	}
	want := []byte(HashToken(tok))
	now := time.Now()
	matched, stale := "", false
	var identity authIdentity
	for name := range users {
		toks, err := m.tokens.load(UserDir(m.o.Root, name))
		if err != nil {
			continue
		}
		for _, ct := range toks {
			if !ct.Active(now) || ct.TokenHash == "" {
				continue
			}
			if subtle.ConstantTimeCompare([]byte(ct.TokenHash), want) == 1 {
				matched = name
				stale = ct.useIsStale(now)
				identity = authIdentity{User: name, Client: ct.Client, TokenID: ct.ID, Scope: ct.scope()}
			}
		}
	}
	if matched == "" {
		writeError(w, http.StatusUnauthorized, false, errors.New("soma: invalid server token"))
		return
	}

	if err := identity.checkScope(r); err != nil {
		writeError(w, http.StatusForbidden, false, err)
		return
	}
	if stale {
		// Only the connected-applications view reads it; never fail a request for it.
		_ = touchToken(UserDir(m.o.Root, matched), identity.TokenID, now)
	}

	m.serveIdentity(w, r, identity)
}

func (m *Multi) handleProof(w http.ResponseWriter, r *http.Request) {
	switch {
	case isRegistrationOAuthPath(r.URL.Path):
		r, cleanup, err := m.proof.authenticate(r, 1<<16, "", false, nil)
		defer cleanup()
		if err != nil {
			writeProofError(w, err)
			return
		}
		m.oauth.ServeHTTP(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/"):
		r, cleanup, err := m.proof.authenticate(r, m.proofBodyLimit(r), m.o.Root, true, func(key string) error {
			_, err := m.inferenceRegistration(key, time.Now())
			return err
		})
		defer cleanup()
		if err != nil {
			writeProofError(w, err)
			return
		}
		m.handleRegistration(w, r)
	default:
		writeError(w, http.StatusForbidden, false, errors.New("soma: registration identity not authorized for this route"))
	}
}

func isRegistrationOAuthPath(p string) bool {
	return p == "/oauth/device/register" || p == "/oauth/device/complete" || p == "/oauth/enroll"
}

// proofBodyLimit keeps the existing upload limits; other routes verify their
// body in memory.
func (m *Multi) proofBodyLimit(r *http.Request) int64 {
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/blobs/") {
		if m.o.BlobCacheBytes > 0 {
			return m.o.BlobCacheBytes
		}
		return defaultBlobCacheBytes
	}
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/artifacts/") {
		return maxArtifactFileBytes
	}
	return proofMemoryBytes
}

// inferenceRegistration returns the active inference registration of an
// existing user for a verified key.
func (m *Multi) inferenceRegistration(key string, now time.Time) (registration, error) {
	denied := &proofError{http.StatusForbidden, "soma: registration identity not authorized for this route"}
	rec, err := registrationStore{root: m.o.Root}.active(key, now)
	if err != nil && !errors.Is(err, errRegistrationNotFound) {
		return rec, &proofError{http.StatusInternalServerError, "soma: could not read registrations"}
	}
	if err != nil || rec.Role != roleInference {
		return rec, denied
	}
	users, err := m.loadUsers()
	if err != nil {
		return rec, &proofError{http.StatusInternalServerError, "soma: could not read users"}
	}
	if _, ok := users[rec.User]; !ok {
		return rec, denied
	}
	return rec, nil
}

func (m *Multi) handleRegistration(w http.ResponseWriter, r *http.Request) {
	denied := errors.New("soma: registration identity not authorized for this route")
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		writeError(w, http.StatusForbidden, false, denied)
		return
	}
	now := time.Now()
	key, ok := registrationPeer(r, now)
	if !ok {
		writeError(w, http.StatusForbidden, false, denied)
		return
	}
	store := registrationStore{root: m.o.Root}
	rec, err := store.active(key, now)
	if err != nil && !errors.Is(err, errRegistrationNotFound) {
		writeError(w, http.StatusInternalServerError, false, errors.New("soma: could not read registrations"))
		return
	}
	if err != nil || rec.Role != roleInference {
		writeError(w, http.StatusForbidden, false, denied)
		return
	}
	users, err := m.loadUsers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, fmt.Errorf("soma: reading users.json: %w", err))
		return
	}
	if _, ok := users[rec.User]; !ok {
		writeError(w, http.StatusForbidden, false, denied)
		return
	}
	identity := authIdentity{User: rec.User, Client: "callosum", RegistrationID: rec.ID, Scope: scopeInference}
	if err := identity.checkScope(r); err != nil {
		writeError(w, http.StatusForbidden, false, err)
		return
	}
	if isSelfRevocation(r, identity.RegistrationID) {
		if err := store.revoke(identity.User, identity.RegistrationID, time.Now()); err != nil {
			if errors.Is(err, errRegistrationNotFound) {
				writeError(w, http.StatusNotFound, false, err)
			} else {
				writeError(w, http.StatusInternalServerError, false, errors.New("soma: could not revoke registration"))
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	m.serveIdentity(w, r, identity)
}

func (m *Multi) serveIdentity(w http.ResponseWriter, r *http.Request, identity authIdentity) {
	srv, err := m.userServer(identity.User)
	if errors.Is(err, errMultiClosed) {
		writeDraining(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, err)
		return
	}
	srv.handle(w, r.WithContext(withAuthIdentity(r.Context(), identity)))
}

func (m *Multi) loadUsers() (map[string]UserRecord, error) {
	m.loadMu.Lock()
	defer m.loadMu.Unlock()
	st := statFile(UsersPath(m.o.Root))
	if st != m.stamp {
		store, err := LoadUsers(m.o.Root)
		if err != nil {
			return nil, err
		}
		m.users, m.stamp = store.Users, st
		m.evictRemoved(store.Users)
	}
	return m.users, nil
}

func (m *Multi) evictRemoved(current map[string]UserRecord) {
	var removed []*Server
	m.mu.Lock()
	for name, srv := range m.servers {
		if _, ok := current[name]; !ok {
			delete(m.servers, name)
			m.tokens.evict(UserDir(m.o.Root, name))
			removed = append(removed, srv)
		}
	}
	m.mu.Unlock()
	for _, srv := range removed {
		m.wg.Go(func() { _ = srv.Shutdown(context.Background()) })
	}
}

var errMultiClosed = errors.New("soma: server is shut down")

func (m *Multi) userServer(name string) (*Server, error) {
	m.mu.Lock()
	if srv := m.servers[name]; srv != nil {
		m.mu.Unlock()
		return srv, nil
	}
	m.mu.Unlock()

	userRoot := UserDir(m.o.Root, name)
	if err := os.MkdirAll(userRoot, 0o700); err != nil {
		return nil, err
	}
	srv, err := New(Options{
		Root:                userRoot,
		BaseModelsRoot:      m.o.Root,
		ModelsDevRoot:       m.o.Root,
		ClaudeConfigDir:     filepath.Join(userRoot, "claude-config"),
		DisallowUserEnvKeys: true,
		User:                name,
		KeepAlive:           m.o.KeepAlive,
		Grace:               m.o.Grace,
		BlobCacheBytes:      m.o.BlobCacheBytes,
		ArtifactCacheBytes:  m.o.ArtifactCacheBytes,
		UsageLogBytes:       m.o.UsageLogBytes,
		Exporter:            m.o.Exporter,
	})
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = srv.Shutdown(context.Background())
		return nil, errMultiClosed
	}
	if existing := m.servers[name]; existing != nil {
		m.mu.Unlock()
		_ = srv.Shutdown(context.Background())
		return existing, nil
	}
	srv.usage.draining = m.draining
	m.servers[name] = srv
	m.mu.Unlock()
	return srv, nil
}

// BeginDrain rejects new requests and returns a channel closed when all
// admitted requests finish. They may still create per-user servers until
// Shutdown, which the caller must invoke even if it stops waiting early.
func (m *Multi) BeginDrain() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idle == nil {
		close(m.draining)
		m.idle = make(chan struct{})
		go func() {
			m.wg.Wait()
			close(m.idle)
		}()
	}
	return m.idle
}

// Shutdown stops accepting requests and shuts down all active per-user servers.
func (m *Multi) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		servers := make([]*Server, 0, len(m.servers))
		for _, srv := range m.servers {
			servers = append(servers, srv)
		}
		go func() {
			var swg sync.WaitGroup
			for _, srv := range servers {
				swg.Add(1)
				go func(s *Server) {
					defer swg.Done()
					_ = s.Shutdown(context.Background())
				}(srv)
			}
			swg.Wait()
			m.wg.Wait()
			close(m.done)
		}()
	}
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

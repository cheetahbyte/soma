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

	"github.com/cheetahbyte/soma/trace"
	"github.com/cheetahbyte/soma/wire"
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
}

// Multi routes authenticated HTTP requests to per-user *Server instances.
type Multi struct {
	o      MultiOptions
	tokens *tokenCache
	oauth  *oauthHandler

	loadMu sync.Mutex
	stamp  fileStamp
	users  map[string]UserRecord

	mu      sync.Mutex
	closed  bool
	servers map[string]*Server
	wg      sync.WaitGroup
	done    chan struct{}
}

// NewMulti creates the router backed by <o.Root>/users.json. Requests
// authenticate with client tokens; accounts are created by OIDCUser.
func NewMulti(o MultiOptions) (*Multi, error) {
	if o.Root == "" {
		return nil, errors.New("soma: root is not set")
	}
	st := statFile(UsersPath(o.Root))
	store, err := LoadUsers(o.Root)
	if err != nil {
		return nil, err
	}
	m := &Multi{
		o:       o,
		tokens:  newTokenCache(),
		stamp:   st,
		users:   store.Users,
		servers: map[string]*Server{},
		done:    make(chan struct{}),
	}
	m.oauth = newOAuthHandler(oauthBackend{
		browserUser:     o.BrowserUser,
		browserLoginURL: o.BrowserLoginURL,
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
	if m.closed {
		m.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, false, errors.New("soma: server is shutting down"))
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	if strings.HasPrefix(r.URL.Path, "/oauth/") {
		m.oauth.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == DashboardPath {
		m.dashboard(w, r)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && serveDashboardScript(w, r) {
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
	matched := ""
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
				identity = authIdentity{User: name, Client: ct.Client, TokenID: ct.ID}
			}
		}
	}
	if matched == "" {
		writeError(w, http.StatusUnauthorized, false, errors.New("soma: invalid server token"))
		return
	}

	srv, err := m.userServer(matched)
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
		go srv.Shutdown(context.Background())
	}
}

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
		return nil, errors.New("soma: server is shutting down")
	}
	if existing := m.servers[name]; existing != nil {
		m.mu.Unlock()
		_ = srv.Shutdown(context.Background())
		return existing, nil
	}
	m.servers[name] = srv
	m.mu.Unlock()
	return srv, nil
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

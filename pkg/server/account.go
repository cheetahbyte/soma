package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/wire"
)

// accountAPIPath prefixes what a signed-in browser can do with its own
// account. Bearer tokens don't work here, nor browser sessions under /v1/.
const accountAPIPath = DashboardPath + "/api/"

func (s *Server) browserRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+accountAPIPath+"upstreams", s.upstreams)
	mux.HandleFunc("GET "+accountAPIPath+"info", s.info)
	mux.HandleFunc("GET "+accountAPIPath+"preferences", s.getPreferences)
	mux.HandleFunc("PUT "+accountAPIPath+"preferences", s.putPreferences)
	mux.HandleFunc("GET "+accountAPIPath+"tokens", s.getTokens)
	mux.HandleFunc("DELETE "+accountAPIPath+"tokens/{id}", s.deleteToken)
	return mux
}

// accountAPI routes a request to the server of the session's own account.
func (m *Multi) accountAPI(w http.ResponseWriter, r *http.Request) {
	if m.o.BrowserUser == nil {
		http.NotFound(w, r)
		return
	}
	viewer, err := m.o.BrowserUser(r)
	if err != nil {
		http.Error(w, "Could not read the session", http.StatusInternalServerError)
		return
	}
	users, err := m.loadUsers()
	if err != nil {
		http.Error(w, "Could not read users.json", http.StatusInternalServerError)
		return
	}
	if _, ok := users[viewer]; !ok {
		http.Error(w, "Not signed in", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return
	}
	srv, err := m.userServer(viewer)
	if errors.Is(err, errMultiClosed) {
		writeDraining(w)
		return
	}
	if err != nil {
		http.Error(w, "Could not open your account", http.StatusInternalServerError)
		return
	}
	srv.serve(srv.browser, w, r)
}

func (s *Server) preferencesPath() string { return filepath.Join(s.o.Root, "preferences.json") }

func (s *Server) getPreferences(w http.ResponseWriter, r *http.Request) {
	var p wire.Preferences
	data, err := os.ReadFile(s.preferencesPath())
	if err == nil {
		err = json.Unmarshal(data, &p)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, false, fmt.Errorf("soma: reading the preferences: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(p); err != nil {
		panic(http.ErrAbortHandler) // Do not complete a partial JSON response.
	}
}

// putPreferences replaces the preferences. It doesn't check that the model is
// in the upstream's live catalog, which can be unavailable.
func (s *Server) putPreferences(w http.ResponseWriter, r *http.Request) {
	var p wire.Preferences
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, false, fmt.Errorf("soma: invalid preferences: %w", err))
		return
	}
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: expected one JSON object"))
		return
	}
	if (p.Upstream == "") != (p.Model == "") || len(p.Model) > 256 {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: upstream and model must be set together"))
		return
	}
	if p.ReasoningEffort != "" && !slices.Contains(config.ThinkingLevels, p.ReasoningEffort) {
		writeError(w, http.StatusBadRequest, false, fmt.Errorf("soma: reasoningEffort must be empty or one of %v", config.ThinkingLevels))
		return
	}
	if p.Upstream != "" {
		cfg, err := s.config()
		if err != nil {
			writeError(w, http.StatusInternalServerError, false, fmt.Errorf("soma: reading the configuration: %w", err))
			return
		}
		if pc, ok := cfg.Providers[p.Upstream]; !ok || pc.API == "soma" {
			writeError(w, http.StatusBadRequest, false, fmt.Errorf("soma: upstream %q is not defined", p.Upstream))
			return
		}
	}
	if err := s.savePreferences(p); err != nil {
		writeError(w, http.StatusInternalServerError, false, fmt.Errorf("soma: saving the preferences: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(p); err != nil {
		panic(http.ErrAbortHandler) // Do not complete a partial JSON response.
	}
}

func (s *Server) savePreferences(p wire.Preferences) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.o.Root, ".preferences-*.json") // created with mode 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // Already moved on success.
	_, err = tmp.Write(append(data, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.preferencesPath())
}

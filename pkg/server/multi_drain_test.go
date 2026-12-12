package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/soma"
	testmodel "github.com/cheetahbyte/soma/pkg/somatest/model"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func TestReadinessEndsAtDrain(t *testing.T) {
	m, err := server.NewMulti(server.MultiOptions{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	probe := func() int {
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return w.Code
	}
	if got := probe(); got != http.StatusOK {
		t.Fatalf("before drain: HTTP %d", got)
	}
	m.BeginDrain()
	if got := probe(); got != http.StatusServiceUnavailable {
		t.Fatalf("during drain: HTTP %d", got)
	}
}

func TestDrainLetsAcceptedStreamFinishWhileRefusingAnotherUser(t *testing.T) {
	model := testmodel.Start([]testmodel.Step{{Text: "finished"}})
	defer model.Close()
	target, err := url.Parse(model.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	gate, release := context.WithCancel(t.Context())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-gate.Done():
			proxy.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	root := t.TempDir()
	data, err := json.Marshal(map[string]any{"providers": map[string]config.ProviderConfig{"test": modelConfig(upstream.URL)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "models.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	alice, err := server.AddTestUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := server.AddTestUser(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	m, err := server.NewMulti(server.MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(m.Handler())
	defer ts.Close()
	defer m.Shutdown(context.Background())
	defer release()
	g := &gateway{srv: ts}
	version := strconv.Itoa(wire.Version)
	stream := rawRequest(t, g, http.MethodPost, "/v1/stream", string(streamBody(t, request(), false)), version, alice)
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("stream returned %s", stream.Status)
	}
	idle := m.BeginDrain()
	res := rawRequest(t, g, http.MethodGet, "/v1/whoami", "", version, bob)
	var refusal wire.Error
	if err := json.NewDecoder(res.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusServiceUnavailable || refusal.Kind != string(soma.ErrDraining) {
		t.Fatalf("second user got %s, %+v", res.Status, refusal)
	}
	select {
	case <-idle:
		t.Fatal("reported idle before the upstream replied")
	default:
	}
	release()
	dec := json.NewDecoder(stream.Body)
	for {
		var line wire.Line
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		if line.Done {
			if line.Error != nil || line.Message == nil || line.Message.Text() != "finished" {
				t.Fatalf("final line: %+v", line)
			}
			break
		}
	}
	select {
	case <-idle:
	case <-time.After(3 * time.Second):
		t.Fatal("drain did not complete")
	}
}

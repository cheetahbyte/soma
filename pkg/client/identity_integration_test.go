package client_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/client"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/provider"
	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/soma"
)

const localIdentityAPI = "local-identity-test"

type localIdentityProvider struct{ root string }

func init() {
	provider.Register(localIdentityAPI, func(cfg *config.Config, _ config.ProviderConfig) (soma.Provider, error) {
		return localIdentityProvider{root: cfg.Root}, nil
	})
}

func (p localIdentityProvider) HoldsConversation() bool { return true }
func (p localIdentityProvider) EndRun(session string) {
	_ = os.WriteFile(filepath.Join(p.root, "ended"), []byte(session), 0600)
}
func (p localIdentityProvider) Stream(ctx context.Context, req soma.Request, delta func(soma.Delta)) (soma.Message, error) {
	data, err := req.LoadBlob("image")
	if err != nil {
		return soma.Message{}, err
	}
	text := string(data)
	delta(soma.Delta{Kind: soma.DeltaText, Text: text})
	msg := soma.Message{Role: soma.RoleAssistant, Model: req.Model, Blocks: []soma.Block{{Type: soma.BlockText, Text: text}}, StopReason: soma.StopEnd}
	if req.System == "wait for abort" {
		<-ctx.Done()
		msg.StopReason = soma.StopAborted
		return msg, ctx.Err()
	}
	return msg, nil
}

func writeIdentityFixture(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTLSIdentityLocalProviderLifecycle(t *testing.T) {
	root := t.TempDir()
	user, err := server.OIDCUser(root, "https://idp.test", "subject", "alice")
	if err != nil {
		t.Fatal(err)
	}
	userRoot := server.UserDir(root, user)
	if err := os.MkdirAll(userRoot, 0700); err != nil {
		t.Fatal(err)
	}
	writeIdentityFixture(t, filepath.Join(userRoot, "models.json"), map[string]any{"providers": map[string]config.ProviderConfig{
		"local": {API: localIdentityAPI, Models: []config.ModelInfo{{ID: "local-model"}}},
	}})
	identity := testIdentity(t)
	leaf, err := x509.ParseCertificate(identity.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	// Start with an already-issued grant; approval is not a provider operation.
	writeIdentityFixture(t, filepath.Join(root, "registrations.json"), map[string]any{"registrations": []map[string]string{{
		"registration_id": "reg_alice", "user": user, "role": "inference", "thumbprint": server.HashToken(string(leaf.RawSubjectPublicKeyInfo)),
	}}})
	gateway, err := server.NewMulti(server.MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := gateway.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	srv, roots := identityServer(t, identity, gateway.Handler().ServeHTTP)
	cfg, p := tlsEntry(t, srv.URL)
	c, err := client.NewTLS(cfg, p, identity, roots)
	if err != nil {
		t.Fatal(err)
	}
	exerciseLocalLifecycle(t, c, userRoot)
}

type lifecycleClient interface {
	soma.Provider
	FetchModels(context.Context) ([]config.ModelInfo, error)
	HoldsConversation() bool
	EndRun(string)
}

// exerciseLocalLifecycle lists models, streams with a blob upload, aborts a
// streaming run and ends the session through a remote Soma provider.
func exerciseLocalLifecycle(t *testing.T, c lifecycleClient, userRoot string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	models, err := c.FetchModels(ctx)
	if err != nil || len(models) != 1 || models[0].ID != "local-model" || !c.HoldsConversation() {
		t.Fatalf("models = %v, %v; conversation holder = %v", models, err, c.HoldsConversation())
	}
	req := soma.Request{Model: "local-model", SessionID: "session", Tools: []soma.ToolSpec{{Name: "test"}}, Messages: []soma.Message{{Role: soma.RoleUser, Blocks: []soma.Block{{Type: soma.BlockImage, Blob: "image"}}}}, LoadBlob: func(name string) ([]byte, error) {
		if name != "image" {
			return nil, fmt.Errorf("unexpected blob %q", name)
		}
		return []byte("uploaded blob"), nil
	}}
	var text string
	msg, err := c.Stream(ctx, req, func(d soma.Delta) { text += d.Text })
	if err != nil || text != "uploaded blob" || msg.Text() != text || msg.StopReason != soma.StopEnd {
		t.Fatalf("stream = %+v, %v; deltas %q", msg, err, text)
	}
	req.System = "wait for abort"
	abortCtx, abort := context.WithCancel(ctx)
	defer abort()
	msg, err = c.Stream(abortCtx, req, func(d soma.Delta) {
		if d.Kind == soma.DeltaText {
			abort()
		}
	})
	if !errors.Is(err, context.Canceled) || msg.Text() != "uploaded blob" || msg.StopReason != soma.StopAborted {
		t.Fatalf("abort = %+v, %v", msg, err)
	}
	c.EndRun(req.SessionID)
	got, err := os.ReadFile(filepath.Join(userRoot, "ended"))
	if err != nil || string(got) != req.SessionID {
		t.Fatalf("ended session = %q, %v; want %q", got, err, req.SessionID)
	}
}

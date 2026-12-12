package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
)

func TestLoadWithOptionsBaseAndUserMerge(t *testing.T) {
	baseRoot := t.TempDir()
	userRoot := t.TempDir()

	baseJSON := `{
  "providers": {
    "shared": {
      "api": "openai-responses",
      "baseUrl": "http://base.example/v1",
      "apiKey": "$TEST_SOMA_BASE_KEY"
    },
    "overridden": {
      "api": "openai-responses",
      "baseUrl": "http://base-old.example/v1",
      "apiKey": "base-key"
    }
  }
}`
	userJSON := `{
  "providers": {
    "overridden": {
      "api": "openai-responses",
      "baseUrl": "http://user-new.example/v1",
      "apiKey": "user-key"
    },
    "userenv": {
      "api": "openai-responses",
      "baseUrl": "http://user-env.example/v1",
      "apiKey": "$TEST_SOMA_USER_KEY"
    }
  }
}`
	if err := os.WriteFile(filepath.Join(baseRoot, "models.json"), []byte(baseJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userRoot, "models.json"), []byte(userJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEST_SOMA_BASE_KEY", "secret-base")
	t.Setenv("TEST_SOMA_USER_KEY", "secret-user")

	cfg, err := config.LoadWithOptions(config.LoadOptions{
		Root:                userRoot,
		BaseModelsRoot:      baseRoot,
		ModelsDevRoot:       baseRoot,
		DisallowUserEnvKeys: true,
	})
	if err != nil {
		t.Fatalf("LoadWithOptions: %v", err)
	}

	// Base provider is inherited and allowed to expand $ENV_NAME.
	shared, ok := cfg.Providers["shared"]
	if !ok || shared.BaseURL != "http://base.example/v1" {
		t.Fatalf("shared provider = %+v, ok=%v", shared, ok)
	}
	gotKey, err := cfg.Key(shared)
	if err != nil || gotKey != "secret-base" {
		t.Fatalf("Key(shared) = %q, %v; want secret-base", gotKey, err)
	}

	// Overridden provider uses user's definition.
	overridden, ok := cfg.Providers["overridden"]
	if !ok || overridden.BaseURL != "http://user-new.example/v1" {
		t.Fatalf("overridden provider = %+v, ok=%v", overridden, ok)
	}
	gotKey, err = cfg.Key(overridden)
	if err != nil || gotKey != "user-key" {
		t.Fatalf("Key(overridden) = %q, %v; want user-key", gotKey, err)
	}

	// User provider with $ENV_NAME is rejected when DisallowUserEnvKeys is true.
	userEnv, ok := cfg.Providers["userenv"]
	if !ok {
		t.Fatal("userenv provider missing")
	}
	if _, err := cfg.Key(userEnv); err == nil {
		t.Fatal("expected error for $ENV_NAME in user models.json, got nil")
	}
}

func TestModelsDevSharedRoot(t *testing.T) {
	baseRoot := t.TempDir()
	userRoot := t.TempDir()

	cache := config.ModelsDevCache{
		Fetched:   time.Now().UTC(),
		Attempted: time.Now().UTC(),
		Models: map[string]config.ModelsDevModel{
			"m1": {ContextWindow: 200000, InputPrice: 3.0},
		},
	}
	if err := config.SaveModelsDev(baseRoot, "openai", cache); err != nil {
		t.Fatalf("SaveModelsDev: %v", err)
	}

	cfg, err := config.LoadWithOptions(config.LoadOptions{
		Root:          userRoot,
		ModelsDevRoot: baseRoot,
	})
	if err != nil {
		t.Fatalf("LoadWithOptions: %v", err)
	}
	md := cfg.ModelsDev("openai")
	if md == nil || md.Models["m1"].ContextWindow != 200000 {
		t.Fatalf("ModelsDev(openai) = %+v, want cached m1 with 200000 context window", md)
	}
}

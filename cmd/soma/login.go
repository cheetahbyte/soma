package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cheetahbyte/soma/pkg/auth"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/provider"
	"github.com/cheetahbyte/soma/pkg/provider/chat"
	"github.com/cheetahbyte/soma/pkg/provider/claudecode"
	"github.com/cheetahbyte/soma/pkg/server"
)

const (
	loginUsage   = "usage: soma login --user <name> codex | melious --stdin | claude [--account <label>]"
	meliousCheck = 20 * time.Second
	codexList    = 20 * time.Second
	maxKeyBytes  = 4096
)

func loginCommand(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	user := fs.String("user", "", "account to store the credentials for")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	baseDir, dir, code := loginDirs(*user)
	if code != 0 {
		return code
	}
	switch {
	case len(rest) == 1 && rest[0] == "codex":
		return codexLogin(baseDir, dir)
	case len(rest) == 2 && rest[0] == config.MeliousProvider && rest[1] == "--stdin":
		return meliousLogin(dir)
	case len(rest) == 1 && rest[0] == "claude":
		return claudeLogin(filepath.Join(dir, "claude-config"))
	case len(rest) == 3 && rest[0] == "claude" && rest[1] == "--account":
		if !claudecode.ValidAccountName(rest[2]) {
			fmt.Fprintf(os.Stderr, "soma: invalid Claude account label %q: use up to 32 lowercase letters, digits, - or _, and not \"default\"\n", rest[2])
			return 2
		}
		code := claudeLogin(claudecode.AccountDir(dir, rest[2]))
		if code == 0 {
			fmt.Printf("Soma uses this login only when \"accounts\" of the claude provider in models.json lists %q.\n", rest[2])
		}
		return code
	}
	fmt.Fprintln(os.Stderr, loginUsage)
	return 2
}

func loginDirs(user string) (baseDir, targetDir string, code int) {
	baseDir, err := root()
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return "", "", 1
	}
	if user == "" {
		fmt.Fprintln(os.Stderr, loginUsage)
		return "", "", 2
	}
	if !server.ValidUsername(user) {
		fmt.Fprintf(os.Stderr, "soma: invalid username %q\n", user)
		return "", "", 2
	}
	store, err := server.LoadUsers(baseDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return "", "", 1
	}
	if _, ok := store.Users[user]; !ok {
		fmt.Fprintf(os.Stderr, "soma: user %q does not exist (it is created at its owner's first SSO sign-in, or as \"owner\" in single-user mode)\n", user)
		return "", "", 1
	}
	return baseDir, server.UserDir(baseDir, user), 0
}

func codexLogin(baseDir, dir string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	creds, err := auth.LoginCodexPaste(ctx, auth.LoginOptions{
		Issuer: auth.Issuer,
		Ports:  auth.LoginPorts,
		Out:    os.Stderr,
	}, os.Stdin, os.Stderr)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "soma: login cancelled")
			return 130
		}
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	if err := auth.SaveCodex(dir, creds); err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	cacheCodexModels(ctx, baseDir, dir)
	fmt.Println("Logged in to ChatGPT.")
	return 0
}

// cacheCodexModels caches the model list of each ChatGPT provider that takes
// it from ChatGPT. A failure is only reported: the login stands.
func cacheCodexModels(ctx context.Context, baseDir, dir string) {
	cfg, err := config.LoadWithOptions(config.LoadOptions{
		Root:           dir,
		BaseModelsRoot: baseDir,
		ModelsDevRoot:  baseDir,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma: warning: could not read the ChatGPT model list:", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, codexList)
	defer cancel()
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		p := cfg.Providers[name]
		if p.API != "codex" || !p.NeedsCatalog() {
			continue
		}
		models, err := provider.FetchModels(ctx, cfg, p)
		if err == nil {
			err = config.SaveCatalog(dir, name, config.Catalog{Fetched: time.Now(), Models: models})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "soma: warning: could not cache the model list of provider %q: %v\n", name, err)
		}
	}
}

func meliousLogin(dir string) int {
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, maxKeyBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	key := strings.TrimSpace(line)
	if key == "" {
		fmt.Fprintln(os.Stderr, "soma: no API key given")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), meliousCheck)
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	models, err := chat.FetchModels(ctx, config.MeliousConfig(), key)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma: Melious did not accept the key:", err)
		return 1
	}
	if err := auth.SaveAPIKey(dir, config.MeliousProvider, key); err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	if err := config.SaveCatalog(dir, config.MeliousProvider, config.Catalog{Fetched: time.Now(), Models: models}); err != nil {
		fmt.Fprintln(os.Stderr, "soma: could not cache the model list:", err)
	}
	fmt.Printf("Logged in to Melious. %d chat models are available as melious/<model>.\n", len(models))
	return 0
}

func claudeLogin(cfgDir string) int {
	if _, err := exec.LookPath("claude"); err != nil {
		fmt.Fprintln(os.Stderr, "soma: claude is not on PATH; install Claude Code first")
		return 1
	}
	cmd := exec.Command("claude", "auth", "login")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); k != "CLAUDE_CONFIG_DIR" {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "CLAUDE_CONFIG_DIR="+cfgDir)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	return 0
}

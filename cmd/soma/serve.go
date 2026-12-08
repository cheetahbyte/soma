package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cheetahbyte/soma"
	"github.com/cheetahbyte/soma/server"
	"github.com/cheetahbyte/soma/trace"
)

const httpShutdownLimit = 10 * time.Second

func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func serveCommand(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:7662", "address to serve on")
	hostname := fs.String("hostname", "soma", "host name on the tailnet")
	multiFlag := fs.Bool("multi-user", envBool("SOMA_MULTI_USER"), "run in multi-user mode even before users.json exists")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: soma serve [--listen <addr>] [--hostname <name>] [--multi-user]")
		return 2
	}
	dir, err := root()
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	token := os.Getenv("SOMA_TOKEN")
	multi := *multiFlag || server.HasUsersFile(dir)
	if multi && token != "" {
		fmt.Fprintln(os.Stderr, "soma: multi-user mode and SOMA_TOKEN are both active; unset SOMA_TOKEN for multi-user mode or disable multi-user mode for single-user")
		return 2
	}
	if !multi && token == "" {
		fmt.Fprintln(os.Stderr, "soma: SOMA_TOKEN is not set (or set SOMA_MULTI_USER=1 / add users with \"soma user add <name>\")")
		return 2
	}
	login, err := oidcFromEnv(context.Background(), dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	if login != nil && !multi {
		fmt.Fprintln(os.Stderr, "soma: OIDC requires multi-user mode")
		return 2
	}
	trace.InitFromEnv(soma.Version)
	var s interface {
		Handler() http.Handler
		Shutdown(context.Context) error
	}
	if multi {
		opts := server.MultiOptions{Root: dir}
		if login != nil {
			opts.BrowserUser = login.browserUser
			opts.BrowserLoginURL = oidcLoginPath
		}
		s, err = server.NewMulti(opts)
	} else {
		s, err = server.New(server.Options{Root: dir, Token: token})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	handler := s.Handler()
	if login != nil {
		handler = login.wrap(handler)
	}
	hs := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	served := make(chan error, 2)
	go func() { served <- hs.Serve(ln) }()
	fmt.Fprintln(os.Stderr, "soma: listening on", ln.Addr())

	var tailnet io.Closer
	if key := os.Getenv("TS_AUTHKEY"); key != "" {
		tln, closer, err := listenTailnet(dir, *hostname, key)
		if err != nil {
			fmt.Fprintln(os.Stderr, "soma:", err)
			hs.Close()
			return 1
		}
		tailnet = closer
		go func() { served <- hs.Serve(tln) }()
		fmt.Fprintf(os.Stderr, "soma: listening on the tailnet as %s, port 80\n", *hostname)
	}

	code := 0
	select {
	case <-ctx.Done():
	case err := <-served:
		fmt.Fprintln(os.Stderr, "soma:", err)
		code = 1
	}
	stop()

	httpCtx, cancel := context.WithTimeout(context.Background(), httpShutdownLimit)
	defer cancel()
	httpDone := make(chan error, 1)
	go func() { httpDone <- hs.Shutdown(httpCtx) }()
	if err := s.Shutdown(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		code = 1
	}
	if err := <-httpDone; err != nil {
		hs.Close()
	}
	_ = trace.Wait(httpCtx)
	if tailnet != nil {
		tailnet.Close()
	}
	return code
}

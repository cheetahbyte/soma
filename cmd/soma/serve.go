package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cheetahbyte/soma/internal/trace"
	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/soma"
)

const (
	defaultDrainLimit = 2 * time.Minute
	httpShutdownLimit = 10 * time.Second
)

// Reserve 10 seconds for cleanup and 20 seconds for platform overhead.
// Keep the total below the client's five-minute reconnect window.
func drainLimit(seconds string) time.Duration {
	n, err := strconv.Atoi(seconds)
	if err != nil || n <= 0 {
		return defaultDrainLimit
	}
	return max(0, time.Duration(min(n, 270)-30)*time.Second)
}

func serveCommand(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:7662", "address to serve on")
	tlsAddr := fs.String("tls-listen", "", "additional direct HTTPS address for device identities")
	certPath := fs.String("tls-cert", "", "HTTPS certificate chain (PEM)")
	keyPath := fs.String("tls-key", "", "HTTPS private key (PEM)")
	hostname := fs.String("hostname", "soma", "host name on the tailnet")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || (*tlsAddr != "") != (*certPath != "") || (*tlsAddr != "") != (*keyPath != "") {
		fmt.Fprintln(os.Stderr, "usage: soma serve [--listen <addr>] [--hostname <name>] [--tls-listen <addr> --tls-cert <file> --tls-key <file>]")
		return 2
	}
	var identityTLS *tls.Config
	if *tlsAddr != "" {
		cert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "soma: HTTPS certificate:", err)
			return 1
		}
		identityTLS = deviceTLS(cert)
	}
	dir, err := root()
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	token := os.Getenv("SOMA_TOKEN")
	login, err := oidcFromEnv(context.Background(), dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	switch {
	case login != nil && token != "":
		fmt.Fprintln(os.Stderr, "soma: both OIDC and SOMA_TOKEN are set; set the SOMA_OIDC_* variables for a team, or only SOMA_TOKEN for single-user mode")
		return 2
	case login == nil && token == "":
		fmt.Fprintln(os.Stderr, "soma: no sign-in is configured; set SOMA_OIDC_ISSUER, SOMA_OIDC_CLIENT_ID, SOMA_OIDC_CLIENT_SECRET, and SOMA_OIDC_REDIRECT_URL for a team, or SOMA_TOKEN for single-user mode")
		return 2
	case token != "":
		if login, err = tokenLoginFor(dir, token); err != nil {
			fmt.Fprintln(os.Stderr, "soma:", err)
			return 1
		}
	default:
		unlinked, err := server.MigrateUsers(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "soma:", err)
			return 1
		}
		if len(unlinked) > 0 {
			fmt.Fprintf(os.Stderr, "soma: these accounts have no OIDC identity and can no longer sign in: %s. Remove them with \"soma user remove <name>\" (their data stays on disk) before starting\n", strings.Join(unlinked, ", "))
			return 1
		}
	}
	trace.InitFromEnv(soma.Version)
	s, err := server.NewMulti(server.MultiOptions{
		Root: dir, BrowserUser: login.browserUser, BrowserLoginURL: login.loginPath(),
		PublicTopModels: os.Getenv("SOMA_PUBLIC_TOP_MODELS") == "1",
		PublicOrigin:    os.Getenv("SOMA_PUBLIC_ORIGIN"),
	})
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
	handler := login.wrap(s.Handler())
	hs := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	served := make(chan error, 3)
	if identityTLS != nil {
		secure, err := tls.Listen("tcp", *tlsAddr, identityTLS)
		if err != nil {
			ln.Close()
			fmt.Fprintln(os.Stderr, "soma:", err)
			return 1
		}
		go func() { served <- hs.Serve(secure) }()
		fmt.Fprintln(os.Stderr, "soma: HTTPS listening on", secure.Addr())
	}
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
		stop() // A second signal can interrupt the drain.
		// Keep all listeners up so new work gets a retryable response.
		select {
		case <-s.BeginDrain():
		case <-time.After(drainLimit(os.Getenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS"))):
			fmt.Fprintln(os.Stderr, "soma: drain timed out; canceling active requests")
			hs.Close()
		}
	case err := <-served:
		fmt.Fprintln(os.Stderr, "soma:", err)
		code = 1
	}
	stop()

	httpCtx, cancel := context.WithTimeout(context.Background(), httpShutdownLimit)
	defer cancel()
	httpDone := make(chan error, 1)
	go func() { httpDone <- hs.Shutdown(httpCtx) }()
	if err := s.Shutdown(httpCtx); err != nil {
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

// TLS verifies possession; Soma authorizes the public key on each request.
// A browser can still visit the consent page without a client certificate.
func deviceTLS(cert tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert, SessionTicketsDisabled: true}
}

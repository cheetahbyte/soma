package client

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"syscall"
	"time"

	httpwire "github.com/cheetahbyte/soma/pkg/provider/wire"
	"github.com/cheetahbyte/soma/pkg/wire"
)

const retryWindow = 5 * time.Minute

type drainKey struct{}

// WithDrainWait registers a callback for shutdowns and recovery probes. Each
// affected request reports true before waiting and false when the handshake
// resumes or fails. Concurrent requests can call notify concurrently.
func WithDrainWait(ctx context.Context, notify func(bool)) context.Context {
	return context.WithValue(ctx, drainKey{}, notify)
}

// One budget across the stream handshake, including any missing blobs.
// Wait on the caller, not the stream's detached abort context.
type backoff struct {
	caller  context.Context
	until   time.Time
	delay   time.Duration
	waiting bool
}

func newBackoff(ctx context.Context) *backoff {
	return &backoff{caller: ctx, until: time.Now().Add(retryWindow), delay: 250 * time.Millisecond}
}

// open retries only before dispatch or after an explicit Soma rejection.
// Once handed back, the response (including a broken stream) is final.
func (c *client) open(ctx context.Context, b *backoff, method, path string, body []byte) (*http.Response, error) {
	notify, _ := b.caller.Value(drainKey{}).(func(bool))
	for {
		if err := b.caller.Err(); err != nil {
			return nil, err
		}
		res, err := c.request(ctx, method, path, body)
		var hint time.Duration
		draining := false
		switch {
		case err != nil:
			var op *net.OpError
			if !errors.As(err, &op) || op.Op != "dial" || !(errors.Is(op, syscall.ECONNREFUSED) || op.Timeout()) {
				return nil, c.networkError(err)
			}
			err = c.networkError(err)
		case method == http.MethodGet && res.Header.Get(wire.HeaderProtocol) == "" &&
			(res.StatusCode == 502 || res.StatusCode == 503 || res.StatusCode == 504):
			hint = httpwire.RetryAfter(res.Header)
			err = c.checkProtocol(res)
			res.Body.Close()
		case res.StatusCode == http.StatusServiceUnavailable:
			if err := c.checkProtocol(res); err != nil {
				res.Body.Close()
				return nil, err
			}
			timer := time.AfterFunc(c.idle, func() { res.Body.Close() })
			err, hint = c.decodeError(res)
			timer.Stop()
			res.Body.Close()
			if hint < 0 {
				return nil, err
			}
			draining = true
		default:
			return res, nil
		}

		wait := max(hint, b.delay/2) + rand.N(b.delay/2)
		b.delay = min(2*b.delay, 10*time.Second)
		if wait >= time.Until(b.until) {
			return nil, err
		}
		if (draining || path == "/v1/whoami") && notify != nil && !b.waiting {
			b.waiting = true
			notify(true)
			defer func() { b.waiting = false; notify(false) }()
		}
		select {
		case <-b.caller.Done():
			return nil, b.caller.Err()
		case <-time.After(wait):
			if !time.Now().Before(b.until) {
				return nil, err
			}
		}
		// During a restart a proxy may serve 502s. Wait those out on a
		// safe read, not a POST whose execution would be ambiguous.
		if draining && method != http.MethodGet {
			if err := c.waitReady(b); err != nil {
				return nil, err
			}
		}
	}
}

func (c *client) waitReady(b *backoff) error {
	ctx, cancel := context.WithDeadline(b.caller, b.until)
	defer cancel()
	probe, err := c.open(ctx, b, http.MethodGet, "/v1/whoami", nil)
	if err != nil {
		return err
	}
	defer probe.Body.Close()
	if err := c.checkProtocol(probe); err != nil {
		return err
	}
	if probe.StatusCode != http.StatusOK {
		return c.responseError(probe)
	}
	return nil
}

package daemon_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The broker reports a changed credential through the hook the daemon
// gave it, and the daemon has the manager reconnect the connector: a
// connector that needs auth goes through starting and, with no token
// stored yet, back to needs_auth.
func TestCredentialChangeReconnectsTheConnector(t *testing.T) {
	// Registered first, so it runs last: after the daemon has stopped.
	t.Cleanup(func() { goleak.VerifyNone(t) })
	fake := fakeupstream.StartStreamable(t, fakeupstream.V20251125)
	h := newHost(t)
	r := serve(t, h, h.options(t), map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"tracker": map[string]any{"url": fake.URL, "auth": map[string]any{"type": "oauth"}}},
	})
	before := r.waitStatus(t, "tracker needs_auth", func(s admin.Status) bool {
		c, ok := connector(s, "tracker")
		return ok && c.State == upstream.StateNeedsAuth
	})
	since, _ := connector(before, "tracker")

	r.d.CredentialChanged("tracker")

	r.waitStatus(t, "tracker reconnected", func(s admin.Status) bool {
		c, ok := connector(s, "tracker")
		return ok && c.State == upstream.StateNeedsAuth && c.Since.After(since.Since)
	})
	r.stop()
}

// The reconnect a credential change starts runs in the background, and
// shutdown cancels it: an upstream that never answers the connect holds
// neither Serve nor a goroutine past it.
func TestShutdownCancelsACredentialReconnectThatHangs(t *testing.T) {
	// Registered first, so it runs last: after the upstream is released and
	// closed.
	t.Cleanup(func() { goleak.VerifyNone(t) })
	fake := fakeupstream.StartStreamable(t, fakeupstream.V20251125)
	target, err := url.Parse(fake.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	// It forwards to the fake until hanging is set; from then on it accepts
	// every POST, the reconnect's initialize among them, and never answers
	// it. The old session's close (a DELETE) still goes through.
	var hanging atomic.Bool
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hanging.Load() || r.Method != http.MethodPost {
			proxy.ServeHTTP(w, r)
			return
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(front.Close)
	t.Cleanup(func() { close(release) })

	h := newHost(t)
	r := serve(t, h, h.options(t), map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"slow": map[string]any{"url": front.URL}},
	})
	r.waitStatus(t, "slow ready", func(s admin.Status) bool {
		c, ok := connector(s, "slow")
		return ok && c.State == upstream.StateReady
	})

	hanging.Store(true)
	r.d.CredentialChanged("slow")
	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the credential change never reconnected to the upstream")
	}

	// Well inside the 60s connect timeout, which alone would end it.
	const budget = 5 * time.Second
	stopped := make(chan struct{})
	go func() {
		r.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(budget):
		t.Fatalf("Serve did not return within %v of shutdown while a credential reconnect hung", budget)
	}
}

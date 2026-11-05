package auth_test

import (
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// newBrokeredManager returns a Manager with a real Broker as its
// AuthTransport, as the daemon wires them.
func newBrokeredManager(t *testing.T, h *brokerHarness) *upstream.Manager {
	t.Helper()
	m := upstream.New(upstream.Options{
		Logger:        zerolog.New(zerolog.NewTestWriter(t)),
		AuthTransport: h.broker.Transport,
	})
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return m
}

// apply applies next to m as the daemon's reload does from an empty config:
// one config.Diff, handed to Apply.
func apply(t *testing.T, m *upstream.Manager, next config.Connectors) {
	t.Helper()
	cfg := &config.Config{Connectors: next}
	m.Apply(t.Context(), cfg.Connectors, config.Diff(nil, cfg))
}

// TestNewOAuthConnectorConnectsAuthorized adds an OAuth connector through
// Apply alone. Its first connect carries the stored token, so the protected
// upstream answers and the connector is ready: the Broker gets the dialed
// config from the connect, and nothing has to tell it about the new
// connector first.
func TestNewOAuthConnectorConnectsAuthorized(t *testing.T) {
	up := fakeupstream.StartStreamable(t, fakeupstream.V20251125)
	target, err := url.Parse(up.URL)
	if err != nil {
		t.Fatalf("parse upstream url: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	h := newBrokerHarness(t, fakeas.WithResourceHandler(proxy))
	h.seed(t, "", time.Hour)
	m := newBrokeredManager(t, h)

	apply(t, m, config.Connectors{"linear": h.conn})

	got := m.Status()
	if len(got) != 1 || got[0].Connector != "linear" || got[0].State != upstream.StateReady {
		t.Fatalf("Status = %+v, want linear ready", got)
	}
}

// TestUpstreamErrorCarriesProviderCode runs a real Broker as upstream's
// AuthTransport. A Slack-style refresh failure (200 {"ok":false,
// "error":"invalid_refresh_token"}) reaches upstream through net/http's
// *url.Error, and upstream's *Error keeps the provider code.
func TestUpstreamErrorCarriesProviderCode(t *testing.T) {
	h := newBrokerHarness(t, fakeas.WithSlackStyleErrors())
	h.seed(t, "", 30*time.Second)
	h.as.FailTokenRequests("invalid_refresh_token")
	m := newBrokeredManager(t, h)
	apply(t, m, config.Connectors{"linear": h.conn})

	_, err := m.Call(t.Context(), "linear", "echo", nil)

	e, ok := upstream.AsError(err)
	if !ok {
		t.Fatalf("Call error = %v (%T), want an *upstream.Error", err, err)
	}
	want := []any{upstream.KindNeedsAuth, upstream.CaseTokenRevoked, "invalid_refresh_token"}
	if diff := cmp.Diff(want, []any{e.Kind, e.Case, e.ProviderCode}); diff != "" {
		t.Errorf("Kind, Case, ProviderCode (-want +got):\n%s", diff)
	}
}

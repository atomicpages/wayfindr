package auth_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// TestUpstreamErrorCarriesProviderCode runs a real Broker as upstream's
// AuthTransport. A Slack-style refresh failure (200 {"ok":false,
// "error":"invalid_refresh_token"}) reaches upstream through net/http's
// *url.Error, and upstream's *Error keeps the provider code.
func TestUpstreamErrorCarriesProviderCode(t *testing.T) {
	h := newBrokerHarness(t, fakeas.WithSlackStyleErrors())
	h.seed(t, "", 30*time.Second)
	h.as.FailTokenRequests("invalid_refresh_token")
	m := upstream.New(upstream.Options{
		Logger:        zerolog.New(zerolog.NewTestWriter(t)),
		AuthTransport: h.broker.Transport,
	})
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	m.Apply(t.Context(), config.Connectors{"linear": h.conn})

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

package auth_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/auth"
	"github.com/atomicpages/wayfindr/internal/store"
)

// The tests in this file cover what ends a connector's credential, or an
// auth flow that would make one (wayfindr-141): Revoke, CancelFlows, and
// the token expiry the status reports.

// Revoke deletes the whole credentials row, the stored DCR client with the
// token, and reports the change, so the connector needs auth.
func TestRevokeDeletesTheCredentialAndReportsTheChange(t *testing.T) {
	h := newBrokerHarness(t)
	h.seedDCR(t, time.Hour)

	found, err := h.broker.Revoke(t.Context(), "linear")

	if err != nil || !found {
		t.Fatalf("Revoke = %v, %v; want true, nil", found, err)
	}
	if _, err := h.store.GetCredential(t.Context(), h.user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetCredential after Revoke: err = %v, want ErrNotFound", err)
	}
	// One change for the seeded grant, one for the revoke.
	if diff := cmp.Diff([]string{"linear", "linear"}, h.changed.get()); diff != "" {
		t.Errorf("OnCredentialChanged calls (-want +got):\n%s", diff)
	}
	_, err = h.get(t)
	if caseOf(err) != auth.CaseNoCredential {
		t.Errorf("get after Revoke = %v, want needs_auth no_credential", err)
	}
}

func TestRevokeWithoutACredentialReportsNone(t *testing.T) {
	h := newBrokerHarness(t)

	found, err := h.broker.Revoke(t.Context(), "linear")

	if err != nil || found {
		t.Errorf("Revoke = %v, %v; want false, nil", found, err)
	}
	if got := h.changed.get(); len(got) != 0 {
		t.Errorf("OnCredentialChanged calls = %q, want none: nothing changed", got)
	}
}

// A revoke, and the daemon's CancelFlows on a url change or a removal, end
// the connector's pending flows: the browser's late callback exchanges no
// code and stores no token, and its page says why.
func TestCancelledFlowsStoreNoToken(t *testing.T) {
	tests := []struct {
		name   string
		cancel func(*brokerHarness, *testing.T)
	}{
		{"Revoke", func(h *brokerHarness, t *testing.T) {
			if _, err := h.broker.Revoke(t.Context(), "linear"); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
		}},
		{"CancelFlows", func(h *brokerHarness, _ *testing.T) { h.broker.CancelFlows("linear") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newBrokerHarness(t)
			f := h.start(t)
			cb := consent(t, f.AuthorizeURL)

			tt.cancel(h, t)
			status, _ := h.callback(t, cb)

			if status != http.StatusBadRequest {
				t.Errorf("late callback = %d, want 400", status)
			}
			got := h.result(t, f.ID)
			if got.State != auth.FlowFailed || caseOf(got.Err) != auth.CaseFlowCancelled {
				t.Errorf("WaitFlow = %+v, want failed flow_cancelled", got)
			}
			if n := len(h.codeExchanges()); n != 0 {
				t.Errorf("code exchanges = %d, want none", n)
			}
			if _, err := h.store.GetCredential(t.Context(), h.user, "linear"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetCredential after the late callback: err = %v, want ErrNotFound", err)
			}
		})
	}
}

// A revoke that lands while the callback is exchanging the code wins: the
// exchanged token is not stored after the revoke.
func TestRevokeDuringTheCodeExchangeStoresNoToken(t *testing.T) {
	h := newBrokerHarness(t)
	exchanging, release := make(chan struct{}), make(chan struct{})
	o := h.opts
	o.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && r.URL.String() == h.as.TokenEndpoint {
			close(exchanging)
			<-release
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	h.broker = auth.NewBroker(o)
	f := h.start(t)
	cb := consent(t, f.AuthorizeURL)

	called := make(chan int, 1)
	go func() {
		status, _ := h.callback(t, cb)
		called <- status
	}()
	<-exchanging
	_, err := h.broker.Revoke(t.Context(), "linear")
	close(release)
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if status := <-called; status != http.StatusBadRequest {
		t.Errorf("callback = %d, want 400", status)
	}
	if got := h.result(t, f.ID); got.State != auth.FlowFailed || caseOf(got.Err) != auth.CaseFlowCancelled {
		t.Errorf("WaitFlow = %+v, want failed flow_cancelled", got)
	}
	if _, err := h.store.GetCredential(t.Context(), h.user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetCredential after the callback: err = %v, want ErrNotFound", err)
	}
	if got := h.changed.get(); len(got) != 0 {
		t.Errorf("OnCredentialChanged calls = %q, want none", got)
	}
}

// CancelFlows ends only the named connector's flows.
func TestCancelFlowsLeavesOtherConnectorsFlows(t *testing.T) {
	h := newBrokerHarness(t)
	f := h.start(t)

	h.broker.CancelFlows("github")

	if got := h.result(t, f.ID); got.State != auth.FlowPending {
		t.Errorf("WaitFlow of linear's flow = %+v, want pending", got)
	}
}

func TestTokenExpiry(t *testing.T) {
	h := newBrokerHarness(t)

	if got, err := h.broker.TokenExpiry(t.Context(), "linear"); err != nil || !got.IsZero() {
		t.Errorf("TokenExpiry with no credential = %v, %v; want zero, nil", got, err)
	}

	h.seed(t, "", time.Hour)

	want := time.Date(2026, 11, 4, 13, 0, 0, 0, time.UTC)
	if got, err := h.broker.TokenExpiry(t.Context(), "linear"); err != nil || !got.Equal(want) {
		t.Errorf("TokenExpiry = %v, %v; want %v", got, err, want)
	}
}

// A token stored without an expiry (the server sent no expires_in) has
// none to report.
func TestTokenExpiryOfATokenWithoutOne(t *testing.T) {
	h := newBrokerHarness(t)
	if err := auth.SeedToken(t.Context(), h.broker, "linear", h.as.ResourceURL, "access", "", time.Time{}, ""); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	if got, err := h.broker.TokenExpiry(t.Context(), "linear"); err != nil || !got.IsZero() {
		t.Errorf("TokenExpiry = %v, %v; want zero, nil", got, err)
	}
}

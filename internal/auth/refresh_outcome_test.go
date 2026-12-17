package auth_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/auth"
)

// refreshReport is one OnRefresh call.
type refreshReport struct {
	Connector string
	Outcome   auth.RefreshOutcome
}

// refreshReports records OnRefresh calls, safely across goroutines.
type refreshReports struct {
	mu   sync.Mutex
	list []refreshReport
}

func (r *refreshReports) add(connector string, outcome auth.RefreshOutcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, refreshReport{connector, outcome})
}

func (r *refreshReports) get() []refreshReport {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]refreshReport(nil), r.list...)
}

// wantRefreshed wants h's broker to have reported refreshes of "linear"
// with these outcomes, in order, and no others.
func wantRefreshed(t *testing.T, h *brokerHarness, outcomes ...auth.RefreshOutcome) {
	t.Helper()
	var want []refreshReport

	for _, o := range outcomes {
		want = append(want, refreshReport{"linear", o})
	}

	if diff := cmp.Diff(want, h.refreshed.get()); diff != "" {
		t.Errorf("OnRefresh calls (-want +got):\n%s", diff)
	}
}

func TestRefreshReportsOK(t *testing.T) {
	h := newBrokerHarness(t)
	h.seed(t, "", 30*time.Second)

	if status, err := h.get(t); err != nil || status != http.StatusOK {
		t.Fatalf("get = %d, %v; want 200", status, err)
	}

	wantRefreshed(t, h, auth.RefreshOK)

	// A token still fresh is not refreshed, and nothing is reported.
	if status, err := h.get(t); err != nil || status != http.StatusOK {
		t.Fatalf("second get = %d, %v; want 200", status, err)
	}

	wantRefreshed(t, h, auth.RefreshOK)
}

// A refresh that has no client to spend the refresh token with failed:
// the grant cannot be renewed.
func TestRefreshWithNoClientReportsFailed(t *testing.T) {
	h := newBrokerHarness(t)
	h.seed(t, "", 30*time.Second)
	// The seeded grant has no stored DCR client, and the config no longer
	// names one.
	h.conn.Auth.ClientID = ""

	if _, err := h.get(t); !isCase(err, auth.CaseRefreshFailed) {
		t.Fatalf("get = %v; want an auth error with case %s", err, auth.CaseRefreshFailed)
	}

	wantRefreshed(t, h, auth.RefreshFailed)
}

// An expired token with no refresh token is not refreshed, so no refresh
// is reported.
func TestExpiredTokenWithNoRefreshTokenReportsNothing(t *testing.T) {
	h := newBrokerHarness(t)
	access, _ := h.authorize(t, "")

	if err := auth.SeedToken(t.Context(), h.broker, "linear", h.as.ResourceURL, h.tokenEndpoint(), access, "",
		h.clock.Now().Add(30*time.Second), ""); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	if _, err := h.get(t); !isCase(err, auth.CaseRefreshFailed) {
		t.Fatalf("get = %v; want an auth error with case %s", err, auth.CaseRefreshFailed)
	}

	wantRefreshed(t, h)
}

func TestRefreshWithNilOnRefresh(t *testing.T) {
	h := newBrokerHarness(t)
	h.opts.OnRefresh = nil
	h.broker = auth.NewBroker(h.opts)
	h.seed(t, "", 30*time.Second)

	if status, err := h.get(t); err != nil || status != http.StatusOK {
		t.Fatalf("get = %d, %v; want 200", status, err)
	}

	if got := h.refreshes(); len(got) != 1 {
		t.Errorf("refreshes = %q, want one", got)
	}
}

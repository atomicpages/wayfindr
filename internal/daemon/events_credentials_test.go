package daemon_test

import (
	"encoding/json"
	"net/http"

	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.uber.org/goleak"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The credential events as the daemon writes them (ADR 0027,
// Credentials), driven as the user is: an auth flow's callback stores a
// token, a call refreshes it, and `wayfindr auth logout` revokes it.

// credentialEvents lists the event log's credential events, newest first.
func credentialEvents(t *testing.T, r running) []admin.Event {
	t.Helper()

	got, err := r.admin().Events(t.Context(), admin.EventsQuery{Kinds: []string{"credential_stored", "credential_revoked"}, Limit: admin.MaxCallsLimit})

	if err != nil {
		t.Fatalf("admin events: %v", err)
	}

	return got.Events
}

// waitCredentialEvents polls until the log lists n credential events, and
// returns them, newest first.
func waitCredentialEvents(t *testing.T, r running, n int) []admin.Event {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for {
		got := credentialEvents(t, r)

		if len(got) == n {
			return got
		}

		if time.Now().After(deadline) {
			t.Fatalf("the event log never listed exactly %d credential events; last: %+v", n, got)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// oauthConnectorConfig is a config with one OAuth connector, linear, at u,
// whose [auth] table is auth, on listen.
func oauthConnectorConfig(listen, u string, auth map[string]any) map[string]any {
	return map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"linear": map[string]any{"url": u, "auth": auth}},
	}
}

// TestEventsAnAuthFlowIsOneCredentialStoredWithTheGrantKindAndALogoutOneCredentialRevoked:
// an auth flow that stores a credential writes one credential_stored for
// the connector, whose detail says the grant, the authorization code; the
// connector is reconnected and its tools synced; the refreshes that
// follow, which the token's 30s life forces, write none; and a logout
// writes one credential_revoked with no detail, since the deleted row kept
// no grant kind, leaving the connector in needs_auth.
func TestEventsAnAuthFlowIsOneCredentialStoredWithTheGrantKindAndALogoutOneCredentialRevoked(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	as := fakeas.Start(t,
		fakeas.WithResourceHandler(reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)),
		fakeas.WithTokenLifetime(30*time.Second))
	h := newHost(t)
	r := serve(t, h, h.options(t), oauthConnectorConfig(freeAddr(t), as.ResourceURL, map[string]any{"type": "oauth"}))
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))

	if got := credentialEvents(t, r); len(got) != 0 {
		t.Fatalf("the credential events before any flow = %+v, want none", got)
	}

	authorizeLinear(t, r)

	want := []admin.Event{{Kind: "credential_stored", Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"authorization_code"}`)}}

	if diff := cmp.Diff(want, waitCredentialEvents(t, r, 1), withoutIDs); diff != "" {
		t.Fatalf("the credential events after the flow (-want +got):\n%s", diff)
	}

	// The reconnect synced the connector's tools: it is ready, with them.
	r.waitStatus(t, "linear ready with its tool", all(stateIs("linear", upstream.StateReady), func(s admin.Status) bool {
		c, _ := connector(s, "linear")

		return c.Tools == 1 && c.LastSync != nil
	}))

	// Two uses of the token, each a refresh since the token lives 30s.
	for range 2 {
		call(t, r.mcp, "call_tool", map[string]any{"name": "linear.echo", "arguments": map[string]any{"text": "hi"}})
	}

	deadline := time.Now().Add(15 * time.Second)

	for refreshes := 0; refreshes < 2; {
		refreshes = 0

		for _, tr := range as.TokenRequests() {
			if tr.GrantType == "refresh_token" {
				refreshes++
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("the authorization server saw %d refreshes, want 2", refreshes)
		}

		time.Sleep(10 * time.Millisecond)
	}

	if diff := cmp.Diff(want, credentialEvents(t, r), withoutIDs); diff != "" {
		t.Errorf("the credential events after two refreshes (-want +got):\n%s", diff)
	}

	// The logout: one credential_revoked with no detail, and the connector
	// back in needs_auth.
	got, err := r.admin().Revoke(t.Context(), "linear")

	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if got.Result == nil || got.Result.State != upstream.StateNeedsAuth {
		t.Errorf("Revoke = %+v, want linear in needs_auth", got)
	}

	// The log lists the newest first: the revoke, then the store, whose
	// connector and detail it repeats.
	want = []admin.Event{
		{Kind: "credential_revoked", Connector: "linear", Subject: "linear"},
		want[0],
	}

	if diff := cmp.Diff(want, waitCredentialEvents(t, r, 2), withoutIDs); diff != "" {
		t.Errorf("the credential events after the logout (-want +got):\n%s", diff)
	}

	// A revoke with no credential left is refused and writes none.
	if _, err := r.admin().Revoke(t.Context(), "linear"); statusOf(err) != http.StatusNotFound {
		t.Errorf("a second Revoke = %v, want 404", err)
	}

	if n := len(credentialEvents(t, r)); n != 2 {
		t.Errorf("the credential events after a refused revoke = %d, want the same 2", n)
	}

	r.stop()
}

// TestEventsACredentialsGrantIsTheFlowNotTheClientsRegistration: through a
// client the config names ahead of time, the credential reads the same
// authorization_code as through one Wayfindr registered by DCR: how the
// client was registered is not the grant. The revoke again has no detail.
func TestEventsACredentialsGrantIsTheFlowNotTheClientsRegistration(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	listen := freeAddr(t)
	as := fakeas.Start(t,
		fakeas.WithResourceHandler(reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)),
		fakeas.WithClient("tracker-app", "", "http://"+listen+"/oauth/callback"), fakeas.WithoutDCR())
	h := newHost(t)
	r := serve(t, h, h.options(t), oauthConnectorConfig(listen, as.ResourceURL, map[string]any{"type": "oauth", "client_id": "tracker-app"}))
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))

	authorizeLinear(t, r)

	if diff := cmp.Diff([]admin.Event{{Kind: "credential_stored", Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"authorization_code"}`)}},
		waitCredentialEvents(t, r, 1), withoutIDs); diff != "" {
		t.Fatalf("the credential events after the flow (-want +got):\n%s", diff)
	}

	if _, err := r.admin().Revoke(t.Context(), "linear"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if diff := cmp.Diff([]admin.Event{
		{Kind: "credential_revoked", Connector: "linear", Subject: "linear"},
		{Kind: "credential_stored", Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"authorization_code"}`)},
	}, waitCredentialEvents(t, r, 2), withoutIDs); diff != "" {
		t.Errorf("the credential events after the logout (-want +got):\n%s", diff)
	}

	r.stop()
}

// authorizeByDevice runs linear's device code flow as `wayfindr auth login
// --device` and the user would: the daemon starts it, the user approves
// the code, and the flow is waited on. It fails the test unless linear
// ends ready.
func authorizeByDevice(t *testing.T, r running, as *fakeas.Server) {
	t.Helper()

	c := r.admin()
	f, err := c.StartAuth(t.Context(), "linear", admin.AuthStart{Device: true})

	if err != nil {
		t.Fatalf("StartAuth device: %v", err)
	}

	if f.UserCode == "" || !as.ApproveDevice(f.UserCode) {
		t.Fatalf("the flow's user code %q was not approved by the authorization server", f.UserCode)
	}

	if got := waitFlow(t, c, f.FlowID); got.State != admin.FlowDone || got.Result == nil || got.Result.State != upstream.StateReady {
		t.Fatalf("WaitAuth = %+v (result %+v), want done with linear ready", got, got.Result)
	}
}

// TestEventsADeviceFlowIsOneCredentialStoredAsDeviceCode: a device code
// flow that stores a credential writes one credential_stored whose detail
// names the grant in its short word, device_code, not the RFC 8628 URN
// that is its grant_type.
func TestEventsADeviceFlowIsOneCredentialStoredAsDeviceCode(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	as := fakeas.Start(t,
		fakeas.WithResourceHandler(reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)),
		fakeas.WithDeviceCode(), fakeas.WithDeviceTiming(600, 1))
	h := newHost(t)
	r := serve(t, h, h.options(t), oauthConnectorConfig(freeAddr(t), as.ResourceURL, map[string]any{"type": "oauth"}))
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))

	authorizeByDevice(t, r, as)

	if diff := cmp.Diff([]admin.Event{{Kind: "credential_stored", Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"device_code"}`)}},
		waitCredentialEvents(t, r, 1), withoutIDs); diff != "" {
		t.Errorf("the credential events after the device flow (-want +got):\n%s", diff)
	}

	r.stop()
}

// TestEventsAnUnattendedGrantsRevokeIsOneCredentialRevokedWithItsGrant: a
// connector with a client credentials grant holds its token in memory and
// stores no credential, so it makes no credential_stored; its revoke, which
// forgets that token, writes one credential_revoked naming the grant, and
// the connector is reconnected and its grant runs again.
func TestEventsAnUnattendedGrantsRevokeIsOneCredentialRevokedWithItsGrant(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	as := fakeas.Start(t,
		fakeas.WithResourceHandler(reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)),
		fakeas.WithClient("svc", "s3cret"))
	h := newHost(t)
	r := serve(t, h, h.options(t), oauthConnectorConfig(freeAddr(t), as.ResourceURL, map[string]any{
		"type": "oauth", "grant": "client_credentials", "client_id": "svc", "client_secret": "s3cret",
		"authorization_server": as.Issuer,
	}))
	r.waitStatus(t, "linear synced by its unattended grant", synced("linear"))

	if got := credentialEvents(t, r); len(got) != 0 {
		t.Fatalf("the credential events of an unattended grant before its revoke = %+v, want none: nothing is stored", got)
	}

	got, err := r.admin().Revoke(t.Context(), "linear")

	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if got.Result == nil || got.Result.State != upstream.StateReady {
		t.Errorf("Revoke = %+v, want linear ready again: the grant runs again", got)
	}

	if diff := cmp.Diff([]admin.Event{{Kind: "credential_revoked", Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"client_credentials"}`)}},
		waitCredentialEvents(t, r, 1), withoutIDs); diff != "" {
		t.Errorf("the credential events after the revoke (-want +got):\n%s", diff)
	}

	r.stop()
}

package daemon_test

import (
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.uber.org/goleak"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The tests in this file cover the end of a credential (wayfindr-141):
// `wayfindr auth revoke`'s call to the admin API, a connector whose url
// changes under its token, and what the status shows of credentials.

// linearAS is a fake authorization server in front of a fake MCP upstream
// pinned to version, whose authorized requests record their Authorization
// header in seen.
func linearAS(t *testing.T, version string, seen *headerLog) *fakeas.Server {
	t.Helper()
	up := fakeupstream.StartStreamable(t, version)
	target, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	return fakeas.Start(t, fakeas.WithResourceHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.add(r.Header.Get("Authorization"))
		proxy.ServeHTTP(w, r)
	})))
}

// oauthConfig is a config with one OAuth connector, linear, at u.
func oauthConfig(listen, u string) map[string]any {
	return map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"linear": map[string]any{"url": u, "auth": map[string]any{"type": "oauth"}}},
	}
}

// authorizeLinear runs linear's auth flow as `wayfindr auth` and the
// browser would, and waits until linear is ready.
func authorizeLinear(t *testing.T, r running) {
	t.Helper()
	c := admin.NewClient("http://"+r.addr, "", r.client)
	f, err := c.StartAuth(t.Context(), "linear")
	if err != nil {
		t.Fatalf("StartAuth: %v", err)
	}
	_, back := visit(t, f.AuthorizeURL)
	if status, _ := visit(t, back); status != http.StatusOK {
		t.Fatalf("callback = %d, want 200", status)
	}
	got := waitFlow(t, c, f.FlowID)
	if got.State != admin.FlowDone || got.Result == nil || got.Result.State != upstream.StateReady {
		t.Fatalf("WaitAuth = %+v, want done with linear ready", got)
	}
}

// waitFlow long-polls the flow until it is no longer pending.
func waitFlow(t *testing.T, c *admin.Client, id string) admin.AuthFlowStatus {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got, err := c.WaitAuth(t.Context(), id, 5*time.Second)
		if err != nil {
			t.Fatalf("WaitAuth: %v", err)
		}
		if got.State != admin.FlowPending {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("the flow never ended; last: %+v", got)
		}
	}
}

// rawStatus is the body of GET /admin/status as it is on the wire.
func rawStatus(t *testing.T, r running) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+r.addr+"/admin/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The acceptance test of revoke: the status shows the token's expiry and
// never the token; a revoke settles linear in needs_auth through the one
// recovery path, its answer shows it, and a second revoke finds nothing.
func TestRevokeMovesTheConnectorToNeedsAuth(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	var seen headerLog
	// Stateless: the revoke reconnects linear, which closes its session
	// first, and that DELETE goes through the broker, which has no token
	// left to send. A stateful fake would keep the session, and its reader
	// goroutine, for the rest of the test binary (wayfindr-141 follow-up).
	as := linearAS(t, fakeupstream.V20260728, &seen)
	h := newHost(t)
	r := serve(t, h, h.options(t), oauthConfig(freeAddr(t), as.ResourceURL))
	r.waitStatus(t, "linear needs_auth", func(s admin.Status) bool {
		c, ok := connector(s, "linear")
		return ok && c.State == upstream.StateNeedsAuth
	})
	authorizedAt := time.Now()
	authorizeLinear(t, r)

	// fakeas tokens live an hour, from the broker's clock.
	s := getStatus(t, r.client, "http://"+r.addr)
	c, _ := connector(s, "linear")
	if exp := c.TokenExpiresAt; exp == nil || exp.Before(authorizedAt.Add(59*time.Minute)) || exp.After(time.Now().Add(61*time.Minute)) {
		t.Errorf("token_expires_at = %v, want about an hour from now", exp)
	}
	if seen.len() == 0 {
		t.Fatal("the upstream saw no authorized request")
	}
	token := strings.TrimPrefix(seen.since(0)[0], "Bearer ")
	if raw := rawStatus(t, r); token == "" || strings.Contains(raw, token) {
		t.Errorf("the status holds the access token: %s", raw)
	}

	ac := admin.NewClient("http://"+r.addr, "", r.client)
	got, err := ac.Revoke(t.Context(), "linear")
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got.Result == nil || got.Result.State != upstream.StateNeedsAuth || got.Result.TokenExpiresAt != nil ||
		got.Result.Advice == nil || got.Result.Advice.Summary != "The connector has not been authorized yet." {
		t.Errorf("Revoke = %+v (result %+v), want linear in needs_auth with no token", got, got.Result)
	}
	s = getStatus(t, r.client, "http://"+r.addr)
	if c, _ := connector(s, "linear"); c.State != upstream.StateNeedsAuth || c.TokenExpiresAt != nil {
		t.Errorf("status of linear after the revoke = %+v, want needs_auth with no token expiry", c)
	}

	if _, err := ac.Revoke(t.Context(), "linear"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("second Revoke = %v, want 404: there is no credential left", err)
	}
	r.stop()
}

// A credential whose connector was removed is listed as orphaned, the way
// startup and reload keep it, and revoke removes it like any other.
func TestRevokeRemovesAnOrphanedCredential(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	h := newHost(t)
	files := fakeupstream.StartStreamable(t, fakeupstream.V20251125)
	initHost(t, h, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"files": map[string]any{"url": files.URL}},
	})
	putCredential(t, h, "old")
	r := start(t, h, h.options(t))
	r.waitStatus(t, "files synced, old orphaned", func(s admin.Status) bool {
		return synced("files")(s) && cmp.Equal([]string{"old"}, s.OrphanedCredentials)
	})

	got, err := admin.NewClient("http://"+r.addr, "", r.client).Revoke(t.Context(), "old")

	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if diff := cmp.Diff(admin.Revoked{Connector: "old"}, got); diff != "" {
		t.Errorf("Revoke (-want +got):\n%s", diff)
	}
	if s := getStatus(t, r.client, "http://"+r.addr); len(s.OrphanedCredentials) != 0 {
		t.Errorf("orphaned credentials after the revoke = %v, want none", s.OrphanedCredentials)
	}
	r.stop()
}

// A url change puts the connector in needs_auth (url_changed) on reload
// and on the next startup, and the token bound to the old url is never
// sent to the new one. A flow started for the old url is cancelled, so its
// late callback stores nothing.
func TestURLChangeNeedsAuthAndNeverSendsTheTokenToTheNewURL(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	var seenOld, seenNew headerLog
	as := linearAS(t, fakeupstream.V20251125, &seenOld)
	moved := recordingProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL, &seenNew)
	h := newHost(t)
	listen := freeAddr(t)
	r := serve(t, h, h.options(t), oauthConfig(listen, as.ResourceURL))
	r.waitStatus(t, "linear needs_auth", func(s admin.Status) bool {
		c, ok := connector(s, "linear")
		return ok && c.State == upstream.StateNeedsAuth
	})
	authorizeLinear(t, r)
	// A second flow for the old url, whose browser comes back only after
	// the url changed.
	ac := admin.NewClient("http://"+r.addr, "", r.client)
	f, err := ac.StartAuth(t.Context(), "linear")
	if err != nil {
		t.Fatalf("StartAuth: %v", err)
	}
	_, late := visit(t, f.AuthorizeURL)

	urlChanged := func(s admin.Status) bool {
		c, ok := connector(s, "linear")
		return ok && c.State == upstream.StateNeedsAuth && c.Advice != nil && strings.Contains(c.Advice.Summary, "URL changed")
	}
	h.writeConfig(t, oauthConfig(listen, moved.URL))
	r.waitStatus(t, "linear needs_auth because its url changed", urlChanged)

	if status, _ := visit(t, late); status != http.StatusBadRequest {
		t.Errorf("late callback = %d, want 400", status)
	}
	if got := waitFlow(t, ac, f.FlowID); got.State != admin.FlowFailed || got.Advice == nil ||
		!strings.HasPrefix(got.Advice.Summary, "The authorization was cancelled") {
		t.Errorf("WaitAuth of the flow for the old url = %+v, want failed as cancelled", got)
	}

	// On load, as on reload.
	r.stop()
	r = start(t, h, h.options(t))
	r.waitStatus(t, "linear needs_auth because its url changed, after a restart", urlChanged)

	for _, a := range seenNew.since(0) {
		if a != "" {
			t.Errorf("the new url got Authorization %q, want none", a)
		}
	}
	r.stop()
}

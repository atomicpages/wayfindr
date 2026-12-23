package daemon_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

// The token events as the daemon writes them (ADR 0027, Tokens and
// grants), through the admin API's token routes and GET /admin/events. An
// OAuth grant's own creation, which only Wayfindr's authorization server
// drives, is the internal test of events_internal_tokens_test.go.

// tokenDetailOf is an event's detail as a token event's keys.
func tokenDetailOf(t *testing.T, e admin.Event) (kind string, connectors []string, created time.Time) {
	t.Helper()

	var d struct {
		Kind       string    `json:"kind"`
		Connectors []string  `json:"connectors"`
		Created    time.Time `json:"created"`
	}

	if err := json.Unmarshal(e.Detail, &d); err != nil {
		t.Fatalf("detail %s of %s: %v", e.Detail, e.Subject, err)
	}

	return d.Kind, d.Connectors, d.Created
}

// createdTokens creates a scoped token and a remote one through the admin
// API and returns their events, as the log lists them, newest first.
func createdTokens(t *testing.T, r running) map[string]admin.Event {
	t.Helper()

	for _, spec := range []admin.TokenSpec{
		{Name: "nightly", Connectors: []string{"files"}},
		{Name: "grok", Connectors: []string{"files"}, Remote: true},
	} {
		if _, err := r.admin().CreateToken(t.Context(), spec); err != nil {
			t.Fatalf("CreateToken %s: %v", spec.Name, err)
		}
	}

	byName := map[string]admin.Event{}

	for _, e := range r.waitEvents(t, 2).Events {
		byName[e.Subject] = e
	}

	return byName
}

// wantTokenEvent fails the test unless e is a token event of kind, of the
// client token or OAuth grant called name, that is no connector's, whose
// detail says it is tokenKind with connectors, created at created.
func wantTokenEvent(t *testing.T, e admin.Event, kind, name, tokenKind string, connectors []string, created time.Time) {
	t.Helper()

	if e.Kind != store.EventKind(kind) || e.Subject != name || e.Connector != "" {
		t.Errorf("the event = %+v, want %s of %s that is no connector's", e, kind, name)
	}

	gotKind, gotConnectors, gotCreated := tokenDetailOf(t, e)

	if gotKind != tokenKind || !cmp.Equal(gotConnectors, connectors) {
		t.Errorf("%s %s: detail = %s, want kind %s and connectors %v", kind, name, e.Detail, tokenKind, connectors)
	}

	if !gotCreated.Equal(created) {
		t.Errorf("%s %s: detail's created = %v, want the row's CreatedAt %v", kind, name, gotCreated, created)
	}
}

// tokenEventConfig is a config with the one connector the token tests
// name, which nothing listens for: it never connects, so it syncs no tool
// event into the log the token events are counted in.
func tokenEventConfig(t *testing.T) map[string]any {
	t.Helper()

	return map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"files": map[string]any{"url": "http://127.0.0.1:1/mcp"}},
	}
}

// TestEventsAScopedAndARemoteTokenAreOneTokenCreatedEach: creating a scoped
// client token writes one token_created whose subject is the token's name,
// whose detail names it scoped with its connectors, and whose created
// parses to the row's CreatedAt; a remote token reads remote.
func TestEventsAScopedAndARemoteTokenAreOneTokenCreatedEach(t *testing.T) {
	h := newHost(t)
	r := serve(t, h, h.options(t), tokenEventConfig(t))
	c := r.admin()

	rows, err := c.CreateToken(t.Context(), admin.TokenSpec{Name: "nightly", Connectors: []string{"files"}})

	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	remote, err := c.CreateToken(t.Context(), admin.TokenSpec{Name: "grok", Connectors: []string{"files"}, Remote: true})

	if err != nil {
		t.Fatalf("CreateToken remote: %v", err)
	}

	got := r.waitEvents(t, 2)

	if got.Retention != "2160h0m0s" {
		t.Errorf("retention = %q, want the 90-day default", got.Retention)
	}

	if diff := cmp.Diff([]string{"grok:token_created", "nightly:token_created"}, eventLines(got.Events)); diff != "" {
		t.Fatalf("the event log after two tokens (-want +got):\n%s", diff)
	}

	wantTokenEvent(t, got.Events[1], "token_created", "nightly", "scoped", []string{"files"}, rows.CreatedAt)
	wantTokenEvent(t, got.Events[0], "token_created", "grok", "remote", []string{"files"}, remote.CreatedAt)
}

// TestEventsRevokingEachTokenWritesOneTokenRevokedEqualToItsCreation:
// revoking a scoped token and a remote token writes one token_revoked each,
// whose Subject and Detail equal that token's creation's, so the log says
// of each revoke what it revoked. A name neither table has is an error
// and writes none.
func TestEventsRevokingEachTokenWritesOneTokenRevokedEqualToItsCreation(t *testing.T) {
	h := newHost(t)
	r := serve(t, h, h.options(t), tokenEventConfig(t))
	c := r.admin()
	created := createdTokens(t, r)

	for _, name := range []string{"nightly", "grok"} {
		if _, err := c.RevokeToken(t.Context(), name); err != nil {
			t.Fatalf("RevokeToken %s: %v", name, err)
		}
	}

	for _, e := range r.waitEvents(t, 4).Events[:2] {
		creation, ok := created[e.Subject]

		if !ok {
			t.Fatalf("the log lists a revoke of %q, which was not created", e.Subject)
		}

		if e.Kind != "token_revoked" || e.Subject != creation.Subject || !cmp.Equal(e.Detail, creation.Detail) {
			t.Errorf("the revoke of %s = %+v, want token_revoked with its creation's subject and detail %s", e.Subject, e, creation.Detail)
		}
	}

	if _, err := c.RevokeToken(t.Context(), "nobody"); statusOf(err) != http.StatusNotFound {
		t.Errorf("RevokeToken of an unknown name = %v, want 404", err)
	}

	if diff := cmp.Diff([]string{"grok:token_revoked", "nightly:token_revoked", "grok:token_created", "nightly:token_created"}, eventLines(r.waitEvents(t, 4).Events)); diff != "" {
		t.Errorf("the event log after revoking an unknown name (-want +got):\n%s", diff)
	}
}

// TestEventsAFailedTokenCreateWritesNone: a duplicate name and an invalid
// name are refused and write nothing, and the next good create is the one
// event more, which is what shows the refused ones wrote nothing.
func TestEventsAFailedTokenCreateWritesNone(t *testing.T) {
	h := newHost(t)
	r := serve(t, h, h.options(t), tokenEventConfig(t))
	c := r.admin()
	createdTokens(t, r)

	if _, err := c.CreateToken(t.Context(), admin.TokenSpec{Name: "nightly", Connectors: []string{"files"}}); statusOf(err) != http.StatusConflict {
		t.Errorf("CreateToken of a taken name = %v, want 409", err)
	}

	if _, err := c.CreateToken(t.Context(), admin.TokenSpec{Name: "Not A Name", Connectors: []string{"files"}}); statusOf(err) != http.StatusBadRequest {
		t.Errorf("CreateToken of an invalid name = %v, want 400", err)
	}

	if diff := cmp.Diff([]string{"grok:token_created", "nightly:token_created"}, eventLines(r.waitEvents(t, 2).Events)); diff != "" {
		t.Errorf("the event log after refused creates (-want +got):\n%s", diff)
	}

	if _, err := c.CreateToken(t.Context(), admin.TokenSpec{Name: "ci", Connectors: []string{"files"}}); err != nil {
		t.Fatalf("CreateToken ci: %v", err)
	}

	if diff := cmp.Diff([]string{"ci:token_created", "grok:token_created", "nightly:token_created"}, eventLines(r.waitEvents(t, 3).Events)); diff != "" {
		t.Errorf("the event log after a good create beside the refused ones (-want +got):\n%s", diff)
	}
}

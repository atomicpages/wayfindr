package daemon_test

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// recordingAS is a fake authorization server in front of a fake MCP
// upstream, whose authorized requests are recorded in seen: where linear's
// access token is read from.
func recordingAS(t *testing.T, seen *headerLog) *fakeas.Server {
	t.Helper()

	proxy := reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)

	return fakeas.Start(t, fakeas.WithResourceHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.record(r)
		proxy.ServeHTTP(w, r)
	})))
}

// secretEventConfig is a config with the dead connector the token tests
// name and an OAuth connector, linear, in front of the fake authorization
// server as; events is its [events] table.
func secretEventConfig(t *testing.T, as *fakeas.Server, events map[string]any) map[string]any {
	t.Helper()

	cfg := tokenEventConfig(t)
	cfg["events"] = events
	cfg["connectors"].(map[string]any)["linear"] = map[string]any{"url": as.ResourceURL, "auth": map[string]any{"type": "oauth"}}

	return cfg
}

// secretsExercise drives one of every event of this source through the
// daemon: a secret set and deleted, a scoped token created and revoked, and
// linear's credential stored by an auth flow and revoked. It returns the
// values that must never be recorded: the token's value and its digest, the
// secret's value, and the access token the authorization server gave linear
// with the secret of the client Wayfindr registered there.
func secretsExercise(t *testing.T, r running, as *fakeas.Server, seen *headerLog) (values map[string]string) {
	t.Helper()

	base := "http://" + r.addr

	putSecret(t, r.client, base, "tok", "s3cr3t-value-7f3a")

	created, err := r.admin().CreateToken(t.Context(), admin.TokenSpec{Name: "nightly", Connectors: []string{"files"}})

	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	if _, err := r.admin().RevokeToken(t.Context(), "nightly"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	if err := r.admin().DeleteSecret(t.Context(), "tok"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}

	authorizeLinear(t, r)

	if _, err := r.admin().Revoke(t.Context(), "linear"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	bearers := seen.since(0)

	if len(bearers) == 0 || !strings.HasPrefix(bearers[0], "Bearer ") || len(as.Clients()) != 1 {
		t.Fatalf("the upstream saw %d requests and the authorization server registered %d clients; want the flow's token and client", len(bearers), len(as.Clients()))
	}

	digest := clienttoken.Digest(created.Token)

	return map[string]string{
		"token value":   created.Token,
		"token digest":  hex.EncodeToString(digest[:]),
		"secret value":  "s3cr3t-value-7f3a",
		"access token":  strings.TrimPrefix(bearers[0], "Bearer "),
		"client secret": as.Clients()[0].Secret,
		"default token": r.client.Transport.(bearer).token,
	}
}

// wantUnrecorded fails the test if any of values, each a secret a record
// must never hold, appears in where, which names what was searched.
func wantUnrecorded(t *testing.T, where string, records []any, values map[string]string) {
	t.Helper()

	var text strings.Builder

	for _, record := range records {
		b, err := json.Marshal(record)

		if err != nil {
			t.Fatalf("marshal a record of %s: %v", where, err)
		}

		text.Write(b)
	}

	for name, value := range values {
		if value != "" && strings.Contains(text.String(), value) {
			t.Errorf("%s holds the %s", where, name)
		}
	}
}

// TestEventsHoldNoTokenValueSecretValueOrCredential: with a secret set and
// a token created, then every other change of these sources made, no event
// as the admin API lists it, no event row as the store holds it, and no
// line the daemon logged holds the token's value or digest, the secret's
// value, linear's access token, the client secret the authorization
// server registered, or the default client token.
func TestEventsHoldNoTokenValueSecretValueOrCredential(t *testing.T) {
	var seen headerLog
	as := recordingAS(t, &seen)
	h := newHost(t)
	logs := &syncBuffer{}
	opts := h.options(t)
	// Debug, so every line the daemon can write is captured.
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
	r := serve(t, h, opts, secretEventConfig(t, as, nil))
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))

	values := secretsExercise(t, r, as, &seen)

	deadline := time.Now().Add(15 * time.Second)

	for len(r.events(t).Events) < 7 {
		if time.Now().After(deadline) {
			t.Fatalf("the event log never listed the 7 events of the exercise; last: %+v", r.events(t).Events)
		}

		time.Sleep(10 * time.Millisecond)
	}

	events := r.events(t).Events
	lines := eventLines(events)
	slices.Sort(lines)

	if diff := cmp.Diff([]string{
		"echo:tool_added", "linear:credential_revoked", "linear:credential_stored",
		"nightly:token_created", "nightly:token_revoked", "tok:secret_deleted", "tok:secret_set",
	}, lines); diff != "" {
		t.Errorf("the event log after the exercise (-want +got):\n%s", diff)
	}

	records := make([]any, 0, len(events))

	for _, e := range events {
		records = append(records, e)
	}

	wantUnrecorded(t, "an event as the admin API lists it", records, values)

	st, user := openStored(t, h)

	defer func() { _ = st.Close() }()

	rows, err := st.ListEvents(t.Context(), store.EventFilter{UserID: user, Limit: admin.MaxCallsLimit})

	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}

	records = records[:0]

	for _, row := range rows {
		records = append(records, row)
	}

	wantUnrecorded(t, "an event row as the store holds it", records, values)
	wantUnrecorded(t, "a line the daemon logged", []any{logs.String()}, values)

	r.stop()
}

// TestEventsOffRecordsNoTokenSecretOrCredentialEvent (ADR 0027,
// Retention): with events.retention "0s" the same changes are made and
// the same things work, and none is recorded.
func TestEventsOffRecordsNoTokenSecretOrCredentialEvent(t *testing.T) {
	var seen headerLog
	as := recordingAS(t, &seen)
	h := newHost(t)
	r := serve(t, h, h.options(t), secretEventConfig(t, as, map[string]any{"retention": "0s"}))
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))

	secretsExercise(t, r, as, &seen)

	// The off switch queues nothing, so there is nothing to wait for; a
	// broken one would have its events stored well within this time.
	for range 20 {
		if got := r.events(t); got.Retention != "0s" || len(got.Events) != 0 {
			t.Fatalf("the event log with events.retention 0s = %+v, want retention 0s and no event", got)
		}

		time.Sleep(50 * time.Millisecond)
	}

	if s := getStatus(t, r.client, "http://"+r.addr); len(s.Connectors) != 2 {
		t.Errorf("the status lists %d connectors, want 2", len(s.Connectors))
	}

	r.stop()
}

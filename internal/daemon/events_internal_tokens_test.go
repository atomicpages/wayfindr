package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

// The OAuth grant's token events, at the token service's own seam
// (oauthserver.Grants), since only the authorization server drives a
// grant's creation through the daemon. The service is grants_test.go's
// grantHost, built as New builds it, with the writer of
// events_internal_test.go under it.

// recordingGrantHost is a token service whose events are stored, as they
// are queued, in a store of their own.
func recordingGrantHost(t *testing.T) (*grantHost, *eventLog) {
	t.Helper()

	h := newGrantHost(t)
	st, user := testStore(t)
	l, _ := eventLogOver(t, st, user, time.Hour)
	h.tokens.events = l

	t.Cleanup(runUntil(l))

	return h, l
}

// waitForGrantEvents waits until the log under l holds n events and
// returns them as the test compares them: by subject, without the ids and
// instants the store and the clock give.
func waitForGrantEvents(t *testing.T, l *eventLog, n int) []store.Event {
	t.Helper()

	waitFor(t, "the writer to store the events", func() bool { return storedCount(t, l.store, l.userID) == n })

	return asQueued(storedEvents(t, l.store, l.userID))
}

// kindSubjects is each event's kind and subject, in the order given.
func kindSubjects(events []store.Event) []string {
	lines := make([]string, 0, len(events))

	for _, e := range events {
		lines = append(lines, string(e.Kind)+":"+e.Subject)
	}

	return lines
}

// TestEventsAGrantIsOneTokenCreatedAndItsRevokeOneTokenRevoked (ADR 0027):
// creating an OAuth grant writes one token_created naming it, with kind
// grant, its connectors, and its creation time; issuing and rotating its
// tokens write none; and revoking it, by either of the service's two
// revokes, writes one token_revoked whose Subject and Detail equal the
// creation's. A name neither table has is an error and makes none.
func TestEventsAGrantIsOneTokenCreatedAndItsRevokeOneTokenRevoked(t *testing.T) {
	h, l := recordingGrantHost(t)
	created := h.grant("chatgpt")

	events := waitForGrantEvents(t, l, 1)
	e := events[0]

	if e.Kind != store.EventTokenCreated || e.Subject != "chatgpt" || e.Connector != "" {
		t.Fatalf("the event = %+v, want a token_created of chatgpt that is no connector's", e)
	}

	var d struct {
		Kind       string    `json:"kind"`
		Connectors []string  `json:"connectors"`
		Created    time.Time `json:"created"`
	}

	if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
		t.Fatalf("detail %s: %v", e.Detail, err)
	}

	if d.Kind != "grant" || !cmp.Equal(d.Connectors, []string{"github", "linear"}) || !d.Created.Equal(created) {
		t.Errorf("detail = %s, want kind grant, connectors [github linear], created %v", e.Detail, created)
	}

	// Issuing and rotating the grant's tokens are no token event.
	first := h.issue("chatgpt", created)
	next := h.pair("chatgpt")

	if err := h.tokens.RotateGrantTokens(t.Context(), first.refresh.Digest, next.access, next.refresh); err != nil {
		t.Fatalf("RotateGrantTokens: %v", err)
	}

	if diff := cmp.Diff([]string{"token_created:chatgpt"}, kindSubjects(waitForGrantEvents(t, l, 1))); diff != "" {
		t.Errorf("the events after issuing and rotating a grant's tokens (-want +got):\n%s", diff)
	}

	// The revoke the authorization server uses, then the admin API's, on
	// a grant of another name.
	if err := h.tokens.RevokeGrant(t.Context(), "chatgpt"); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}

	h.grant("claude")

	if err := h.tokens.Revoke(t.Context(), "claude"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if err := h.tokens.Revoke(t.Context(), "nobody"); err == nil {
		t.Error("Revoke of an unknown name = nil, want an error")
	}

	events = waitForGrantEvents(t, l, 4)

	if diff := cmp.Diff([]string{
		"token_revoked:chatgpt", "token_created:chatgpt", "token_revoked:claude", "token_created:claude",
	}, kindSubjects(events)); diff != "" {
		t.Fatalf("the events after the revokes (-want +got):\n%s", diff)
	}

	// Within a subject the store lists newest first: the revoke, then the
	// creation, whose subject and detail it repeats.
	for i := 0; i < len(events); i += 2 {
		revoked, creation := events[i], events[i+1]

		if revoked.Kind != store.EventTokenRevoked || creation.Kind != store.EventTokenCreated {
			t.Fatalf("the events of %s = %s, want its revoke then its creation", revoked.Subject, kindSubjects(events[i:i+2]))
		}

		if revoked.Detail != creation.Detail {
			t.Errorf("the revoke of %s = %s, want its creation's detail %s", creation.Subject, revoked.Detail, creation.Detail)
		}
	}
}

// TestEventsATokenServiceWithoutTheLogRecordsNothing: a service built
// without an event log, as grants_test.go's are, still creates and
// revokes, and nothing is recorded.
func TestEventsATokenServiceWithoutTheLogRecordsNothing(t *testing.T) {
	h := newGrantHost(t)
	h.grant("chatgpt")

	if _, _, err := h.tokens.Create(t.Context(), "ci", []string{"github"}, false, nil); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := h.tokens.Revoke(t.Context(), "ci"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if err := h.tokens.RevokeGrant(t.Context(), "chatgpt"); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
}

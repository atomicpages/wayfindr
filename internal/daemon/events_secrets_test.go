package daemon_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
)

// The secret events as the daemon writes them (ADR 0027, Secrets): one
// secret_set for every secret it stores, through the admin API or the
// console's add-connector path, and one secret_deleted for every one it
// deletes, each naming the secret and nothing else.

// TestEventsASecretSetIsOneSecretSetAndADeleteOneSecretDeleted: setting a
// secret through the admin API writes one secret_set naming it, with no
// detail; setting it again is another, since it replaces the value; and
// deleting it is one secret_deleted. Deleting a name with no secret is
// refused and writes nothing.
func TestEventsASecretSetIsOneSecretSetAndADeleteOneSecretDeleted(t *testing.T) {
	h := newHost(t)
	r := serve(t, h, h.options(t), tokenEventConfig(t))
	c := r.admin()

	putSecret(t, r.client, "http://"+r.addr, "tok", "s3cr3t-value-7f3a")

	got := r.waitEvents(t, 1)

	if len(got.Events) != 1 || got.Events[0].Kind != "secret_set" || got.Events[0].Subject != "tok" ||
		got.Events[0].Connector != "" || len(got.Events[0].Detail) != 0 {
		t.Fatalf("the event log after a secret is set = %+v, want one secret_set of tok with no detail", got.Events)
	}

	putSecret(t, r.client, "http://"+r.addr, "tok", "replaced-9c1d")

	if diff := cmp.Diff([]string{"tok:secret_set", "tok:secret_set"}, eventLines(r.waitEvents(t, 2).Events)); diff != "" {
		t.Errorf("the event log after the secret is set again (-want +got):\n%s", diff)
	}

	if err := c.DeleteSecret(t.Context(), "tok"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}

	if diff := cmp.Diff([]string{"tok:secret_deleted", "tok:secret_set", "tok:secret_set"}, eventLines(r.waitEvents(t, 3).Events)); diff != "" {
		t.Errorf("the event log after the secret is deleted (-want +got):\n%s", diff)
	}

	if err := c.DeleteSecret(t.Context(), "tok"); statusOf(err) != http.StatusNotFound {
		t.Errorf("DeleteSecret of a name with no secret = %v, want 404", err)
	}

	if n := len(r.waitEvents(t, 3).Events); n != 3 {
		t.Errorf("the event log after a refused delete = %d events, want the same 3", n)
	}
}

// TestEventsAFailedSecretWriteWritesNone: a set the store refuses is a 500
// and writes no event, and neither is a set the API refuses before the
// store, by an invalid name; the next good set is the one event.
func TestEventsAFailedSecretWriteWritesNone(t *testing.T) {
	h := newHost(t)
	r := serve(t, h, h.options(t), tokenEventConfig(t))
	c := r.admin()

	// The store refuses every new secret row, as one whose disk is full does.
	execSQL(t, h, `CREATE TRIGGER refuse_secrets BEFORE INSERT ON secrets
		BEGIN SELECT RAISE(ABORT, 'secrets refused'); END`)

	if _, err := c.PutSecret(t.Context(), "tok", "v"); statusOf(err) != http.StatusInternalServerError {
		t.Errorf("PutSecret on a store that refuses it = %v, want 500", err)
	}

	if _, err := c.PutSecret(t.Context(), "Not A Name", "v"); statusOf(err) != http.StatusBadRequest {
		t.Errorf("PutSecret of an invalid name = %v, want 400", err)
	}

	execSQL(t, h, "DROP TRIGGER refuse_secrets")

	if _, err := c.PutSecret(t.Context(), "tok", "v"); err != nil {
		t.Fatalf("PutSecret once the store answers: %v", err)
	}

	if diff := cmp.Diff([]string{"tok:secret_set"}, eventLines(r.waitEvents(t, 1).Events)); diff != "" {
		t.Errorf("the event log after the failed sets and the good one (-want +got):\n%s", diff)
	}
}

// TestEventsTheConsolesAddConnectorWritesOneSecretSetPerSecret: adding a
// connector with a secret header through the admin API, the console's
// path, stores the secret and writes one secret_set naming it, and nothing
// else: the connector's own event is a connector's, not a secret's.
func TestEventsTheConsolesAddConnectorWritesOneSecretSetPerSecret(t *testing.T) {
	h := newHost(t)
	c := addingDaemon(t, h)

	// Nothing listens on the URL, so the add's connect is refused at once
	// and no connection outlives the test; the secrets are stored before.
	added, err := c.AddConnector(t.Context(), admin.ConnectorSpec{
		Name: "remote", URL: "http://127.0.0.1:1/mcp", Auth: admin.AuthNone,
		SecretHeaders: map[string]string{"X-Api-Key": "s3cr3t-value-7f3a"},
	})

	if err != nil {
		t.Fatalf("AddConnector: %v", err)
	}

	if len(added.Secrets) != 1 || added.Secrets[0] != "remote_x-api-key" {
		t.Fatalf("the add stored secrets %v, want [remote_x-api-key]", added.Secrets)
	}

	var got admin.Events

	for range 100 {
		if got, err = c.Events(t.Context(), admin.EventsQuery{Kinds: []string{"secret_set", "secret_deleted"}}); err != nil {
			t.Fatalf("Events: %v", err)
		}

		if len(got.Events) == 1 {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	if len(got.Events) != 1 || got.Events[0].Kind != "secret_set" || got.Events[0].Subject != "remote_x-api-key" || len(got.Events[0].Detail) != 0 {
		t.Fatalf("the secret events after the add = %+v, want one secret_set of remote_x-api-key with no detail", got.Events)
	}
}

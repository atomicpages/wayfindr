package daemon

import (
	"context"

	"github.com/atomicpages/wayfindr/internal/store"
)

// The secret events (ADR 0027, Secrets): a secret stored is one
// secret_set, and one deleted is one secret_deleted, each naming the
// secret and nothing else, since its value never leaves the sealed row.
// Every write in the repository goes through the admin API's PutSecret and
// DeleteSecret or the console's add-connector path, and daemon.New records
// at those three seams, after the write succeeded. Setting a secret that
// already had a value is still one secret_set, since it replaces the value.

// secretEventOf is the secret event of kind, EventSecretSet or
// EventSecretDeleted, for the secret called name, with no detail. At and
// UserID are left for the writer.
func secretEventOf(kind store.EventKind, name string) store.Event {
	return store.Event{Kind: kind, Subject: name}
}

// recordingSecretPut is put, the resolver's, followed by one secret_set
// once the secret is stored: the one path of both seams that store a
// secret, the admin API's PutSecret and the console's add-connector path.
// A put that failed records nothing.
func recordingSecretPut(put func(ctx context.Context, name, value string) error, events *eventLog) func(ctx context.Context, name, value string) error {
	return func(ctx context.Context, name, value string) error {
		if err := put(ctx, name, value); err != nil {
			return err
		}

		events.Record(secretEventOf(store.EventSecretSet, name))

		return nil
	}
}

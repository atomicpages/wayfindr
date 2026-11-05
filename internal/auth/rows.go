package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/atomicpages/wayfindr/internal/store"
)

// credentialRows serializes every write of credentials rows, so writers of
// different fields never overwrite each other: a refresh's token, a
// step-up's requested_scopes, and a registration's DCR client.
// A [Broker] owns one and shares it with the [Registrar]s it runs
// (wayfindr-zgp.10).
type credentialRows struct {
	store store.Store
	// mu is held across each read-modify-write.
	mu sync.Mutex
}

// update reads the connector's row, or starts a new one if there is none,
// applies fn, and writes the row back, all under mu.
func (r *credentialRows) update(ctx context.Context, userID, connector string, fn func(*store.Credential)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cred, err := r.store.GetCredential(ctx, userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		cred = store.Credential{UserID: userID, Connector: connector}
	case err != nil:
		return fmt.Errorf("read credential: %w", err)
	}
	fn(&cred)
	if err := r.store.PutCredential(ctx, cred); err != nil {
		return fmt.Errorf("store credential: %w", err)
	}
	return nil
}

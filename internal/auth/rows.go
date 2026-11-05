package auth

import (
	"context"
	"errors"
	"sync"

	"github.com/atomicpages/wayfindr/internal/store"
)

// credentialRows serializes every write of credentials rows, so writers of
// different fields never overwrite each other: a refresh's token, a
// step-up's requested_scopes, a registration's DCR client, and a revoke's
// delete. A [Broker] owns one and shares it with the [Registrar]s it runs
// (wayfindr-zgp.10). The broker also cancels auth flows under it, so a
// flow's token is either stored before a revoke or never.
type credentialRows struct {
	store store.Store
	// mu is held across each read-modify-write and each delete.
	mu sync.Mutex
}

// update reads the connector's row, or starts a new one if there is none,
// applies fn, and writes the row back, all under mu. A non-nil check runs
// first, under mu: if it returns an error, nothing is read or written and
// that error is returned as it is. Store failures are [CaseStore] errors.
func (r *credentialRows) update(ctx context.Context, userID, connector string, check func() error, fn func(*store.Credential)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	cred, err := r.store.GetCredential(ctx, userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		cred = store.Credential{UserID: userID, Connector: connector}
	case err != nil:
		return fail(CaseStore, connector, "read credential", err)
	}
	fn(&cred)
	if err := r.store.PutCredential(ctx, cred); err != nil {
		return fail(CaseStore, connector, "store credential", err)
	}
	return nil
}

// delete runs before, then removes the connector's row, both under mu, and
// reports whether there was a row. Store failures are [CaseStore] errors.
func (r *credentialRows) delete(ctx context.Context, userID, connector string, before func()) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	before()
	_, err := r.store.GetCredential(ctx, userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fail(CaseStore, connector, "read credential", err)
	}
	if err := r.store.DeleteCredential(ctx, userID, connector); err != nil {
		return false, fail(CaseStore, connector, "delete credential", err)
	}
	return true, nil
}

// locked runs f under mu.
func (r *credentialRows) locked(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

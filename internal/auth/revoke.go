package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// Revoke forgets the connector's credential (design §7.3): it cancels the
// connector's pending auth flows and deletes its credentials row, both
// under the row lock, so a flow's callback either stored its token before
// (and the delete removes it) or stores nothing. It then reports the
// change (OnCredentialChanged), which puts a configured connector in
// needs_auth. It reports false, and changes nothing else, when there was
// no credential.
//
// The whole row goes, the DCR client with the token: the user asked
// Wayfindr to forget the connector's authorization, a row left with only a
// client would still be listed as an orphaned credential, and the next
// auth flow registers a new client. Nothing is sent to the authorization
// server (no RFC 7009 revocation in v1). The connector need not be in the
// config: an orphaned credential is revoked the same way.
//
// Errors are [*Error]s of [CaseStore].
func (b *Broker) Revoke(ctx context.Context, connector string) (bool, error) {
	found, err := b.rows.delete(ctx, b.userID, connector, func() {
		b.cancelFlowsLocked(connector, "the connector's credential was revoked")
	})
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	b.log.Info().Str("connector", connector).Msg("oauth credential revoked")
	b.credentialChanged(connector)
	return true, nil
}

// CancelFlows ends the connector's pending auth flows as failed with
// [CaseFlowCancelled], so a late callback exchanges no code and stores no
// token. The daemon calls it for a connector whose url changed, since the
// flow's token would be bound to the old url, and for one removed from the
// config. It runs under the row lock, so a callback storing its token now
// either finishes first or stores nothing.
func (b *Broker) CancelFlows(connector string) {
	b.rows.locked(func() {
		b.cancelFlowsLocked(connector, "the connector's url changed or it was removed from the config")
	})
}

// cancelFlowsLocked is CancelFlows; the caller holds the row lock.
func (b *Broker) cancelFlowsLocked(connector, detail string) {
	if n := b.flows.cancel(connector, b.fail(CaseFlowCancelled, connector, detail, "", nil)); n > 0 {
		b.log.Info().Str("connector", connector).Int("flows", n).Msg("oauth flows cancelled")
	}
}

// TokenExpiry returns when the connector's stored access token expires,
// for the status. It is zero when there is no token, when the server sent
// no expires_in, and when the token cannot be opened (the connector's own
// state then says so). It opens the token column only, and nothing of it
// but the expiry leaves the broker. Errors are [*Error]s of [CaseStore].
func (b *Broker) TokenExpiry(ctx context.Context, connector string) (time.Time, error) {
	cred, err := b.store.GetCredential(ctx, b.userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, b.fail(CaseStore, connector, "read credential", "", err)
	case len(cred.Token) == 0:
		return time.Time{}, nil
	}
	plain, err := b.sealer.Open(cred.Token, tokenAAD(b.userID, connector))
	if err != nil {
		return time.Time{}, nil
	}
	var tok struct {
		Expiry time.Time `json:"expiry"`
	}
	if err := json.Unmarshal(plain, &tok); err != nil {
		return time.Time{}, nil
	}
	return tok.Expiry, nil
}

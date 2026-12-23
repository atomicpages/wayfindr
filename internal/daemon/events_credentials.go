package daemon

import (
	"github.com/atomicpages/wayfindr/internal/auth"
	"github.com/atomicpages/wayfindr/internal/store"
)

// The credential events (ADR 0027, Credentials): the broker reports each
// change of a connector's credential other than a refresh through
// OnCredentialChanged, and each report is one event. A token an auth flow
// stored is one credential_stored, and a credential revoked, as
// `wayfindr auth logout` does, is one credential_revoked. A refresh renews
// the same grant and is no event, so the broker does not report it. The
// event is the connector's own, in its Connector and Subject columns.

// credentialDetail is the detail of a credential event: the kind of grant
// the credential came from, a config.Grant word as the connector's [auth]
// table spells it, "authorization_code", "device_code",
// "client_credentials", or "jwt_bearer". It is left off whole when auth
// could not know the grant, which a revoked credential's row never
// records: an absent detail says not recorded, where an empty value would
// say recorded and empty.
type credentialDetail struct {
	Grant string `json:"grant"`
}

// credentialEvent is the event of one change the broker reported.
func credentialEvent(c auth.CredentialChange) store.Event {
	kind := store.EventKind("")

	switch c.Operation {
	case auth.CredentialStored:
		kind = store.EventCredentialStored
	case auth.CredentialRevoked:
		kind = store.EventCredentialRevoked
	}

	e := store.Event{Kind: kind, Connector: c.Connector, Subject: c.Connector}

	if c.Grant != "" {
		e.Detail = eventDetail(credentialDetail{Grant: c.Grant})
	}

	return e
}

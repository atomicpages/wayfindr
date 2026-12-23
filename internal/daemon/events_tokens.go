package daemon

import (
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// The token events (ADR 0027, Tokens and grants): one per change a
// clientTokens write commits, and none for a write that failed or changed
// nothing. A scoped client token, a remote one, and an OAuth grant are
// created and revoked through the one service, so each is built here the
// same way, from the row the store holds. No connector is the change of
// any of them, and the token's value and its digest never reach an event.

// How a token event's detail names what was created or revoked: the
// ADR's three words.
const (
	// tokenScoped: a client token that reaches the daemon from the local
	// machine only.
	tokenScoped = "scoped"
	// tokenRemote: a client token that may also reach /mcp through a
	// tunnel (ADR 0021).
	tokenRemote = "remote"
	// tokenGrant: an OAuth grant of Wayfindr's authorization server
	// (ADR 0022).
	tokenGrant = "grant"
)

// tokenDetail is the detail of a token event: which of the three kinds the
// client token or OAuth grant is, the connectors it allows, as the row
// stores them, and when it was created. A name can be used again once its
// token is revoked, and the creation instant tells the two apart, at the
// store's precision, the millisecond. The instant is printed in UTC, so a
// creation and the revoke of the same token read alike whatever zone the
// store hands a time back in.
type tokenDetail struct {
	Kind       string   `json:"kind"`
	Connectors []string `json:"connectors"`
	Created    string   `json:"created"`
}

// clientTokenDetail is the detail of a client token row's event: scoped or
// remote as the row says.
func clientTokenDetail(t store.ClientToken) tokenDetail {
	kind := tokenScoped

	if t.Remote {
		kind = tokenRemote
	}

	return tokenDetail{Kind: kind, Connectors: connectorList(t.Connectors), Created: created(t.CreatedAt)}
}

// grantTokenDetail is the detail of an OAuth grant's event.
func grantTokenDetail(g store.OAuthGrant) tokenDetail {
	return tokenDetail{Kind: tokenGrant, Connectors: connectorList(g.Connectors), Created: created(g.CreatedAt)}
}

// created is a row's CreatedAt as the detail prints it, as encoding/json
// prints a time.Time: RFC 3339 with nanoseconds, in UTC, which the store's
// milliseconds make at most three digits.
func created(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// connectorList is connectors as the detail lists it: an array, never
// null, when the row has none.
func connectorList(connectors []string) []string {
	if connectors == nil {
		return []string{}
	}

	return connectors
}

// tokenEvent is the token event of kind, EventTokenCreated or
// EventTokenRevoked, for the client token or OAuth grant called name,
// whose detail says what it is. At and UserID are left for the writer.
func tokenEvent(kind store.EventKind, name string, d tokenDetail) store.Event {
	return store.Event{Kind: kind, Subject: name, Detail: eventDetail(d)}
}

package auth

import (
	"context"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// SeedToken stores an OAuth token for connector as the authorization code
// flow would, bound to resource, so tests can start from an authorized
// connector without the flow (wayfindr-421). Like the flow, it stores
// through storeGrant, so it fires OnCredentialChanged.
func SeedToken(ctx context.Context, b *Broker, connector, resource, access, refresh string, expiry time.Time, granted string) error {
	return b.storeGrant(ctx, connector, token{Access: access, Refresh: refresh, Type: "Bearer", Expiry: expiry}, nil,
		func(c *store.Credential) {
			c.Resource = resource
			c.GrantedScopes = granted
		})
}

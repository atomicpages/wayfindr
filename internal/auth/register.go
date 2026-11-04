package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
)

// Method says how a [Registration] was obtained (ADR 0007 registration
// order).
type Method string

// Registration methods, in the order they are tried.
const (
	// MethodConfig: client_id (and client_secret) from config.
	MethodConfig Method = "config"
	// MethodCIMD: the client_metadata_url is the client_id, because the
	// authorization server supports Client ID Metadata Documents.
	MethodCIMD Method = "cimd"
	// MethodStoredDCR: a client registered earlier through DCR, read back
	// from the credentials row.
	MethodStoredDCR Method = "stored_dcr"
	// MethodDCR: a new Dynamic Client Registration (RFC 7591).
	MethodDCR Method = "dcr"
)

// errNoRegistration is the auth_error when there is no way to obtain a
// client (ADR 0007 registration order, last step).
var errNoRegistration = fmt.Errorf("%w: no client_id is configured and the authorization server "+
	"supports neither CIMD nor dynamic client registration; register an app and set client_id", ErrAuthConfig)

// Registration is the OAuth client a connector authorizes as. It is an
// OAuth client of the upstream's authorization server, not a Wayfindr
// client.
type Registration struct {
	ClientID string
	// ClientSecret is empty for a public client. Never log it.
	ClientSecret string
	Method       Method
}

// RegisterRequest is one registration for one connector.
type RegisterRequest struct {
	// Connector is the connector name: the credentials row key, and for logs.
	Connector string
	// UserID owns the credentials row.
	UserID string
	// Auth is the connector's [auth] table, with config defaults applied.
	Auth config.Auth
	// Discovery is the outcome of [Discoverer.Discover] for the connector.
	Discovery Discovery
	// RedirectURI is the effective redirect URI: the connector's
	// redirect_uri, else the default loopback callback.
	RedirectURI string
}

// Registrar finds or obtains the OAuth client a connector authorizes as,
// in ADR 0007 order. DCR clients are sealed and stored in the connector's
// credentials row.
type Registrar struct {
	store    store.Store
	sealer   *secrets.Sealer
	resolver config.Resolver
	client   *http.Client
	log      zerolog.Logger
}

// NewRegistrar returns a Registrar that stores DCR clients in st sealed by
// sealer, resolves a config client_secret through resolver, and registers
// through client.
func NewRegistrar(st store.Store, sealer *secrets.Sealer, resolver config.Resolver, client *http.Client, log zerolog.Logger) *Registrar {
	return &Registrar{store: st, sealer: sealer, resolver: resolver, client: client, log: log}
}

// Register returns the connector's OAuth client, trying in order: the
// config client_id; CIMD, when client_metadata_url is set and the
// authorization server advertises client_id_metadata_document_supported;
// the stored DCR client, if it was registered with this issuer and
// redirect URI; and a new DCR registration, which is sealed and stored in
// place of any older one.
//
// Errors matching [ErrAuthConfig] mean the connector belongs in auth_error:
// an unresolvable client_secret, a registration the authorization server
// rejected, or no way to register at all. A transport failure is returned
// wrapped, unchanged in kind.
func (r *Registrar) Register(ctx context.Context, req RegisterRequest) (Registration, error) {
	a := req.Auth
	if a.ClientID != "" {
		secret, err := a.ClientSecret.Resolve(ctx, r.resolver)
		if err != nil {
			return Registration{}, fmt.Errorf("%w: client_secret: %w", ErrAuthConfig, err)
		}
		return Registration{ClientID: a.ClientID, ClientSecret: secret, Method: MethodConfig}, nil
	}
	d := req.Discovery
	if a.ClientMetadataURL != "" && d.Metadata != nil && d.Metadata.ClientIDMetadataDocumentSupported {
		return Registration{ClientID: a.ClientMetadataURL, Method: MethodCIMD}, nil
	}

	cred, err := r.store.GetCredential(ctx, req.UserID, req.Connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		cred = store.Credential{UserID: req.UserID, Connector: req.Connector, Resource: d.Resource}
	case err != nil:
		return Registration{}, fmt.Errorf("read stored client: %w", err)
	default:
		if reg, ok := r.storedDCR(req, cred); ok {
			return reg, nil
		}
	}
	if d.Endpoints.Registration != "" {
		return r.registerDCR(ctx, req, cred)
	}
	return Registration{}, errNoRegistration
}

// storedDCR returns the client stored in cred if it was registered with the
// request's issuer and redirect URI. A stored client that cannot be opened
// (for example after a key change) is logged and treated as absent, so a
// new one is registered in its place.
func (r *Registrar) storedDCR(req RegisterRequest, cred store.Credential) (Registration, bool) {
	if cred.DCRClientID == "" || len(cred.DCRClient) == 0 ||
		cred.RedirectURI != req.RedirectURI || cred.Issuer != req.Discovery.Issuer {
		return Registration{}, false
	}
	reg, err := openDCRClient(r.sealer, cred)
	if err != nil {
		r.log.Warn().Str("connector", req.Connector).Err(err).Msg("stored oauth client unusable, registering a new one")
		return Registration{}, false
	}
	return reg, true
}

// openDCRClient opens the DCR client sealed in cred.
func openDCRClient(sealer *secrets.Sealer, cred store.Credential) (Registration, error) {
	plain, err := sealer.Open(cred.DCRClient, dcrClientAAD(cred.UserID, cred.Connector))
	if err != nil {
		return Registration{}, fmt.Errorf("open stored oauth client: %w", err)
	}
	var resp oauthex.ClientRegistrationResponse
	if err := json.Unmarshal(plain, &resp); err != nil || resp.ClientID != cred.DCRClientID {
		return Registration{}, errors.New("stored oauth client is malformed")
	}
	return Registration{ClientID: resp.ClientID, ClientSecret: resp.ClientSecret, Method: MethodStoredDCR}, nil
}

// registerDCR registers a new client with the effective redirect URI, then
// seals the registration response into cred and stores it. The rest of
// cred, including its resource binding, is left as it was.
func (r *Registrar) registerDCR(ctx context.Context, req RegisterRequest, cred store.Credential) (Registration, error) {
	d := req.Discovery
	resp, err := oauthex.RegisterClient(ctx, d.Endpoints.Registration, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:  []string{req.RedirectURI},
		GrantTypes:    []string{"authorization_code", "refresh_token"},
		ResponseTypes: []string{"code"},
		ClientName:    "Wayfindr",
	}, r.client)
	if err != nil {
		return Registration{}, registrationError(d, err)
	}
	doc, err := json.Marshal(resp)
	if err != nil {
		return Registration{}, fmt.Errorf("encode registered client: %w", err)
	}
	cred.Issuer = d.Issuer
	cred.RedirectURI = req.RedirectURI
	cred.DCRClientID = resp.ClientID
	cred.DCRClient = r.sealer.Seal(doc, dcrClientAAD(req.UserID, req.Connector))
	if err := r.store.PutCredential(ctx, cred); err != nil {
		return Registration{}, fmt.Errorf("store registered client: %w", err)
	}
	r.log.Info().Str("connector", req.Connector).Str("issuer", redact.URL(d.Issuer)).
		Str("method", string(MethodDCR)).Msg("oauth client registered")
	return Registration{ClientID: resp.ClientID, ClientSecret: resp.ClientSecret, Method: MethodDCR}, nil
}

// registrationError classifies a failed DCR. A rejection (RFC 7591 §3.2.2)
// needs the user to act, and so does a missing endpoint that was only
// guessed (the 2025-03-26 legacy /register). Anything else is returned
// wrapped, so a transport failure still reads as unreachable.
func registrationError(d Discovery, err error) error {
	endpoint := redact.URL(d.Endpoints.Registration)
	var rejected *oauthex.ClientRegistrationError
	switch {
	case errors.As(err, &rejected):
		return fmt.Errorf("%w: dynamic client registration at %s was rejected (%s); register an app and set client_id",
			ErrAuthConfig, endpoint, rejected.ErrorCode)
	case !transportErr(err) && d.Source == SourceLegacyDefaults:
		return errNoRegistration
	}
	return fmt.Errorf("register client at %s: %w", endpoint, err)
}

// dcrClientAAD binds a sealed DCR client to its credentials row and column
// (design §7.1).
func dcrClientAAD(userID, connector string) []byte {
	return secrets.AAD("credentials", userID, connector, "dcr_client")
}

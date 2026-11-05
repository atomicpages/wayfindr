package auth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/rs/zerolog"
	"golang.org/x/sync/singleflight"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
)

// refreshWindow is how close to expiry a token is refreshed before use
// (ADR 0004).
const refreshWindow = 60 * time.Second

// refreshTimeout bounds one refresh. The refresh runs detached from the
// caller's context, because a refresh cancelled after the authorization
// server rotated the refresh token, but before the new one is stored, would
// lose the credential.
const refreshTimeout = 30 * time.Second

// BrokerOptions configures a [Broker].
type BrokerOptions struct {
	// Store holds credentials and cached metadata.
	Store store.Store
	// Sealer seals tokens and opens DCR clients.
	Sealer *secrets.Sealer
	// Resolver resolves connector URLs and config client secrets.
	Resolver config.Resolver
	// Client sends token and metadata requests. Nil means
	// http.DefaultClient.
	Client *http.Client
	// Logger receives refresh outcomes. Tokens are never logged.
	Logger zerolog.Logger
	// UserID owns the credentials (the single local user).
	UserID string
	// Listen is the daemon's listen address, for the auth link in
	// a needs_auth [*Error]. Empty means config.DefaultListen.
	Listen string
	// Now is the clock token expiry is judged by. Nil means time.Now.
	Now func() time.Time

	// OnCredentialChanged is called after a connector's credential changed:
	// a token from a new grant was stored (storeGrant), or the credential
	// was deleted. A refresh renews the same grant and does not call it.
	// The daemon wires it to upstream.Manager.CredentialChanged, which
	// reconnects the connector; it must return quickly, because it runs on
	// the goroutine that stored the credential (the browser's callback
	// request, for the auth flow). Optional.
	OnCredentialChanged func(connector string)
}

// Broker is the OAuth broker (design §7.3). Its Transport authorizes
// upstream requests with the connector's stored token, refreshing lazily
// and single-flight per credential (ADR 0004).
type Broker struct {
	store    store.Store
	sealer   *secrets.Sealer
	resolver config.Resolver
	client   *http.Client
	log      zerolog.Logger
	userID   string
	listen   string
	now      func() time.Time
	discover *Discoverer
	// inspectors read every token response (see [Broker.postToken]).
	inspectors Inspectors
	// onCredentialChanged is BrokerOptions.OnCredentialChanged; nil-able.
	onCredentialChanged func(connector string)

	flights singleflight.Group
	// registrations single-flights client registration per connector, so
	// concurrent auth flows never each register a DCR client.
	registrations singleflight.Group
	// flows are the auth flows waiting for, or done with, their callback.
	flows *flowTable
	// rows serializes every write of credentials rows, so a refresh, a
	// step-up, and a registration never overwrite each other's fields. The
	// Registrars the broker runs share it.
	rows *credentialRows
}

// NewBroker returns a Broker configured by o.
func NewBroker(o BrokerOptions) *Broker {
	b := &Broker{
		store:      o.Store,
		sealer:     o.Sealer,
		resolver:   o.Resolver,
		client:     o.Client,
		log:        o.Logger,
		userID:     o.UserID,
		listen:     o.Listen,
		now:        o.Now,
		inspectors: defaultInspectors(),
		flows:      newFlowTable(),
		rows:       &credentialRows{store: o.Store},

		onCredentialChanged: o.OnCredentialChanged,
	}
	if b.client == nil {
		b.client = http.DefaultClient
	}
	if b.listen == "" {
		b.listen = config.DefaultListen
	}
	if b.now == nil {
		b.now = time.Now
	}
	b.discover = NewDiscoverer(b.store, b.client, b.log)
	b.discover.now = b.now
	return b
}

// Transport wraps next with the OAuth credential of c, the config the
// connector is being dialed with. It returns next itself for a connector
// that doesn't use OAuth, which matches upstream.Options.AuthTransport.
//
// The broker keeps no copy of the config: upstream calls Transport on every
// connect, and a config change rebuilds the connection, so c is never stale
// and a new OAuth connector's first connect is already authorized.
func (b *Broker) Transport(c config.Connector, next http.RoundTripper) http.RoundTripper {
	if !c.UsesOAuth() {
		return next
	}
	return &roundTripper{b: b, conn: c, next: next}
}

// token is the sealed content of credentials.token.
type token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Type    string    `json:"type,omitempty"`
	Expiry  time.Time `json:"expiry,omitzero"` // zero when the server sent no expires_in
}

// tokenAAD binds a sealed token to its credentials row and column (design
// §7.1).
func tokenAAD(userID, connector string) []byte {
	return secrets.AAD("credentials", userID, connector, "token")
}

// expiring reports whether tok must be refreshed before use.
func (b *Broker) expiring(tok token) bool {
	return !tok.Expiry.IsZero() && b.now().Add(refreshWindow).After(tok.Expiry)
}

func (b *Broker) authURL(connector string) string {
	return "http://" + b.listen + "/auth/" + url.PathEscape(connector)
}

// fail returns an [*Error] about connector as the error the seam returns.
// A needs_auth one carries the auth link.
func (b *Broker) fail(c Case, connector, detail, providerCode string, cause error) error {
	e := newError(c, connector, detail, cause)
	e.ProviderCode = providerCode
	if e.Kind == KindNeedsAuth {
		e.Link = b.authURL(connector)
	}
	return e.seam()
}

// loadToken reads and opens the connector's token. A missing credential,
// a missing or unreadable token, or a token bound to another resource is a
// needs_auth error: the stale token is never sent to a new URL.
func (b *Broker) loadToken(ctx context.Context, connector, resource string) (store.Credential, token, error) {
	cred, err := b.store.GetCredential(ctx, b.userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return cred, token{}, b.fail(CaseNoCredential, connector, "no credential stored", "", nil)
	case err != nil:
		return cred, token{}, b.fail(CaseStore, connector, "read credential", "", err)
	case len(cred.Token) == 0:
		return cred, token{}, b.fail(CaseNoCredential, connector, "no token stored", "", nil)
	case cred.Resource != resource:
		return cred, token{}, b.fail(CaseURLChanged, connector, "the token is bound to another connector url", "", nil)
	}
	plain, err := b.sealer.Open(cred.Token, tokenAAD(b.userID, connector))
	if err != nil {
		return cred, token{}, b.fail(CaseCredentialUnreadable, connector, "open stored token", "", err)
	}
	var tok token
	if err := json.Unmarshal(plain, &tok); err != nil || tok.Access == "" {
		return cred, token{}, b.fail(CaseCredentialUnreadable, connector, "the stored token is malformed", "", nil)
	}
	return cred, tok, nil
}

// putToken seals tok into the connector's credentials row, creating the row
// if needed, and applies update to the other fields, under the row lock.
func (b *Broker) putToken(ctx context.Context, connector string, tok token, update func(*store.Credential)) error {
	return b.writeToken(ctx, connector, tok, nil, update)
}

// writeToken is putToken, unless check (see credentialRows.update) refuses
// under the row lock.
func (b *Broker) writeToken(ctx context.Context, connector string, tok token, check func() error, update func(*store.Credential)) error {
	doc, err := json.Marshal(tok)
	if err != nil {
		return b.fail(CaseStore, connector, "encode token", "", err)
	}
	return b.rows.update(ctx, b.userID, connector, check, func(c *store.Credential) {
		c.Token = b.sealer.Seal(doc, tokenAAD(b.userID, connector))
		if update != nil {
			update(c)
		}
	})
}

// storeGrant stores tok, a token from a new grant, as putToken does, then
// reports the changed credential (credentialChanged). Every path that
// stores a token the connector didn't have goes through it: the auth
// flow's completion (wayfindr-421) stores the exchanged code's token here,
// with a check that its flow was not cancelled meanwhile. A refresh renews
// the same grant, and uses putToken.
func (b *Broker) storeGrant(ctx context.Context, connector string, tok token, check func() error, update func(*store.Credential)) error {
	if err := b.writeToken(ctx, connector, tok, check, update); err != nil {
		return err
	}
	b.credentialChanged(connector)
	return nil
}

// credentialChanged calls OnCredentialChanged for connector, if set. It
// follows every change of a connector's credential other than a refresh:
// storeGrant calls it, and so does Revoke, once the row is gone.
func (b *Broker) credentialChanged(connector string) {
	if b.onCredentialChanged != nil {
		b.onCredentialChanged(connector)
	}
}

// updateCredential is a read-modify-write of the connector's credentials
// row under the row lock it shares with its Registrars.
func (b *Broker) updateCredential(ctx context.Context, connector string, update func(*store.Credential)) error {
	return b.rows.update(ctx, b.userID, connector, nil, update)
}

// refreshRequest is one call's need for a fresher token.
type refreshRequest struct {
	conn     config.Connector
	resource string
	// seen is the access token the caller holds. A flight that finds a
	// different one stored returns it without refreshing.
	seen string
	// force refreshes even a token that is not near expiry (after a 401).
	force bool
	// challenge is the 401's WWW-Authenticate, for discovery. When set,
	// cached metadata is fetched again (design §7.3).
	challenge []string
}

// refresh returns a token fresher than req.seen, refreshing at most once
// per credential at a time: concurrent callers share the flight's result,
// and the new token is stored before any of them is released (ADR 0004).
func (b *Broker) refresh(ctx context.Context, req refreshRequest) (token, error) {
	key := b.userID + "|" + req.conn.Name
	// A forced caller that joined a lazy flight which found the token still
	// fresh gets back the token it already holds; it then needs a flight
	// of its own.
	for range 2 {
		ch := b.flights.DoChan(key, func() (any, error) {
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
			defer cancel()
			return b.refreshOnce(fctx, req)
		})
		var res singleflight.Result
		select {
		case res = <-ch:
		case <-ctx.Done():
			return token{}, ctx.Err()
		}
		if res.Err != nil {
			return token{}, res.Err
		}
		tok, _ := res.Val.(token)
		if !req.force || tok.Access != req.seen {
			return tok, nil
		}
	}
	return token{}, b.fail(CaseRefreshFailed, req.conn.Name, "a forced refresh returned the token already held", "", nil)
}

// refreshOnce is the body of a refresh flight.
func (b *Broker) refreshOnce(ctx context.Context, req refreshRequest) (token, error) {
	name := req.conn.Name
	cred, tok, err := b.loadToken(ctx, name, req.resource)
	if err != nil {
		return token{}, err
	}
	if tok.Access != req.seen || (!req.force && !b.expiring(tok)) {
		return tok, nil // another flight already refreshed it
	}
	if tok.Refresh == "" {
		return token{}, b.fail(CaseRefreshFailed, name, "the token expired and there is no refresh token", "", nil)
	}
	a := *req.conn.Auth
	disc, err := b.discover.Discover(ctx, DiscoverRequest{
		Connector: name, ResourceURL: req.resource, Auth: a,
		Challenge: req.challenge, Refetch: req.challenge != nil,
	})
	if err != nil {
		return token{}, fmt.Errorf("discover token endpoint: %w", err)
	}
	client, err := b.refreshClient(ctx, a, disc, cred)
	if err != nil {
		return token{}, err
	}
	fresh, scope, err := b.redeem(ctx, name, a, disc, client, tok.Refresh, req.resource)
	if err != nil {
		err = b.forgetRejectedDCR(ctx, name, client, err)
		ev := b.log.Warn().Str("connector", name).Str("issuer", redact.URL(disc.Issuer)).
			Str("grant_type", "refresh_token").Str("outcome", outcome(err))
		if e, ok := AsError(err); ok {
			ev = ev.Str("case", string(e.Case)).Str("provider_code", e.ProviderCode)
		}
		ev.Msg("oauth token refresh failed")
		return token{}, err
	}
	if err := b.putToken(ctx, name, fresh, func(c *store.Credential) {
		if scope != "" {
			c.GrantedScopes = scope
		}
	}); err != nil {
		return token{}, err
	}
	b.log.Info().Str("connector", name).Str("issuer", redact.URL(disc.Issuer)).
		Str("grant_type", "refresh_token").Str("outcome", "ok").Msg("oauth token refreshed")
	return fresh, nil
}

// forgetRejectedDCR handles a token endpoint that rejected the client a
// refresh or a code exchange used. A client Wayfindr registered through DCR is
// cleared from the credentials row, so the next auth flow registers a new
// one instead of reusing it forever, and the error becomes
// [CaseRegistrationExpired], which needs auth. A config or CIMD client is
// the user's to fix: err is returned as it is.
func (b *Broker) forgetRejectedDCR(ctx context.Context, connector string, client Registration, err error) error {
	e, ok := AsError(err)
	if !ok || e.Case != CaseClientRejected || (client.Method != MethodStoredDCR && client.Method != MethodDCR) {
		return err
	}
	if serr := b.updateCredential(ctx, connector, func(c *store.Credential) {
		if c.DCRClientID == client.ClientID { // not one registered since
			c.DCRClientID, c.DCRClient = "", nil
		}
	}); serr != nil {
		return serr
	}
	return b.fail(CaseRegistrationExpired, connector, e.Detail+"; the stored oauth client was forgotten", e.ProviderCode, nil)
}

// outcome names a failed refresh for logs, by its [Kind], without
// including any response body.
func outcome(err error) string {
	if e, ok := AsError(err); ok {
		return string(e.Kind)
	}
	return "error"
}

// refreshClient returns the OAuth client the stored token was issued to:
// the config client_id, the CIMD URL, or the stored DCR client. It never
// registers a new client, which could not spend the old refresh token.
func (b *Broker) refreshClient(ctx context.Context, a config.Auth, disc Discovery, cred store.Credential) (Registration, error) {
	switch {
	case a.ClientID != "":
		secret, err := a.ClientSecret.Resolve(ctx, b.resolver)
		if err != nil {
			return Registration{}, b.fail(CaseUnresolvedValue, cred.Connector, "client_secret", "", err)
		}
		return Registration{ClientID: a.ClientID, ClientSecret: secret, Method: MethodConfig}, nil
	case a.ClientMetadataURL != "" && disc.Metadata != nil && disc.Metadata.ClientIDMetadataDocumentSupported:
		return Registration{ClientID: a.ClientMetadataURL, Method: MethodCIMD}, nil
	case cred.DCRClientID != "":
		reg, err := openDCRClient(b.sealer, cred)
		if err != nil {
			return Registration{}, b.fail(CaseCredentialUnreadable, cred.Connector, "the stored oauth client cannot be read", "", err)
		}
		return reg, nil
	}
	return Registration{}, b.fail(CaseRefreshFailed, cred.Connector, "no oauth client to refresh the token with", "", nil)
}

// maxTokenResponse bounds a token endpoint response.
const maxTokenResponse = 1 << 20

// redeem spends refreshToken at the token endpoint (RFC 6749 §6). It is
// done here rather than through oauth2.TokenSource so the resource
// indicator (RFC 8707) is sent on refresh too (ADR 0007). It returns the
// new token and the granted scope, if the server reported one. Errors are
// those of [Broker.postToken].
func (b *Broker) redeem(ctx context.Context, connector string, a config.Auth, disc Discovery, client Registration, refreshToken, resource string) (token, string, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}
	if a.ResourceIndicator {
		form.Set("resource", resource)
	}
	fresh, scope, err := b.postToken(ctx, connector, disc, client, form)
	if err != nil {
		return token{}, "", err
	}
	if fresh.Refresh == "" {
		fresh.Refresh = refreshToken // RFC 6749 §6: the old one stays valid
	}
	return fresh, scope, nil
}

// postToken sends one token request (RFC 6749 §3.2) carrying form, with the
// client authenticated as the server accepts, and reads the response
// through the broker's [Inspectors] before anything else looks at it. Every
// grant uses it: refresh_token, authorization_code, and client_credentials.
//
// It returns the token, with Expiry set from the broker's clock, and the
// granted scope, if the server reported one. Errors are [*Error]s with the
// [Case] the inspectors read and the provider code: a rejected grant, or an
// error code Wayfindr does not know, needs auth; a rejected client is a
// config error (a refresh turns a rejected DCR client into
// [CaseRegistrationExpired]; see [Broker.forgetRejectedDCR]); a non-2xx
// without an error code and a malformed response are [KindMalformed]; a
// transport failure, or a known transient code such as a rate limit, is
// [KindUnreachable]. Neither the response body nor any token is put in an
// error.
func (b *Broker) postToken(ctx context.Context, connector string, disc Discovery, client Registration, form url.Values) (token, string, error) {
	basic := client.ClientSecret != "" && !postOnly(disc)
	switch {
	case basic:
	case client.ClientSecret != "":
		form.Set("client_id", client.ClientID)
		form.Set("client_secret", client.ClientSecret)
	default:
		form.Set("client_id", client.ClientID)
	}
	endpoint := disc.Endpoints.Token
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return token{}, "", b.fail(CaseInvalidURL, connector, "token endpoint "+endpoint, "", err)
	}
	hreq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hreq.Header.Set("Accept", "application/json")
	if basic {
		// RFC 6749 §2.3.1: both are form-urlencoded inside Basic.
		hreq.SetBasicAuth(url.QueryEscape(client.ClientID), url.QueryEscape(client.ClientSecret))
	}
	grant := form.Get("grant_type")
	resp, err := b.client.Do(hreq)
	if err != nil {
		return token{}, "", b.fail(CaseTransport, connector, grant+" grant at "+endpoint, "", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse+1))
	if err != nil {
		return token{}, "", b.fail(CaseTransport, connector, grant+" grant at "+endpoint+": read response", "", err)
	}
	out := TokenOutcome{Case: CaseMalformedResponse}
	if len(body) <= maxTokenResponse {
		// A server with no known issuer (config endpoints) is matched by
		// its token endpoint instead.
		issuer := cmp.Or(disc.Issuer, endpoint)
		out = b.inspectors.Inspect(issuer, resp.StatusCode, resp.Header, body)
	}
	if out.Token == nil {
		return token{}, "", b.tokenError(connector, grant, endpoint, resp.StatusCode, out)
	}
	tok := *out.Token
	if out.ExpiresIn > 0 {
		tok.Expiry = b.now().Add(out.ExpiresIn)
	}
	return tok, out.Scope, nil
}

// tokenError is the error for a failed [TokenOutcome]: its Case and
// provider code, with the grant, endpoint, and status as detail.
func (b *Broker) tokenError(connector, grant, endpoint string, status int, out TokenOutcome) error {
	c := cmp.Or(out.Case, CaseMalformedResponse)
	detail := fmt.Sprintf("%s grant at %s answered status %d", grant, endpoint, status)
	return b.fail(c, connector, detail, out.ProviderCode, nil)
}

// postOnly reports whether the authorization server accepts a client
// secret only in the form body.
func postOnly(d Discovery) bool {
	if d.Metadata == nil {
		return false
	}
	m := d.Metadata.TokenEndpointAuthMethodsSupported
	return slices.Contains(m, "client_secret_post") && !slices.Contains(m, "client_secret_basic")
}

// roundTripper is the Transport for one OAuth connector.
type roundTripper struct {
	b    *Broker
	conn config.Connector
	next http.RoundTripper
}

// RoundTrip sends req with the connector's bearer token (design §7.3).
func (t *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	tok, resource, err := t.token(ctx)
	if err != nil {
		closeBody(req)
		return nil, err
	}
	resp, err := t.send(req, tok)
	if err != nil {
		return nil, err // a transport failure, unchanged: unreachable
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if resp, err = t.replay(req, resp, tok, resource); err != nil {
			return nil, err
		}
	}
	if resp.StatusCode == http.StatusForbidden {
		if scopes, ok := insufficientScope(resp.Header.Values("WWW-Authenticate")); ok {
			drain(resp)
			return nil, t.stepUp(ctx, scopes)
		}
	}
	return resp, nil
}

// stepUp merges scopes into the credential's requested_scopes, together
// with the scopes already requested and granted, so the next auth flow asks
// for the larger set (ADR 0004). It returns the step-up error.
func (t *roundTripper) stepUp(ctx context.Context, scopes []string) error {
	name := t.conn.Name
	var merged string
	err := t.b.updateCredential(ctx, name, func(c *store.Credential) {
		var all []string
		for _, s := range slices.Concat(strings.Fields(c.RequestedScopes), strings.Fields(c.GrantedScopes), scopes) {
			if !slices.Contains(all, s) {
				all = append(all, s)
			}
		}
		merged = strings.Join(all, " ")
		c.RequestedScopes = merged
	})
	if err != nil {
		return err
	}
	t.b.log.Info().Str("connector", name).Str("scopes", merged).Msg("oauth step-up required")
	return t.b.fail(CaseStepUp, name, "the upstream requires scopes "+strings.Join(scopes, " "), "", nil)
}

// insufficientScope returns the scopes of a Bearer insufficient_scope
// challenge (RFC 6750 §3.1), and whether there was one.
func insufficientScope(challenge []string) ([]string, bool) {
	cs, _ := oauthex.ParseWWWAuthenticate(challenge)
	for _, c := range cs {
		if c.Scheme == "bearer" && c.Params["error"] == "insufficient_scope" {
			return strings.Fields(c.Params["scope"]), true
		}
	}
	return nil, false
}

// replay handles a 401: one forced refresh, with discovery fetched again,
// then one replay of req. A second 401 means the upstream will not take any
// token we can get, so the connector needs auth.
func (t *roundTripper) replay(req *http.Request, resp *http.Response, tok token, resource string) (*http.Response, error) {
	ctx := req.Context()
	challenge := resp.Header.Values("WWW-Authenticate")
	if challenge == nil {
		challenge = []string{}
	}
	drain(resp)
	tok, err := t.b.refresh(ctx, refreshRequest{
		conn: t.conn, resource: resource, seen: tok.Access, force: true, challenge: challenge,
	})
	if err != nil {
		return nil, err
	}
	again := req.Clone(ctx)
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return nil, t.b.fail(CaseNotReplayable, t.conn.Name, "the request body cannot be rewound", "", nil)
		}
		if again.Body, err = req.GetBody(); err != nil {
			return nil, t.b.fail(CaseNotReplayable, t.conn.Name, "rewind request body", "", err)
		}
	}
	resp, err = t.send(again, tok)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		drain(resp)
		return nil, t.b.fail(CaseTokenRejected, t.conn.Name, "the upstream answered 401 to a freshly refreshed token", "", nil)
	}
	return resp, nil
}

// drain discards and closes a response body that is not returned, so its
// connection can be reused.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// token returns a usable token for the connector, refreshing it first if it
// is near expiry.
func (t *roundTripper) token(ctx context.Context) (token, string, error) {
	resource, err := t.conn.URL.Resolve(ctx, t.b.resolver)
	if err != nil {
		return token{}, "", t.b.fail(CaseUnresolvedValue, t.conn.Name, "connector url", "", err)
	}
	_, tok, err := t.b.loadToken(ctx, t.conn.Name, resource)
	if err != nil {
		return token{}, "", err
	}
	if t.b.expiring(tok) {
		tok, err = t.b.refresh(ctx, refreshRequest{conn: t.conn, resource: resource, seen: tok.Access})
		if err != nil {
			return token{}, "", err
		}
	}
	return tok, resource, nil
}

// send sends a copy of req with tok. RFC 6750 names the scheme Bearer
// whatever case the token_type came in.
func (t *roundTripper) send(req *http.Request, tok token) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tok.Access)
	return t.next.RoundTrip(r)
}

// closeBody honours the RoundTripper contract of closing the request body
// even when the request is never sent.
func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

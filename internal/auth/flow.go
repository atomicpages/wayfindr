package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/store"
)

// FlowTTL is how long an auth flow waits for its callback (design §7.3).
// A finished or expired flow's result stays readable for as long again.
const FlowTTL = 10 * time.Minute

// probeTimeout bounds the unauthenticated request StartFlow sends to read
// the upstream's WWW-Authenticate challenge.
const probeTimeout = 10 * time.Second

// callbackPath is where the authorization server sends the browser back,
// on the daemon's listen address unless the connector sets redirect_uri.
const callbackPath = "/oauth/callback"

// FlowState is where an auth flow stands.
type FlowState string

// Flow states.
const (
	// FlowPending: waiting for the browser to come back to the callback.
	FlowPending FlowState = "pending"
	// FlowDone: the code was exchanged and the token stored.
	FlowDone FlowState = "done"
	// FlowFailed: the authorization server refused, the callback failed a
	// check, or the code exchange failed. The result's Err says why.
	FlowFailed FlowState = "failed"
	// FlowExpired: no callback within [FlowTTL].
	FlowExpired FlowState = "expired"
)

// Flow is a started authorization-code flow: the user opens AuthorizeURL
// in a browser before ExpiresAt.
type Flow struct {
	// ID names the flow for [Broker.WaitFlow]. It is not the OAuth state.
	ID           string
	Connector    string
	AuthorizeURL string
	ExpiresAt    time.Time
}

// FlowResult is how a flow stands, or how it ended.
type FlowResult struct {
	ID        string
	Connector string
	State     FlowState
	// Err is why a failed or expired flow ended, an [*Error] (narrow it
	// with [AsError]); nil otherwise.
	Err error
}

// flow is a flow's in-memory record. Every field but res and done is fixed
// once StartFlow stores it.
type flow struct {
	Flow
	stateKey [sha256.Size]byte
	auth     config.Auth
	disc     Discovery
	client   Registration
	// verifier is the PKCE code verifier; empty when PKCE is off.
	verifier    string
	redirectURI string
	resource    string
	scope       string

	// res and done are guarded by flowTable.mu; done is closed when res
	// leaves pending.
	res  FlowResult
	done chan struct{}
}

// flowTable holds the flows in memory: by ID for WaitFlow, and by the
// digest of their OAuth state for the callback, which consumes it.
type flowTable struct {
	mu      sync.Mutex
	byID    map[string]*flow
	byState map[[sha256.Size]byte]*flow
}

func newFlowTable() *flowTable {
	return &flowTable{byID: map[string]*flow{}, byState: map[[sha256.Size]byte]*flow{}}
}

// add stores f, and drops the flows whose result has been readable for
// FlowTTL past their expiry.
func (t *flowTable) add(f *flow, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, old := range t.byID {
		if now.After(old.ExpiresAt.Add(FlowTTL)) {
			delete(t.byID, id)
			delete(t.byState, old.stateKey)
		}
	}
	t.byID[f.ID] = f
	t.byState[f.stateKey] = f
}

func (t *flowTable) get(id string) (*flow, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.byID[id]
	return f, ok
}

// consume removes state from the table and returns its flow, so a state
// is accepted once at most. The digest keeps the raw state out of memory
// once it has been handed out.
func (t *flowTable) consume(state string) (*flow, bool) {
	if state == "" {
		return nil, false
	}
	key := sha256.Sum256([]byte(state))
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.byState[key]
	delete(t.byState, key)
	return f, ok
}

// result returns f's result, first expiring it with expired if it is
// pending past its expiry.
func (t *flowTable) result(f *flow, now time.Time, expired error) FlowResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f.res.State == FlowPending && !now.Before(f.ExpiresAt) {
		t.finishLocked(f, FlowExpired, expired)
	}
	return f.res
}

// finish ends a pending flow with state and err. A flow that has already
// ended keeps its result.
func (t *flowTable) finish(f *flow, state FlowState, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finishLocked(f, state, err)
}

// pending returns nil while f is pending, and the error it ended with
// otherwise.
func (t *flowTable) pending(f *flow) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f.res.State == FlowPending {
		return nil
	}
	if f.res.Err != nil {
		return f.res.Err
	}
	return errors.New("the auth flow has ended")
}

// cancel ends every pending flow of connector with err, and returns how
// many it ended. Their states stay in the table, so a late callback is
// answered with err's advice.
func (t *flowTable) cancel(connector string, err error) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, f := range t.byID {
		if f.Connector == connector && f.res.State == FlowPending {
			t.finishLocked(f, FlowFailed, err)
			n++
		}
	}
	return n
}

func (t *flowTable) finishLocked(f *flow, state FlowState, err error) {
	if f.res.State != FlowPending {
		return
	}
	f.res.State, f.res.Err = state, err
	close(f.done)
}

// redirectURI is the effective redirect URI of a connector (ADR 0007): its
// redirect_uri, else the daemon's own callback. DCR registers it, and the
// authorize and token requests send it.
func (b *Broker) redirectURI(a config.Auth) string {
	if a.RedirectURI != "" {
		return a.RedirectURI
	}
	return "http://" + b.listen + callbackPath
}

// StartFlow starts the authorization-code flow for c, the connector's
// current config (design §7.3; the broker keeps no copy of the config).
// It runs discovery, picks the OAuth client (registering one if needed,
// once per connector at a time), applies ADR 0007's PKCE rules, picks the
// scopes, and returns the URL the user opens. The flow waits in memory for
// its callback for [FlowTTL].
//
// c must use OAuth (c.UsesOAuth()). Errors are [*Error]s: [KindConfig]
// when the connector cannot be authorized as configured, such as
// [CasePKCEUnsupported], and the discovery and registration errors.
func (b *Broker) StartFlow(ctx context.Context, c config.Connector) (Flow, error) {
	name := c.Name
	if !c.UsesOAuth() {
		return Flow{}, b.fail(CaseNoRegistration, name, "the connector has no oauth auth table", "", nil)
	}
	a := *c.Auth
	resource, err := c.URL.Resolve(ctx, b.resolver)
	if err != nil {
		return Flow{}, b.fail(CaseUnresolvedValue, name, "connector url", "", err)
	}
	// A flow is the user's answer to an auth failure, so every document is
	// fetched again (design §7.3).
	disc, err := b.discover.Discover(ctx, DiscoverRequest{
		Connector: name, ResourceURL: resource, Auth: a,
		Challenge: b.probe(ctx, name, resource), Refetch: true,
	})
	if err != nil {
		return Flow{}, err
	}
	if !a.IsManual() && !advertisesS256(disc) {
		return Flow{}, b.fail(CasePKCEUnsupported, name,
			"the authorization server does not advertise code_challenge_methods_supported S256", "", nil)
	}
	redirect := b.redirectURI(a)
	client, err := b.register(ctx, RegisterRequest{
		Connector: name, UserID: b.userID, Auth: a, Discovery: disc, RedirectURI: redirect,
	})
	if err != nil {
		return Flow{}, err
	}
	scope, err := b.flowScope(ctx, name, a, disc)
	if err != nil {
		return Flow{}, err
	}

	f := &flow{
		auth: a, disc: disc, client: client, redirectURI: redirect,
		resource: resource, scope: scope, done: make(chan struct{}),
	}
	// pkce = false is allowed only with a client secret (ADR 0007, enforced
	// by config validation); a secret that resolved empty keeps PKCE on.
	if a.PKCE || client.ClientSecret == "" {
		f.verifier = oauth2.GenerateVerifier()
	}
	state := random(32)
	f.stateKey = sha256.Sum256([]byte(state))
	authorizeURL, err := f.authorizeURL(state)
	if err != nil {
		return Flow{}, b.fail(CaseInvalidURL, name, "authorization endpoint "+disc.Endpoints.Authorization, "", err)
	}
	f.Flow = Flow{ID: random(16), Connector: name, AuthorizeURL: authorizeURL, ExpiresAt: b.now().Add(FlowTTL)}
	f.res = FlowResult{ID: f.ID, Connector: name, State: FlowPending}
	b.flows.add(f, b.now())
	b.log.Info().Str("connector", name).Str("issuer", redact.URL(disc.Issuer)).
		Str("method", string(client.Method)).Bool("pkce", f.verifier != "").Msg("oauth flow started")
	return f.Flow, nil
}

// probe sends one unauthenticated request to the resource and returns the
// WWW-Authenticate challenge of a 401, which names the PRM and the scopes
// to ask for (ADR 0007). Any other answer, or none, means no challenge;
// discovery then probes the well-known URLs.
func (b *Broker) probe(ctx context.Context, connector, resource string) []string {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resource, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := b.client.Do(req)
	if err != nil {
		b.log.Debug().Str("connector", connector).Err(redactErr(err)).Msg("oauth challenge probe failed")
		return nil
	}
	// Not read: an upstream that needs no token may answer with a stream.
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return nil
	}
	return resp.Header.Values("WWW-Authenticate")
}

// redactErr strips URL queries from an error's text for logging.
func redactErr(err error) error { return errors.New(redact.URLQueries(err.Error())) }

// advertisesS256 reports whether the authorization server metadata lists
// PKCE S256.
func advertisesS256(d Discovery) bool {
	return d.Metadata != nil && slices.Contains(d.Metadata.CodeChallengeMethodsSupported, "S256")
}

// register runs the [Registrar] once per connector at a time: concurrent
// flows share one registration, so they never each register a DCR client.
// It runs detached from the caller, so a registration the server accepted
// is stored even if the caller gave up.
func (b *Broker) register(ctx context.Context, req RegisterRequest) (Registration, error) {
	ch := b.registrations.DoChan(b.userID+"|"+req.Connector, func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		r := NewRegistrar(b.store, b.sealer, b.resolver, b.client, b.log)
		r.rows = b.rows // its write of the DCR client is serialized with the broker's writes
		return r.Register(rctx, req)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return Registration{}, b.withLink(res.Err)
		}
		reg, _ := res.Val.(Registration)
		return reg, nil
	case <-ctx.Done():
		return Registration{}, ctx.Err()
	}
}

// withLink returns a needs_auth error made without the broker (the
// Registrar's) with the auth link added. It copies the error, which a
// single flight may share.
func (b *Broker) withLink(err error) error {
	if e, ok := AsError(err); ok && e.Kind == KindNeedsAuth && e.Link == "" {
		linked := *e
		linked.Link = b.authURL(e.Connector)
		return linked.seam()
	}
	return err
}

// flowScope picks the scopes to ask for (ADR 0007, ADR 0004): the
// challenge's scope, else PRM scopes_supported, else the config scopes,
// then the scopes a step-up added to requested_scopes.
func (b *Broker) flowScope(ctx context.Context, connector string, a config.Auth, disc Discovery) (string, error) {
	var base []string
	switch {
	case len(disc.ChallengeScopes) > 0:
		base = disc.ChallengeScopes
	case disc.PRM != nil && len(disc.PRM.ScopesSupported) > 0:
		base = disc.PRM.ScopesSupported
	default:
		base = a.Scopes
	}
	cred, err := b.store.GetCredential(ctx, b.userID, connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return "", b.fail(CaseStore, connector, "read credential", "", err)
	}
	var out []string
	for _, s := range slices.Concat(base, strings.Fields(cred.RequestedScopes)) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return strings.Join(out, " "), nil
}

// authorizeURL is the authorization request (RFC 6749 §4.1.1) with PKCE
// (RFC 7636) and the resource indicator (RFC 8707), keeping any query the
// endpoint already has.
func (f *flow) authorizeURL(state string) (string, error) {
	u, err := url.Parse(f.disc.Endpoints.Authorization)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", f.client.ClientID)
	q.Set("redirect_uri", f.redirectURI)
	q.Set("state", state)
	if f.scope != "" {
		q.Set("scope", f.scope)
	}
	if f.verifier != "" {
		q.Set("code_challenge", oauth2.S256ChallengeFromVerifier(f.verifier))
		q.Set("code_challenge_method", "S256")
	}
	if f.auth.ResourceIndicator {
		q.Set("resource", f.resource)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// random returns n random bytes, base64url-encoded.
func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// WaitFlow waits until the flow called id leaves pending, it expires, or
// ctx ends, and returns how it stands then: a flow still pending when ctx
// ends is reported as pending. It reports false for an id it doesn't
// know, which includes a flow that ended more than [FlowTTL] ago.
func (b *Broker) WaitFlow(ctx context.Context, id string) (FlowResult, bool) {
	f, ok := b.flows.get(id)
	if !ok {
		return FlowResult{}, false
	}
	if res := b.flowResult(f); res.State != FlowPending {
		return res, true
	}
	timer := time.NewTimer(f.ExpiresAt.Sub(b.now()))
	defer timer.Stop()
	select {
	case <-f.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return b.flowResult(f), true
}

// flowResult is f's result, expired if its time is up. Every error a flow
// ends with is the broker's, so a needs_auth one carries the auth link.
func (b *Broker) flowResult(f *flow) FlowResult {
	expired := b.fail(CaseFlowExpired, f.Connector, "no callback within "+FlowTTL.String(), "", nil)
	return b.flows.result(f, b.now(), expired)
}

// HandleCallback serves GET /oauth/callback, where the authorization
// server sends the browser back (design §7.3). It consumes the state, so
// a state is accepted once; checks iss (RFC 9207) unless validate_issuer
// = false; exchanges the code with the PKCE verifier and the resource;
// stores the token through storeGrant, which reports the changed
// credential; ends the flow; and renders a page saying how it went. The
// code, state, and query are never logged.
func (b *Broker) HandleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, ok := b.flows.consume(q.Get("state"))
	if !ok {
		b.log.Warn().Msg("oauth callback with an unknown or used state")
		renderPage(w, http.StatusBadRequest, page{
			Title:   "Authorization link not recognised",
			Summary: "This authorization link is unknown or was already used.",
			Action:  "Start the authorization again from Wayfindr.",
		})
		return
	}
	if res := b.flowResult(f); res.State != FlowPending {
		// Expired (a used state was consumed already).
		b.log.Warn().Str("connector", f.Connector).Str("outcome", string(res.State)).Msg("oauth callback for an ended flow")
		renderAdvice(w, f.Connector, res.Err)
		return
	}
	err := b.complete(r.Context(), f, q)
	if err != nil {
		b.flows.finish(f, FlowFailed, err)
		ev := b.log.Warn().Str("connector", f.Connector).Str("issuer", redact.URL(f.disc.Issuer)).
			Str("grant_type", "authorization_code").Str("outcome", outcome(err))
		if e, ok := AsError(err); ok {
			ev = ev.Str("case", string(e.Case)).Str("provider_code", e.ProviderCode)
		}
		ev.Msg("oauth flow failed")
		renderAdvice(w, f.Connector, b.flowResult(f).Err)
		return
	}
	b.flows.finish(f, FlowDone, nil)
	if res := b.flowResult(f); res.State != FlowDone {
		// Cancelled between storing the token and here: a revoke deleted
		// it, or the connector's url changed or it was removed.
		renderAdvice(w, f.Connector, res.Err)
		return
	}
	b.log.Info().Str("connector", f.Connector).Str("issuer", redact.URL(f.disc.Issuer)).
		Str("grant_type", "authorization_code").Str("outcome", "ok").Msg("oauth flow completed")
	renderPage(w, http.StatusOK, page{
		Title:   "Authorized " + f.Connector,
		Summary: "Wayfindr is now authorized for " + f.Connector + ".",
		Action:  "You can close this tab.",
	})
}

// complete checks the callback's parameters and exchanges the code.
func (b *Broker) complete(ctx context.Context, f *flow, q url.Values) error {
	name := f.Connector
	if err := b.checkIss(f, q); err != nil {
		return err
	}
	if code := q.Get("error"); code != "" {
		return b.fail(CaseAuthorizationDenied, name, "the authorization server answered the authorization request with an error",
			sanitizeProviderCode(code), nil)
	}
	code := q.Get("code")
	if code == "" {
		return b.fail(CaseMalformedResponse, name, "the callback has neither a code nor an error", "", nil)
	}
	form := url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {f.redirectURI},
	}
	if f.verifier != "" {
		form.Set("code_verifier", f.verifier)
	}
	if f.auth.ResourceIndicator {
		form.Set("resource", f.resource)
	}
	tok, scope, err := b.postToken(ctx, name, f.disc, f.client, form)
	if err != nil {
		return b.forgetRejectedDCR(ctx, name, f.client, err)
	}
	// RFC 6749 §5.1: no scope in the response means the requested one.
	granted := cmp.Or(scope, f.scope)
	// The check runs under the row lock, which a revoke and CancelFlows
	// hold too: a flow cancelled before the token is stored stores nothing.
	return b.storeGrant(ctx, name, tok, func() error { return b.flows.pending(f) }, func(c *store.Credential) {
		c.Resource = f.resource
		c.GrantedScopes = granted
	})
}

// checkIss applies RFC 9207: an iss parameter must name the issuer the
// flow discovered, and one the server advertises it sends must be present.
// With validate_issuer = false the check is skipped and logged (ADR 0007).
func (b *Broker) checkIss(f *flow, q url.Values) error {
	want := f.disc.Issuer
	required := false
	if m := f.disc.Metadata; m != nil {
		want = m.Issuer
		required = m.AuthorizationResponseIssParameterSupported
	}
	iss, present := q.Get("iss"), q.Has("iss")
	if !f.auth.ValidateIssuer {
		if present || required {
			b.log.Warn().Str("connector", f.Connector).Str("issuer", redact.URL(want)).
				Str("callback_issuer", redact.URL(iss)).Msg("issuer validation skipped")
		}
		return nil
	}
	switch {
	case !present && required:
		return b.fail(CaseIssuerMismatch, f.Connector, "the callback has no iss, which the authorization server advertises", "", nil)
	case present && want != "" && iss != want:
		return b.fail(CaseIssuerMismatch, f.Connector, "the callback's iss "+redact.URL(iss)+" is not the issuer "+redact.URL(want), "", nil)
	}
	return nil
}

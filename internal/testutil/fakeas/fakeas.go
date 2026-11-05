// Package fakeas provides a fake OAuth authorization server, with a protected
// fake MCP resource, for testing the auth broker (design §7.3, ADR 0007).
//
//	s := fakeas.Start(t)                           // spec-compliant defaults
//	s := fakeas.Start(t, fakeas.WithoutMetadata()) // a 2025-03-26 legacy server
//
// One httptest server hosts everything:
//
//   - the protected resource at [Server.ResourceURL] (path /mcp), which answers
//     a missing or bad bearer token with 401 and WWW-Authenticate, a token
//     lacking [WithRequiredScopes] with 403 insufficient_scope, and anything
//     else with the [WithResourceHandler] handler;
//   - Protected Resource Metadata (RFC 9728) at [Server.PRMURL];
//   - authorization server metadata (RFC 8414 or OIDC discovery) at
//     [Server.MetadataURL];
//   - DCR (RFC 7591), authorize, and token endpoints under [Server.Issuer].
//
// The authorize endpoint has no consent page: it validates the request and
// redirects straight back with code, state, and iss (RFC 9207). PKCE S256 is
// required and checked (RFC 7636), and the resource indicator, when sent,
// must name the resource (RFC 8707).
//
// Options are quirk switches that reproduce real-world servers; methods such
// as [Server.Revoke] change behavior mid-test; accessors such as
// [Server.TokenRequests] report what clients did.
package fakeas

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// ResourcePath is the path of the protected fake MCP resource.
const ResourcePath = "/mcp"

// PRMLocation is a well-known location for Protected Resource Metadata
// (RFC 9728 §3.1).
type PRMLocation int

const (
	// PRMPathInserted serves PRM at /.well-known/oauth-protected-resource/mcp.
	PRMPathInserted PRMLocation = iota
	// PRMRoot serves PRM at /.well-known/oauth-protected-resource.
	PRMRoot
)

// MetadataLocation is a well-known location for authorization server
// metadata, relative to an issuer with path {path} (ADR 0007 step 2).
type MetadataLocation int

const (
	// OAuthPathInserted serves RFC 8414 metadata at
	// /.well-known/oauth-authorization-server{path}.
	OAuthPathInserted MetadataLocation = iota
	// OIDCPathInserted serves metadata at /.well-known/openid-configuration{path}.
	OIDCPathInserted
	// OIDCPathAppended serves metadata at {path}/.well-known/openid-configuration.
	OIDCPathAppended
)

// Option is a quirk switch.
type Option func(*config)

type config struct {
	issuerPath        string
	prmLocation       PRMLocation
	metadataLocation  MetadataLocation
	noMetadata        bool
	noPKCE            bool
	issuerMismatch    bool
	rotateRefresh     bool
	noDCR             bool
	cimd              bool
	requiredScopes    []string
	scopesSupported   []string
	challengeMetadata bool
	challengeScope    []string
	lifetime          time.Duration
	tokenErrorStatus  int
	slackErrors       bool
	clients           []Client
	resource          http.Handler
}

// WithIssuerPath gives the issuer a path, such as "/tenant1", so metadata is
// served at path-inserted or path-appended well-known URLs and the
// endpoints live under the path. The default issuer is the server root.
func WithIssuerPath(path string) Option {
	return func(c *config) { c.issuerPath = "/" + strings.Trim(path, "/") }
}

// WithPRMLocation chooses where PRM is served. The default is
// [PRMPathInserted].
func WithPRMLocation(loc PRMLocation) Option { return func(c *config) { c.prmLocation = loc } }

// WithMetadataLocation chooses where authorization server metadata is
// served. The default is [OAuthPathInserted].
func WithMetadataLocation(loc MetadataLocation) Option {
	return func(c *config) { c.metadataLocation = loc }
}

// WithoutMetadata serves no PRM and no authorization server metadata at all,
// like a 2025-03-26 server. The issuer is then the server root (any
// [WithIssuerPath] is ignored), so the endpoints are the legacy defaults
// /authorize, /token, and /register on the MCP origin.
func WithoutMetadata() Option { return func(c *config) { c.noMetadata = true } }

// WithoutPKCEAdvertised omits code_challenge_methods_supported from the
// metadata. PKCE then becomes optional: authorize accepts a request without
// a code_challenge, but a challenge that is sent is still checked.
func WithoutPKCEAdvertised() Option { return func(c *config) { c.noPKCE = true } }

// WithIssuerMismatch makes the metadata's issuer, and the iss parameter on
// the authorize redirect, differ from the issuer URL that PRM lists and the
// metadata was discovered at (like Google). See [Server.MetadataIssuer].
func WithIssuerMismatch() Option { return func(c *config) { c.issuerMismatch = true } }

// WithRotatingRefreshTokens makes each refresh issue a new refresh token and
// invalidate the old one, so reusing it fails with invalid_grant.
func WithRotatingRefreshTokens() Option { return func(c *config) { c.rotateRefresh = true } }

// WithoutDCR omits registration_endpoint from the metadata and serves no
// registration endpoint.
func WithoutDCR() Option { return func(c *config) { c.noDCR = true } }

// WithClientIDMetadataDocuments advertises
// client_id_metadata_document_supported. Authorize and token then accept
// any https client_id URL as a public client. The document is not fetched.
func WithClientIDMetadataDocuments() Option { return func(c *config) { c.cimd = true } }

// WithClient pre-registers a client, as a user would with a bring-your-own
// app. An empty secret makes it a public client.
func WithClient(id, secret string, redirectURIs ...string) Option {
	return func(c *config) {
		c.clients = append(c.clients, Client{ID: id, Secret: secret, RedirectURIs: redirectURIs})
	}
}

// WithRequiredScopes makes the resource answer a valid token that lacks any
// of scopes with 403 and
// WWW-Authenticate: Bearer error="insufficient_scope", scope="<scopes>".
func WithRequiredScopes(scopes ...string) Option {
	return func(c *config) { c.requiredScopes = scopes }
}

// WithScopesSupported lists scopes as scopes_supported in PRM and in the
// authorization server metadata.
func WithScopesSupported(scopes ...string) Option {
	return func(c *config) { c.scopesSupported = scopes }
}

// WithChallengeResourceMetadata adds resource_metadata="<PRM URL>" to the
// resource's WWW-Authenticate challenges. Without it, a 401 carries a bare
// Bearer challenge and clients must probe the well-known PRM URLs.
func WithChallengeResourceMetadata() Option { return func(c *config) { c.challengeMetadata = true } }

// WithChallengeScope adds scope="<scopes>" to the resource's 401 challenge.
func WithChallengeScope(scopes ...string) Option {
	return func(c *config) { c.challengeScope = scopes }
}

// WithTokenLifetime sets the access token lifetime (expires_in). The
// default is one hour. The resource rejects expired tokens.
func WithTokenLifetime(d time.Duration) Option { return func(c *config) { c.lifetime = d } }

// WithTokenErrorStatus answers every token endpoint error with HTTP status
// instead of RFC 6749's 400 or 401, keeping the RFC 6749 body. Status 200
// reproduces servers such as GitHub that report errors only in the body.
func WithTokenErrorStatus(status int) Option { return func(c *config) { c.tokenErrorStatus = status } }

// WithSlackStyleErrors makes the token endpoint answer like Slack's
// oauth.v2.access: every error is HTTP 200 with {"ok": false, "error":
// "<code>"}, and every success also carries "ok": true. Use
// [Server.FailTokenRequests] for Slack's own codes.
func WithSlackStyleErrors() Option { return func(c *config) { c.slackErrors = true } }

// WithResourceHandler serves h at the resource once a request is
// authorized, for example a reverse proxy to a fakeupstream server. The
// default answers 200 with a small JSON body. h sees the request with its
// Authorization header.
func WithResourceHandler(h http.Handler) Option { return func(c *config) { c.resource = h } }

// Client is a registered client.
type Client struct {
	ID           string
	Secret       string // empty for a public client
	RedirectURIs []string
	Name         string
}

// Authorization records a request that reached the authorize endpoint with
// a known client and redirect URI.
type Authorization struct {
	ClientID            string
	RedirectURI         string
	Scope               string
	Resource            string
	State               string
	CodeChallengeMethod string
	// Error is the OAuth error the request was redirected back with, or
	// empty if it got a code.
	Error string
}

// TokenRequest records a request to the token endpoint.
type TokenRequest struct {
	GrantType string
	ClientID  string
	Resource  string
	Scope     string
	// Error is the OAuth error the request failed with, or empty if it
	// got a token.
	Error string
}

// Server is a running fake. Its fields are fixed once [Start] returns.
type Server struct {
	// URL is the origin of the fake, such as http://127.0.0.1:41234.
	URL string
	// ResourceURL is the protected resource: URL + [ResourcePath].
	ResourceURL string
	// Issuer is the authorization server's issuer URL, as listed in PRM.
	Issuer string
	// MetadataIssuer is the issuer the metadata and the iss parameter
	// report. It equals Issuer unless [WithIssuerMismatch] is set.
	MetadataIssuer string
	// PRMURL is where PRM is served, or empty with [WithoutMetadata].
	PRMURL string
	// MetadataURL is where authorization server metadata is served, or
	// empty with [WithoutMetadata].
	MetadataURL string
	// AuthorizationEndpoint, TokenEndpoint, and RegistrationEndpoint are
	// the endpoints. RegistrationEndpoint is empty with [WithoutDCR].
	AuthorizationEndpoint string
	TokenEndpoint         string
	RegistrationEndpoint  string

	cfg config

	mu             sync.Mutex
	clients        map[string]*Client
	clientOrder    []string
	codes          map[string]*grant
	access         map[string]*accessToken
	refresh        map[string]*grant
	authorizations []Authorization
	tokenRequests  []TokenRequest
	failCode       string
}

// grant is what a code or refresh token stands for.
type grant struct {
	clientID    string
	redirectURI string
	scope       string
	resource    string
	challenge   string
}

type accessToken struct {
	scope  string
	expiry time.Time
}

// Start starts a fake configured by opts and closes it when the test ends.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	cfg := config{lifetime: time.Hour}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.noMetadata {
		cfg.issuerPath = ""
	}
	if cfg.resource == nil {
		cfg.resource = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
		})
	}

	s := &Server{
		cfg:     cfg,
		clients: map[string]*Client{},
		codes:   map[string]*grant{},
		access:  map[string]*accessToken{},
		refresh: map[string]*grant{},
	}
	for _, c := range cfg.clients {
		s.addClient(c)
	}

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	s.URL = srv.URL
	s.ResourceURL = s.URL + ResourcePath
	s.Issuer = s.URL + cfg.issuerPath
	s.MetadataIssuer = s.Issuer
	if cfg.issuerMismatch {
		s.MetadataIssuer = s.Issuer + "/mismatched-issuer"
	}
	s.AuthorizationEndpoint = s.Issuer + "/authorize"
	s.TokenEndpoint = s.Issuer + "/token"

	mux.HandleFunc(ResourcePath, s.serveResource)
	mux.HandleFunc("GET "+cfg.issuerPath+"/authorize", s.serveAuthorize)
	mux.HandleFunc("POST "+cfg.issuerPath+"/token", s.serveToken)
	if !cfg.noDCR {
		s.RegistrationEndpoint = s.Issuer + "/register"
		mux.HandleFunc("POST "+cfg.issuerPath+"/register", s.serveRegister)
	}
	if !cfg.noMetadata {
		prmPath := "/.well-known/oauth-protected-resource"
		if cfg.prmLocation == PRMPathInserted {
			prmPath += ResourcePath
		}
		s.PRMURL = s.URL + prmPath
		mux.HandleFunc("GET "+prmPath, s.servePRM)

		var metaPath string
		switch cfg.metadataLocation {
		case OAuthPathInserted:
			metaPath = "/.well-known/oauth-authorization-server" + cfg.issuerPath
		case OIDCPathInserted:
			metaPath = "/.well-known/openid-configuration" + cfg.issuerPath
		case OIDCPathAppended:
			metaPath = cfg.issuerPath + "/.well-known/openid-configuration"
		}
		s.MetadataURL = s.URL + metaPath
		mux.HandleFunc("GET "+metaPath, s.serveMetadata)
	}
	return s
}

func (s *Server) addClient(c Client) {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	s.clients[c.ID] = &c
	s.clientOrder = append(s.clientOrder, c.ID)
}

// Revoke revokes every access and refresh token issued so far, as an
// authorization server can at any time: the resource then answers 401 and a
// refresh fails with invalid_grant. Tokens issued later are unaffected.
func (s *Server) Revoke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.access)
	clear(s.refresh)
}

// RevokeClient forgets the registered client id, as a server that expires
// or deletes DCR clients does: its token requests then fail with
// invalid_client, and it no longer appears in [Server.Clients].
func (s *Server) RevokeClient(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, id)
	s.clientOrder = slices.DeleteFunc(s.clientOrder, func(c string) bool { return c == id })
}

// FailTokenRequests makes every later token request fail with the OAuth
// error code, in the configured error shape, until it is called again with
// "". The status is 400 unless [WithTokenErrorStatus] or
// [WithSlackStyleErrors] says otherwise.
func (s *Server) FailTokenRequests(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCode = code
}

// ExpireAccessTokens expires every access token issued so far, while
// refresh tokens keep working, so the resource answers 401 until the
// client refreshes.
func (s *Server) ExpireAccessTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.access {
		at.expiry = time.Time{}
	}
}

// Clients returns the registered clients, pre-registered ones first, in
// registration order.
func (s *Server) Clients() []Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Client, 0, len(s.clientOrder))
	for _, id := range s.clientOrder {
		c := *s.clients[id]
		c.RedirectURIs = slices.Clone(c.RedirectURIs)
		out = append(out, c)
	}
	return out
}

// Authorizations returns the authorize requests seen so far, in order.
func (s *Server) Authorizations() []Authorization {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.authorizations)
}

// TokenRequests returns the token requests seen so far, in order.
func (s *Server) TokenRequests() []TokenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tokenRequests)
}

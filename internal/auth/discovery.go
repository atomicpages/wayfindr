// Package auth is the OAuth broker for upstream connectors (design §7.3).
// This file holds the discovery chain of ADR 0007: given a connector's auth
// config, its MCP URL, and an optional WWW-Authenticate challenge, it finds
// the Protected Resource Metadata, the authorization server metadata, and the
// endpoints to use, caching every fetched document in the store.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/store"
)

// ErrAuthConfig means auth cannot proceed as configured: the connector
// belongs in auth_error until the user changes its config. Errors wrapping
// it report AuthConfig() == true through errors.As, so callers that cannot
// import auth (upstream) can detect it with a local interface.
var ErrAuthConfig error = authConfigError("auth cannot proceed as configured")

// authConfigError is the type of [ErrAuthConfig].
type authConfigError string

func (e authConfigError) Error() string { return string(e) }

// AuthConfig marks the error as an auth_error condition.
func (authConfigError) AuthConfig() bool { return true }

// IssuerMismatchError reports authorization server metadata whose issuer is
// not the issuer URL it was discovered for (RFC 8414 §3.3). It matches
// [ErrAuthConfig] with errors.Is.
type IssuerMismatchError struct {
	Issuer         string // the issuer URL discovery expected
	MetadataIssuer string // the issuer the metadata reports
	MetadataURL    string // where the metadata was fetched
}

func (e *IssuerMismatchError) Error() string {
	return fmt.Sprintf("authorization server metadata at %s reports issuer %q, want %q (set validate_issuer = false to accept it)",
		redact(e.MetadataURL), e.MetadataIssuer, e.Issuer)
}

// Is makes an issuer mismatch an [ErrAuthConfig].
func (e *IssuerMismatchError) Is(target error) bool { return target == ErrAuthConfig }

// AuthConfig marks an issuer mismatch as an auth_error condition.
func (e *IssuerMismatchError) AuthConfig() bool { return true }

// Source says where a [Discovery]'s endpoints came from.
type Source string

// Endpoint sources.
const (
	// SourceConfig: authorization_endpoint and token_endpoint in config.
	SourceConfig Source = "config"
	// SourceMetadata: authorization server metadata, found through PRM or
	// the authorization_server override.
	SourceMetadata Source = "metadata"
	// SourceLegacyMetadata: no PRM; metadata at the MCP origin (2025-03-26).
	SourceLegacyMetadata Source = "legacy_metadata"
	// SourceLegacyDefaults: no PRM and no metadata; the default /authorize,
	// /token, and /register on the MCP origin (2025-03-26).
	SourceLegacyDefaults Source = "legacy_defaults"
)

// Endpoints are the OAuth endpoints a connector uses. Registration is empty
// when there is no DCR endpoint.
type Endpoints struct {
	Authorization string
	Token         string
	Registration  string
}

// DiscoverRequest is one discovery for one connector.
type DiscoverRequest struct {
	// Connector is the connector name, for logs.
	Connector string
	// ResourceURL is the connector's resolved MCP URL, the protected
	// resource.
	ResourceURL string
	// Auth is the connector's [auth] table, with config defaults applied.
	Auth config.Auth
	// Challenge holds the WWW-Authenticate values of an upstream 401 or 403,
	// if there was one.
	Challenge []string
	// Refetch skips cached documents and fetches every one again. Callers
	// set it once after an auth failure (design §7.3).
	Refetch bool
}

// Discovery is the outcome of the discovery chain.
type Discovery struct {
	// Resource is the protected resource (the request's ResourceURL).
	Resource string
	// PRM is the Protected Resource Metadata, or nil when none was found or
	// the authorization_server override skipped it. PRMURL is where it came
	// from.
	PRM    *oauthex.ProtectedResourceMetadata
	PRMURL string
	// Issuer is the authorization server's issuer URL: from PRM, from the
	// authorization_server override, or the MCP origin for a legacy server.
	// It is empty when config supplies the endpoints and neither PRM nor
	// authorization_server names an issuer.
	Issuer string
	// Metadata is the authorization server metadata, or nil when the
	// endpoints come from config or the legacy defaults. MetadataURL is
	// where it came from.
	Metadata    *oauthex.AuthServerMeta
	MetadataURL string
	// Endpoints are the endpoints in effect, and Source says where they
	// came from.
	Endpoints Endpoints
	Source    Source
	// ChallengeScopes is the scope parameter of the Bearer challenge, if
	// any (ADR 0007 scope order).
	ChallengeScopes []string
}

// maxDocument bounds a metadata document, as oauthex does.
const maxDocument = 1 << 20

// Discoverer runs the ADR 0007 discovery chain and caches documents in the
// store's oauth_metadata table.
type Discoverer struct {
	store  store.Store
	client *http.Client
	log    zerolog.Logger
	now    func() time.Time
}

// NewDiscoverer returns a Discoverer that fetches through client and caches
// in st.
func NewDiscoverer(st store.Store, client *http.Client, log zerolog.Logger) *Discoverer {
	return &Discoverer{store: st, client: client, log: log, now: time.Now}
}

// Discover runs the discovery chain for one connector. Config overrides come
// first: authorization_server skips PRM, and authorization_endpoint with
// token_endpoint skip the authorization server metadata. Cached documents are
// used unless req.Refetch is set.
//
// Errors matching [ErrAuthConfig] (including [*IssuerMismatchError]) mean the
// connector belongs in auth_error. A transport failure is returned wrapped,
// unchanged in kind, so the caller can treat it as unreachable.
func (d *Discoverer) Discover(ctx context.Context, req DiscoverRequest) (Discovery, error) {
	res, err := url.Parse(req.ResourceURL)
	if err != nil || res.Scheme == "" || res.Host == "" {
		return Discovery{}, fmt.Errorf("%w: connector url %q is not absolute", ErrAuthConfig, redact(req.ResourceURL))
	}
	out := Discovery{Resource: req.ResourceURL}
	resourceMetadata := ""
	if len(req.Challenge) > 0 {
		challenges, err := oauthex.ParseWWWAuthenticate(req.Challenge)
		if err != nil {
			d.log.Warn().Str("connector", req.Connector).Err(err).Msg("ignoring malformed www-authenticate")
		}
		for _, c := range challenges {
			if c.Scheme != "bearer" {
				continue
			}
			resourceMetadata = c.Params["resource_metadata"]
			out.ChallengeScopes = strings.Fields(c.Params["scope"])
			break
		}
	}

	a := req.Auth
	configEndpoints := a.AuthorizationEndpoint != "" && a.TokenEndpoint != ""

	// Step 1: Protected Resource Metadata, unless authorization_server
	// names the authorization server.
	if a.AuthorizationServer == "" {
		prm, prmURL, err := d.discoverPRM(ctx, req, res, resourceMetadata)
		if err != nil {
			return Discovery{}, err
		}
		if prm != nil {
			if len(prm.AuthorizationServers) == 0 && !configEndpoints {
				return Discovery{}, fmt.Errorf("%w: protected resource metadata at %s lists no authorization server",
					ErrAuthConfig, redact(prmURL))
			}
			out.PRM, out.PRMURL = prm, prmURL
			if len(prm.AuthorizationServers) > 0 {
				out.Issuer = prm.AuthorizationServers[0]
			}
		}
	} else {
		out.Issuer = a.AuthorizationServer
	}

	if configEndpoints {
		out.Endpoints = Endpoints{Authorization: a.AuthorizationEndpoint, Token: a.TokenEndpoint}
		out.Source = SourceConfig
		d.logDiscovered(req, out)
		return out, nil
	}

	// Step 3 (legacy, 2025-03-26): no PRM and no override, so the MCP
	// origin is the authorization server.
	legacy := out.Issuer == ""
	if legacy {
		out.Issuer = res.Scheme + "://" + res.Host
	}

	// Step 2: authorization server metadata.
	meta, metaURL, err := d.discoverAS(ctx, req, out.Issuer)
	if err != nil {
		return Discovery{}, err
	}
	switch {
	case meta != nil:
		if err := d.checkIssuer(req, out.Issuer, meta, metaURL); err != nil {
			return Discovery{}, err
		}
		out.Metadata, out.MetadataURL = meta, metaURL
		out.Endpoints = Endpoints{
			Authorization: meta.AuthorizationEndpoint,
			Token:         meta.TokenEndpoint,
			Registration:  meta.RegistrationEndpoint,
		}
		out.Source = SourceMetadata
		if legacy {
			out.Source = SourceLegacyMetadata
		}
	case legacy:
		out.Endpoints = Endpoints{
			Authorization: out.Issuer + "/authorize",
			Token:         out.Issuer + "/token",
			Registration:  out.Issuer + "/register",
		}
		out.Source = SourceLegacyDefaults
	default:
		return Discovery{}, fmt.Errorf("%w: no authorization server metadata for issuer %s (set authorization_endpoint and token_endpoint)",
			ErrAuthConfig, redact(out.Issuer))
	}
	d.logDiscovered(req, out)
	return out, nil
}

// checkIssuer applies RFC 8414 §3.3 unless validate_issuer = false, in which
// case it warns on every skip (ADR 0007).
func (d *Discoverer) checkIssuer(req DiscoverRequest, issuer string, meta *oauthex.AuthServerMeta, metaURL string) error {
	if !req.Auth.ValidateIssuer {
		d.log.Warn().Str("connector", req.Connector).Str("issuer", redact(issuer)).
			Str("metadata_issuer", redact(meta.Issuer)).Msg("issuer validation skipped")
		return nil
	}
	if meta.Issuer != issuer {
		return &IssuerMismatchError{Issuer: issuer, MetadataIssuer: meta.Issuer, MetadataURL: metaURL}
	}
	return nil
}

func (d *Discoverer) logDiscovered(req DiscoverRequest, out Discovery) {
	d.log.Debug().Str("connector", req.Connector).Str("source", string(out.Source)).
		Str("prm_url", redact(out.PRMURL)).Str("issuer", redact(out.Issuer)).
		Str("metadata_url", redact(out.MetadataURL)).Msg("oauth discovery done")
}

// prmCandidates lists the PRM URLs in ADR 0007 order: the challenge's
// resource_metadata, then the path-inserted and root well-known URLs.
func prmCandidates(res *url.URL, fromChallenge string) []string {
	origin := res.Scheme + "://" + res.Host
	var out []string
	add := func(u string) {
		for _, have := range out {
			if have == u {
				return
			}
		}
		out = append(out, u)
	}
	if fromChallenge != "" {
		add(fromChallenge)
	}
	if p := strings.TrimSuffix(res.EscapedPath(), "/"); p != "" {
		add(origin + "/.well-known/oauth-protected-resource" + p)
	}
	add(origin + "/.well-known/oauth-protected-resource")
	return out
}

// asCandidates lists the authorization server metadata URLs for issuer in
// ADR 0007 order.
func asCandidates(issuer string) ([]string, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%w: authorization server %q is not an absolute URL", ErrAuthConfig, redact(issuer))
	}
	origin := u.Scheme + "://" + u.Host
	p := strings.TrimSuffix(u.EscapedPath(), "/")
	if p == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}, nil
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + p,
		origin + "/.well-known/openid-configuration" + p,
		origin + p + "/.well-known/openid-configuration",
	}, nil
}

// discoverPRM returns the first PRM in candidate order, or nil if no
// candidate serves one. Cached documents are tried before any fetch.
func (d *Discoverer) discoverPRM(ctx context.Context, req DiscoverRequest, res *url.URL, fromChallenge string) (*oauthex.ProtectedResourceMetadata, string, error) {
	candidates := prmCandidates(res, fromChallenge)
	if !req.Refetch {
		for _, c := range candidates {
			var prm oauthex.ProtectedResourceMetadata
			if d.cached(ctx, req, c, store.MetadataPRM, &prm) && prm.Resource == req.ResourceURL {
				return &prm, c, nil
			}
		}
	}
	for _, c := range candidates {
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, c, req.ResourceURL, d.client)
		if err != nil {
			if transportErr(err) {
				return nil, "", fmt.Errorf("fetch protected resource metadata: %w", err)
			}
			d.log.Debug().Str("connector", req.Connector).Str("url", redact(c)).Err(err).Msg("no protected resource metadata")
			continue
		}
		doc, err := json.Marshal(prm)
		if err != nil {
			return nil, "", fmt.Errorf("encode protected resource metadata: %w", err)
		}
		d.cache(ctx, req, c, store.MetadataPRM, doc)
		return prm, c, nil
	}
	return nil, "", nil
}

// discoverAS returns the first authorization server metadata in candidate
// order, or nil if no candidate serves one. Cached documents are tried
// before any fetch.
func (d *Discoverer) discoverAS(ctx context.Context, req DiscoverRequest, issuer string) (*oauthex.AuthServerMeta, string, error) {
	candidates, err := asCandidates(issuer)
	if err != nil {
		return nil, "", err
	}
	if !req.Refetch {
		for _, c := range candidates {
			var meta oauthex.AuthServerMeta
			if d.cached(ctx, req, c, store.MetadataAS, &meta) && validMeta(&meta) == nil {
				return &meta, c, nil
			}
		}
	}
	for _, c := range candidates {
		doc, err := d.fetch(ctx, c)
		if err != nil {
			if transportErr(err) {
				return nil, "", fmt.Errorf("fetch authorization server metadata: %w", err)
			}
			d.log.Debug().Str("connector", req.Connector).Str("url", redact(c)).Err(err).Msg("no authorization server metadata")
			continue
		}
		var meta oauthex.AuthServerMeta
		if err := json.Unmarshal(doc, &meta); err != nil {
			d.log.Debug().Str("connector", req.Connector).Str("url", redact(c)).Err(err).Msg("bad authorization server metadata")
			continue
		}
		if err := validMeta(&meta); err != nil {
			d.log.Debug().Str("connector", req.Connector).Str("url", redact(c)).Err(err).Msg("bad authorization server metadata")
			continue
		}
		d.cache(ctx, req, c, store.MetadataAS, doc)
		return &meta, c, nil
	}
	return nil, "", nil
}

// statusError is a metadata URL that answered with something other than 200.
type statusError struct{ code int }

func (e *statusError) Error() string { return fmt.Sprintf("status %d", e.code) }

// fetch GETs a metadata document. Authorization server metadata is fetched
// here rather than through oauthex.GetAuthServerMeta, which enforces the
// issuer match and PKCE with no opt-out (design §7.3).
func (d *Discoverer) fetch(ctx context.Context, u string) ([]byte, error) {
	if err := httpsOrLoopback(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDocument))
}

// validMeta checks that metadata has the endpoints discovery needs, and that
// the endpoints a client calls use https (or a loopback host) so a document
// cannot point the broker at a javascript: or plain-http URL.
func validMeta(m *oauthex.AuthServerMeta) error {
	if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" {
		return errors.New("metadata lacks authorization_endpoint or token_endpoint")
	}
	for name, v := range map[string]string{
		"authorization_endpoint": m.AuthorizationEndpoint,
		"token_endpoint":         m.TokenEndpoint,
		"registration_endpoint":  m.RegistrationEndpoint,
	} {
		if v == "" {
			continue
		}
		if err := httpsOrLoopback(v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// httpsOrLoopback accepts https URLs, and http URLs on a loopback host.
func httpsOrLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	}
	return fmt.Errorf("url %s is neither https nor loopback http", redact(raw))
}

// cached decodes the cached document at u into v, reporting whether there
// was one of the right kind.
func (d *Discoverer) cached(ctx context.Context, req DiscoverRequest, u string, kind store.MetadataKind, v any) bool {
	m, err := d.store.GetMetadata(ctx, u)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			d.log.Warn().Str("connector", req.Connector).Str("url", redact(u)).Err(err).Msg("read oauth metadata cache")
		}
		return false
	}
	return m.Kind == kind && json.Unmarshal(m.Document, v) == nil
}

// cache stores a fetched document. A failed write only costs a refetch
// later, so it is logged and not returned.
func (d *Discoverer) cache(ctx context.Context, req DiscoverRequest, u string, kind store.MetadataKind, doc []byte) {
	err := d.store.PutMetadata(ctx, store.Metadata{URL: u, Kind: kind, Document: doc, FetchedAt: d.now()})
	if err != nil {
		d.log.Warn().Str("connector", req.Connector).Str("url", redact(u)).Err(err).Msg("write oauth metadata cache")
	}
}

// transportErr reports whether err is a failure to reach the server, as
// opposed to a server that answered without a usable document.
func transportErr(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// redact drops the query and fragment from a URL for logs and errors
// (design §9).
func redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return u.String()
}

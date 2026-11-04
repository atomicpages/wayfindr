package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// ValidationError lists every problem found in a config: unknown keys and
// rule violations. The daemon keeps running the last good config when a
// reload fails with one (design §7.8).
type ValidationError struct {
	Issues []Issue
}

// Issue is one problem, located by its TOML key path.
type Issue struct {
	// Path is the dotted key, e.g. "connectors.slack.auth.pkce".
	Path    string
	Message string
}

func (i Issue) String() string { return i.Path + ": " + i.Message }

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Issues))
	for i, is := range e.Issues {
		parts[i] = is.String()
	}
	return "invalid config: " + strings.Join(parts, "; ")
}

// validator collects issues so one load reports all of them.
type validator struct {
	issues []Issue
}

func (v *validator) add(path, format string, args ...any) {
	v.issues = append(v.issues, Issue{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) err() error {
	if len(v.issues) == 0 {
		return nil
	}
	return &ValidationError{Issues: v.issues}
}

// path renders a key path the way TOML (and MetaData.Undecoded) writes it,
// quoting segments that aren't bare keys, e.g. connectors."a.b".
func path(parts ...string) string { return toml.Key(parts).String() }

func (v *validator) config(c *Config) {
	v.server(c.Server)
	v.storage(c.Storage)
	if c.Embedding != nil {
		v.embedding(*c.Embedding)
	}
	if c.Index.RefreshInterval.Duration <= 0 {
		v.add("index.refresh_interval", "must be positive")
	}
	for _, name := range sortedKeys(c.Connectors) {
		v.connector(name, c.Connectors[name])
	}
}

// server enforces the loopback-only bind (ADR 0003, design §9). Only IP
// literals and "localhost" are accepted, so no DNS answer can widen it.
func (v *validator) server(s Server) {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		v.add("server.listen", "must be host:port: %v", err)
		return
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		v.add("server.listen", "port %q must be 1-65535", port)
	}
	if host == "localhost" {
		return
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		v.add("server.listen", "host %q must be a loopback address such as 127.0.0.1", host)
	}
}

func (v *validator) storage(s Storage) {
	switch s.Driver {
	case DriverSQLite:
	case DriverPostgres:
		if s.DSN == "" {
			v.add("storage.dsn", "is required for the postgres driver")
		}
	default:
		v.add("storage.driver", "must be %q or %q, not %q", DriverSQLite, DriverPostgres, s.Driver)
	}
}

func (v *validator) embedding(e Embedding) {
	if e.BaseURL == "" {
		v.add("embedding.base_url", "is required when [embedding] is present")
	} else {
		v.httpURL("embedding.base_url", e.BaseURL)
	}
	if e.Model == "" {
		v.add("embedding.model", "is required when [embedding] is present")
	}
	if e.Dimensions <= 0 {
		v.add("embedding.dimensions", "must be a positive integer")
	}
	v.template("embedding.api_key", e.APIKey)
	if e.Timeout.Duration <= 0 {
		v.add("embedding.timeout", "must be positive")
	}
}

// connector checks the name, the fields each transport allows, templates,
// and auth.
func (v *validator) connector(name string, c Connector) {
	p := func(keys ...string) string { return path(append([]string{"connectors", name}, keys...)...) }

	if !isConnectorName(name) {
		v.add(p(), "connector name must match [a-z0-9][a-z0-9_-]{0,62}")
	}
	switch {
	case c.URL == "" && c.Command == "":
		v.add(p(), "exactly one of url or command is required")
	case c.URL != "" && c.Command != "":
		v.add(p(), "exactly one of url or command is allowed, not both")
	case c.Command != "":
		if len(c.Headers) > 0 {
			v.add(p("headers"), "is allowed only on url connectors")
		}
		if c.Transport != "" {
			v.add(p("transport"), "is allowed only on url connectors")
		}
		if c.Auth != nil {
			v.add(p("auth"), "is allowed only on url connectors")
		}
	default:
		if len(c.Args) > 0 {
			v.add(p("args"), "is allowed only on command (stdio) connectors")
		}
		if len(c.Env) > 0 {
			v.add(p("env"), "is allowed only on command (stdio) connectors")
		}
		if c.Transport != "" && c.Transport != TransportSSE {
			v.add(p("transport"), "must be %q or absent, not %q", TransportSSE, c.Transport)
		}
	}

	// A url with references can only be checked once resolved.
	if v.template(p("url"), c.URL) && c.URL != "" {
		if refs, _ := c.URL.Refs(); len(refs) == 0 {
			v.httpURL(p("url"), string(c.URL))
		}
	}
	for i, a := range c.Args {
		v.template(p("args")+"["+strconv.Itoa(i)+"]", a)
	}
	for _, k := range sortedKeys(c.Env) {
		v.template(p("env", k), c.Env[k])
	}
	for _, k := range sortedKeys(c.Headers) {
		v.template(p("headers", k), c.Headers[k])
	}
	if c.Timeout.Duration <= 0 {
		v.add(p("timeout"), "must be positive")
	}
	if c.Auth != nil && c.Command == "" {
		v.auth(func(key string) string {
			if key == "" {
				return p("auth")
			}
			return p("auth", key)
		}, *c.Auth)
	}
}

// auth applies the ADR 0007 rules. p renders the path of an auth key, or of
// the auth table itself for "".
func (v *validator) auth(p func(key string) string, a Auth) {
	switch a.Type {
	case AuthTypeOAuth:
	case "":
		v.add(p("type"), "is required (%q)", AuthTypeOAuth)
	default:
		v.add(p("type"), "must be %q, not %q", AuthTypeOAuth, a.Type)
	}
	if v.template(p("client_secret"), a.ClientSecret) && a.ClientSecret != "" && a.ClientID == "" {
		v.add(p("client_secret"), "requires client_id")
	}
	if !a.PKCE && a.ClientSecret == "" {
		v.add(p("pkce"), "pkce = false requires client_secret")
	}
	if !a.ResourceIndicator && a.ClientID == "" {
		v.add(p("resource_indicator"), "resource_indicator = false requires client_id")
	}
	if (a.AuthorizationEndpoint == "") != (a.TokenEndpoint == "") {
		v.add(p(""), "authorization_endpoint and token_endpoint must be set together")
	}
	for _, f := range []struct{ key, val string }{
		{"authorization_server", a.AuthorizationServer},
		{"authorization_endpoint", a.AuthorizationEndpoint},
		{"token_endpoint", a.TokenEndpoint},
		{"client_metadata_url", a.ClientMetadataURL},
		{"redirect_uri", a.RedirectURI},
	} {
		if f.val != "" {
			v.httpURL(p(f.key), f.val)
		}
	}
}

// template reports a syntax error in t and returns whether t is well formed.
func (v *validator) template(at string, t Template) bool {
	if _, err := t.Refs(); err != nil {
		v.add(at, "%v", err)
		return false
	}
	return true
}

func (v *validator) httpURL(at, s string) {
	u, err := url.Parse(s)
	if err != nil {
		// A *url.Error quotes the whole URL, and its query may hold a key
		// (design §9). Its cause names the problem without it. A text
		// redactor would miss a URL whose scheme is what's broken.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			v.add(at, "is not a URL: %v", uerr.Err)
		} else {
			v.add(at, "is not a URL")
		}
		return
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		v.add(at, "must be an absolute http or https URL")
	}
}

func isConnectorName(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case (c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Package config decodes, defaults, and validates wayfindr.toml (design §4,
// ADR 0006, ADR 0007), and computes what changed between two configs for the
// daemon's reload loop (design §7.8).
//
// Decoding is strict: unknown keys are errors. ${env:NAME} and ${secret:name}
// templates are checked for syntax at load but stored unresolved; callers
// resolve them through a Resolver each time they need the value.
package config

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/atomicpages/wayfindr/internal/paths"
)

// Defaults from design §4 and prd.md.
const (
	DefaultListen           = "127.0.0.1:7777"
	DefaultDriver           = DriverSQLite
	DefaultRefreshInterval  = time.Hour
	DefaultConnectorTimeout = 120 * time.Second
	DefaultEmbeddingTimeout = 2 * time.Second
)

// Storage drivers.
const (
	DriverSQLite   = "sqlite"
	DriverPostgres = "postgres"
)

// AuthTypeOAuth is the only auth type. API-key auth is a headers table, and
// no auth is an absent auth table (ADR 0006).
const AuthTypeOAuth = "oauth"

// TransportSSE forces the legacy HTTP+SSE transport on a url connector.
const TransportSSE = "sse"

// Config is a decoded, defaulted, and validated wayfindr.toml.
type Config struct {
	Server  Server  `toml:"server"`
	Storage Storage `toml:"storage"`
	// Embedding is nil when the [embedding] table is absent, which means
	// fuzzy-only search.
	Embedding  *Embedding `toml:"embedding"`
	Index      Index      `toml:"index"`
	Connectors Connectors `toml:"connectors"`
}

// Server is the [server] table. Changing it requires a daemon restart.
type Server struct {
	// Listen is a loopback host:port.
	Listen string `toml:"listen"`
}

// Storage is the [storage] table. Changing it requires a daemon restart.
type Storage struct {
	Driver string `toml:"driver"`
	// DSN is a file path for sqlite and a URL for postgres. A leading ~ in a
	// sqlite path is expanded at load (design §4).
	DSN string `toml:"dsn"`
}

// Embedding is the [embedding] table: an OpenAI-compatible /v1/embeddings
// provider.
type Embedding struct {
	BaseURL    string   `toml:"base_url"`
	Model      string   `toml:"model"`
	Dimensions int      `toml:"dimensions"`
	APIKey     Template `toml:"api_key"`
	// Timeout bounds one query-embedding request.
	Timeout Duration `toml:"timeout"`
}

// Index is the [index] table.
type Index struct {
	// RefreshInterval is how often HTTP connectors are re-synced.
	RefreshInterval Duration `toml:"refresh_interval"`
}

// Connectors maps connector name to connector.
type Connectors map[string]Connector

// Connector is one [connectors.<name>] table. Exactly one of URL (HTTP) or
// Command (stdio) is set.
type Connector struct {
	// Name is the table key, the connector's stable identifier.
	Name string `toml:"-"`

	URL       Template            `toml:"url"`
	Headers   map[string]Template `toml:"headers"`
	Transport string              `toml:"transport"`
	// Auth is nil when the connector has no auth table.
	Auth *Auth `toml:"auth"`

	// Command and each element of Args have a leading ~ expanded at load
	// (design §4).
	Command string              `toml:"command"`
	Args    []Template          `toml:"args"`
	Env     map[string]Template `toml:"env"`

	// Timeout bounds one call_tool on this connector.
	Timeout Duration `toml:"timeout"`
}

// IsStdio reports whether the connector is reached by spawning Command.
func (c Connector) IsStdio() bool { return c.Command != "" }

// UsesOAuth reports whether the connector authorizes through the OAuth
// broker: it has an auth table of type oauth. A connector with an API key in
// its headers, or with no auth at all, does not (ADR 0006).
func (c Connector) UsesOAuth() bool { return c.Auth != nil && c.Auth.Type == AuthTypeOAuth }

// Auth is a [connectors.<name>.auth] table (ADR 0007).
type Auth struct {
	Type string `toml:"type"`
	// ClientID, when set, makes this a manual connector.
	ClientID              string   `toml:"client_id"`
	ClientSecret          Template `toml:"client_secret"`
	Scopes                []string `toml:"scopes"`
	AuthorizationServer   string   `toml:"authorization_server"`
	AuthorizationEndpoint string   `toml:"authorization_endpoint"`
	TokenEndpoint         string   `toml:"token_endpoint"`
	ClientMetadataURL     string   `toml:"client_metadata_url"`
	// RedirectURI is empty for the default loopback callback.
	RedirectURI       string `toml:"redirect_uri"`
	PKCE              bool   `toml:"pkce"`
	ValidateIssuer    bool   `toml:"validate_issuer"`
	ResourceIndicator bool   `toml:"resource_indicator"`
}

// IsManual reports whether the connector uses a pre-registered client.
func (a Auth) IsManual() bool { return a.ClientID != "" }

// Duration is a time.Duration written in TOML as a Go duration string
// ("2s", "1h").
type Duration struct{ time.Duration }

// UnmarshalText parses a Go duration string.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("duration must be a Go duration string such as \"30s\": %w", err)
	}
	d.Duration = v
	return nil
}

// MarshalText writes the duration as a Go duration string.
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// Options is what Load and Parse need from the host.
type Options struct {
	// DataDir is the data directory (internal/paths), used for the default
	// sqlite DSN.
	DataDir string
	// HomeDir returns the user's home directory, used to expand a leading ~
	// (design §4). It is called only when a value needs expanding. Nil
	// means no home directory is known.
	HomeDir func() (string, error)
}

// Load reads the config file at path and returns it decoded, defaulted,
// expanded, and validated.
func Load(ctx context.Context, path string, opts Options) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load config %s: %w", path, err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // the path is the user's own config file
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	c, err := Parse(data, opts)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", path, err)
	}
	return c, nil
}

// Parse decodes TOML bytes, applies defaults, expands a leading ~ in paths,
// and validates the result, so validation sees the expanded paths. Unknown
// keys, paths that can't be expanded, and rule violations are reported
// together as a *ValidationError; TOML syntax and type errors are returned
// as decoded.
func Parse(data []byte, opts Options) (*Config, error) {
	var c Config
	md, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&c)
	if err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	var v validator
	for _, k := range md.Undecoded() {
		v.add(k.String(), "unknown key")
	}
	applyDefaults(&c, md, opts.DataDir)
	expandHome(&c, &v, opts.HomeDir)
	v.config(&c)
	if err := v.err(); err != nil {
		return nil, err
	}
	return &c, nil
}

// applyDefaults fills keys the file leaves out. Booleans that default to true
// are checked with md.IsDefined, since a decoded false can't be told apart
// from an absent key otherwise.
func applyDefaults(c *Config, md toml.MetaData, dataDir string) {
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	if c.Storage.Driver == "" {
		c.Storage.Driver = DefaultDriver
	}
	if c.Storage.DSN == "" && c.Storage.Driver == DriverSQLite {
		c.Storage.DSN = paths.Paths{DataDir: dataDir}.DBFile()
	}
	if c.Embedding != nil && !md.IsDefined("embedding", "timeout") {
		c.Embedding.Timeout.Duration = DefaultEmbeddingTimeout
	}
	if !md.IsDefined("index", "refresh_interval") {
		c.Index.RefreshInterval.Duration = DefaultRefreshInterval
	}
	if c.Connectors == nil {
		c.Connectors = Connectors{}
	}
	for name, cn := range c.Connectors {
		cn.Name = name
		if !md.IsDefined("connectors", name, "timeout") {
			cn.Timeout.Duration = DefaultConnectorTimeout
		}
		if cn.Auth != nil {
			for key, field := range map[string]*bool{
				"pkce":               &cn.Auth.PKCE,
				"validate_issuer":    &cn.Auth.ValidateIssuer,
				"resource_indicator": &cn.Auth.ResourceIndicator,
			} {
				if !md.IsDefined("connectors", name, "auth", key) {
					*field = true
				}
			}
		}
		c.Connectors[name] = cn
	}
}

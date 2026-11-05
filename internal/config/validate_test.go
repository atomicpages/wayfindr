package config_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/config"
)

// TestParseValid covers the option snippets prd.md and design §4 mention
// outside the main example; each must parse.
func TestParseValid(t *testing.T) {
	tests := []struct {
		name string
		toml string
	}{
		{"prd: transport sse forces legacy SSE", `
[connectors.old]
url = "https://old.example.com/sse"
transport = "sse"`},
		{"prd: commented-out slack options enabled", `
[connectors.slack]
url = "https://mcp.slack.com/mcp"
[connectors.slack.auth]
type          = "oauth"
client_id     = "1234.5678"
client_secret = "${secret:slack_client_secret}"
scopes        = ["channels:read", "chat:write"]
redirect_uri = "https://abc.ngrok.app/oauth/callback"
validate_issuer = false`},
		{"prd: pkce = false with client_secret", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", client_secret = "${secret:x}", pkce = false }`},
		{"design §4: resource_indicator = false on manual connector", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", resource_indicator = false }`},
		{"design §4: explicit endpoints set together", `
[connectors.x]
url = "https://x.example.com/mcp"
[connectors.x.auth]
type = "oauth"
client_id = "id"
authorization_endpoint = "https://as.example.com/authorize"
token_endpoint = "https://as.example.com/token"`},
		{"design §4: full embedding and storage tables", `
[server]
listen = "localhost:7000"
[storage]
driver = "postgres"
dsn = "postgres://localhost/wayfindr"
[embedding]
base_url = "https://api.example.com/v1"
model = "m"
dimensions = 8
api_key = "${env:EMBED_KEY}"
timeout = "500ms"`},
		{"design §4: connector timeout and IPv6 loopback", `
[server]
listen = "[::1]:7777"
[connectors.a-b_1]
command = "srv"
timeout = "30s"`},
		{"template inside a url", `
[connectors.x]
url = "https://${env:HOST}/mcp"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tt.toml), options()); err != nil {
				t.Fatalf("Parse: %v", err)
			}
		})
	}
}

// TestParseInvalid has one failing case per validation rule (design §4,
// ADR 0006, ADR 0007). Each lists the key paths that must be reported.
func TestParseInvalid(t *testing.T) {
	tests := []struct {
		name  string
		toml  string
		paths []string
	}{
		{"unknown top-level key", `wat = 1`, []string{"wat"}},
		{"unknown connector key", `
[connectors.x]
url = "https://x.example.com/mcp"
urll = "typo"`, []string{"connectors.x.urll"}},
		{"unknown auth key", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", pkce_mode = "s256" }`, []string{"connectors.x.auth.pkce_mode"}},
		{"neither url nor command", `
[connectors.x]
timeout = "1s"`, []string{"connectors.x"}},
		{"both url and command", `
[connectors.x]
url = "https://x.example.com/mcp"
command = "srv"`, []string{"connectors.x"}},
		{"connector name with a dot", `
[connectors."a.b"]
command = "srv"`, []string{`connectors."a.b"`}},
		{"connector name uppercase", `
[connectors.Linear]
command = "srv"`, []string{"connectors.Linear"}},
		{"connector name too long", `
[connectors.a1234567890123456789012345678901234567890123456789012345678901234]
command = "srv"`, []string{"connectors.a1234567890123456789012345678901234567890123456789012345678901234"}},
		{"args on url connector", `
[connectors.x]
url = "https://x.example.com/mcp"
args = ["-v"]`, []string{"connectors.x.args"}},
		{"env on url connector", `
[connectors.x]
url = "https://x.example.com/mcp"
env = { A = "b" }`, []string{"connectors.x.env"}},
		{"headers on stdio connector", `
[connectors.x]
command = "srv"
headers = { A = "b" }`, []string{"connectors.x.headers"}},
		{"transport on stdio connector", `
[connectors.x]
command = "srv"
transport = "sse"`, []string{"connectors.x.transport"}},
		{"auth on stdio connector", `
[connectors.x]
command = "srv"
auth = { type = "oauth" }`, []string{"connectors.x.auth"}},
		{"unknown transport", `
[connectors.x]
url = "https://x.example.com/mcp"
transport = "websocket"`, []string{"connectors.x.transport"}},
		{"url not http(s)", `
[connectors.x]
url = "ftp://x.example.com/mcp"`, []string{"connectors.x.url"}},
		{"auth type missing", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { client_id = "id" }`, []string{"connectors.x.auth.type"}},
		{"auth type unknown", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "basic" }`, []string{"connectors.x.auth.type"}},
		{"ADR 0007: pkce = false without client_secret", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", pkce = false }`, []string{"connectors.x.auth.pkce"}},
		{"ADR 0007: resource_indicator = false without client_id", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", resource_indicator = false }`, []string{"connectors.x.auth.resource_indicator"}},
		{"ADR 0007: authorization_endpoint without token_endpoint", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", authorization_endpoint = "https://as.example.com/authorize" }`,
			[]string{"connectors.x.auth"}},
		{"ADR 0007: token_endpoint without authorization_endpoint", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", token_endpoint = "https://as.example.com/token" }`,
			[]string{"connectors.x.auth"}},
		{"client_secret without client_id", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_secret = "s" }`, []string{"connectors.x.auth.client_secret"}},
		{"redirect_uri not a URL", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", redirect_uri = "/oauth/callback" }`, []string{"connectors.x.auth.redirect_uri"}},
		{"listen on all interfaces", `
[server]
listen = ":7777"`, []string{"server.listen"}},
		{"listen on a non-loopback address", `
[server]
listen = "0.0.0.0:7777"`, []string{"server.listen"}},
		{"listen on a hostname", `
[server]
listen = "example.com:7777"`, []string{"server.listen"}},
		{"listen without port", `
[server]
listen = "127.0.0.1"`, []string{"server.listen"}},
		{"unknown storage driver", `
[storage]
driver = "mysql"`, []string{"storage.driver"}},
		{"postgres without dsn", `
[storage]
driver = "postgres"`, []string{"storage.dsn"}},
		{"embedding table missing required keys", `
[embedding]
timeout = "1s"`, []string{"embedding.base_url", "embedding.model", "embedding.dimensions"}},
		{"embedding dimensions not positive", `
[embedding]
base_url = "http://localhost:11434/v1"
model = "m"
dimensions = -1`, []string{"embedding.dimensions"}},
		{"zero refresh_interval", `
[index]
refresh_interval = "0s"`, []string{"index.refresh_interval"}},
		{"negative connector timeout", `
[connectors.x]
command = "srv"
timeout = "-1s"`, []string{"connectors.x.timeout"}},
		{"unknown template kind", `
[connectors.x]
url = "https://x.example.com/mcp"
headers = { A = "${vault:k}" }`, []string{"connectors.x.headers.A"}},
		{"unterminated template", `
[connectors.x]
command = "srv"
args = ["${env:HOME"]`, []string{"connectors.x.args[0]"}},
		{"empty template name", `
[connectors.x]
command = "srv"
env = { A = "${secret:}" }`, []string{"connectors.x.env.A"}},
		{"bad template in client_secret", `
[connectors.x]
url = "https://x.example.com/mcp"
auth = { type = "oauth", client_id = "id", client_secret = "${secret}" }`,
			[]string{"connectors.x.auth.client_secret"}},
		{"bad template in api_key", `
[embedding]
base_url = "http://localhost:11434/v1"
model = "m"
dimensions = 1
api_key = "${env:BAD-NAME}"`, []string{"embedding.api_key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tt.toml), options())
			var verr *config.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("Parse error = %v, want *config.ValidationError", err)
			}
			var got []string
			for _, is := range verr.Issues {
				got = append(got, is.Path)
			}
			if diff := cmp.Diff(tt.paths, got); diff != "" {
				t.Errorf("issue paths (-want +got):\n%s\nerror: %v", diff, err)
			}
		})
	}
}

// TestParseDurationMustBeString rejects a bare integer duration: design §4
// says durations are Go duration strings.
func TestParseDurationMustBeString(t *testing.T) {
	_, err := config.Parse([]byte("[index]\nrefresh_interval = 3600\n"), options())
	if err == nil {
		t.Fatal("Parse accepted an integer duration")
	}
}

func TestParseSyntaxError(t *testing.T) {
	_, err := config.Parse([]byte("[server\n"), options())
	if err == nil {
		t.Fatal("Parse accepted malformed TOML")
	}
	var verr *config.ValidationError
	if errors.As(err, &verr) {
		t.Errorf("syntax error reported as a validation error: %v", err)
	}
}

// TestParseBadURLOmitsItsQuery keeps a secret in a malformed url's query out
// of the validation error, which is printed and logged (design §9).
func TestParseBadURLOmitsItsQuery(t *testing.T) {
	tests := []struct {
		name, toml, path string
	}{
		{"connector url with a bad port", `
[connectors.x]
url = "https://x.example.com:bad/mcp?key=hunter2"`, "connectors.x.url"},
		{"connector url without a scheme", `
[connectors.x]
url = "://x.example.com/mcp?key=hunter2"`, "connectors.x.url"},
		{"embedding base_url with a control character", `
[embedding]
base_url = "http://localhost:11434/v1?key=hunter2\u007f"
model = "m"
dimensions = 1`, "embedding.base_url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tt.toml), options())
			var verr *config.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("Parse error = %v, want *config.ValidationError", err)
			}
			if len(verr.Issues) != 1 || verr.Issues[0].Path != tt.path {
				t.Fatalf("issues = %+v, want one at %s", verr.Issues, tt.path)
			}
			if msg := err.Error(); strings.Contains(msg, "hunter2") {
				t.Errorf("error %q contains the url's query", msg)
			}
		})
	}
}

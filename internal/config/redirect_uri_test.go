package config_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/config"
)

const tunnelRedirect = "https://abc.ngrok.app/oauth/callback"

// TestServerRedirectURIInheritance covers which connectors take
// server.redirect_uri: only authorization_code connectors that leave
// auth.redirect_uri out. An explicit value, "" included, is kept.
func TestServerRedirectURIInheritance(t *testing.T) {
	c := mustParse(t, `
[server]
redirect_uri = "`+tunnelRedirect+`"

[connectors.inherits]
url  = "https://a.example.com/mcp"
auth = { type = "oauth" }

[connectors.own]
url  = "https://b.example.com/mcp"
auth = { type = "oauth", redirect_uri = "https://cb.example.com/cb" }

[connectors.loopback]
url  = "https://c.example.com/mcp"
auth = { type = "oauth", redirect_uri = "" }

[connectors.device]
url  = "https://d.example.com/mcp"
auth = { type = "oauth", grant = "device_code", client_id = "id" }

[connectors.machine]
url  = "https://e.example.com/mcp"
auth = { type = "oauth", grant = "client_credentials", client_id = "id", client_secret = "${secret:s}", token_endpoint = "https://as.example/token" }

[connectors.apikey]
url     = "https://f.example.com/mcp"
headers = { k = "${env:K}" }
`)

	got := map[string]string{}

	for name, cn := range c.Connectors {
		if cn.Auth != nil {
			got[name] = cn.Auth.RedirectURI
		}
	}

	want := map[string]string{
		"inherits": tunnelRedirect,
		"own":      "https://cb.example.com/cb",
		"loopback": "",
		"device":   "",
		"machine":  "",
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("effective redirect_uri per connector (-want +got):\n%s", diff)
	}

	if c.Connectors["apikey"].Auth != nil {
		t.Errorf("apikey connector got an auth table: %+v", c.Connectors["apikey"].Auth)
	}
}

func TestServerRedirectURIUnsetKeepsDefault(t *testing.T) {
	c := mustParse(t, "[connectors.x]\nurl = \"https://x.example.com/mcp\"\nauth = { type = \"oauth\" }\n")

	if got := c.Connectors["x"].Auth.RedirectURI; got != "" {
		t.Errorf("redirect_uri = %q, want empty (the loopback default)", got)
	}
}

// TestServerRedirectURIInvalid reports a bad value once, at its own key, and
// not again at each connector that would inherit it.
func TestServerRedirectURIInvalid(t *testing.T) {
	for _, u := range []string{"/oauth/callback", "abc.ngrok.app/oauth/callback", "ftp://abc.ngrok.app/cb"} {
		t.Run(u, func(t *testing.T) {
			_, err := config.Parse([]byte(`
[server]
redirect_uri = "`+u+`"

[connectors.x]
url  = "https://x.example.com/mcp"
auth = { type = "oauth" }
`), options())

			var verr *config.ValidationError

			if !errors.As(err, &verr) {
				t.Fatalf("Parse error = %v, want *config.ValidationError", err)
			}

			if len(verr.Issues) != 1 || verr.Issues[0].Path != "server.redirect_uri" {
				t.Errorf("issues = %+v, want one at server.redirect_uri", verr.Issues)
			}
		})
	}
}

// TestDiffServerRedirectURI: changing server.redirect_uri changes the
// connectors that inherit it, and no other, without a restart.
func TestDiffServerRedirectURI(t *testing.T) {
	const conns = `
[connectors.inherits]
url  = "https://a.example.com/mcp"
auth = { type = "oauth" }

[connectors.own]
url  = "https://b.example.com/mcp"
auth = { type = "oauth", redirect_uri = "https://cb.example.com/cb" }
`

	for _, tt := range []struct {
		name, old, new string
	}{
		{"set", conns, "[server]\nredirect_uri = \"" + tunnelRedirect + "\"\n" + conns},
		{"changed", "[server]\nredirect_uri = \"" + tunnelRedirect + "\"\n" + conns, "[server]\nredirect_uri = \"https://x.ts.net/oauth/callback\"\n" + conns},
		{"removed", "[server]\nredirect_uri = \"" + tunnelRedirect + "\"\n" + conns, conns},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := config.Diff(mustParse(t, tt.old), mustParse(t, tt.new))
			want := config.Changes{Changed: []string{"inherits"}, Unchanged: []string{"own"}}

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("Diff (-want +got):\n%s", diff)
			}
		})
	}
}

// TestAppendConnectorInheritsServerRedirectURI: a connector added to a file
// with server.redirect_uri reads back with that URI, and the append doesn't
// refuse it as reading differently than written.
func TestAppendConnectorInheritsServerRedirectURI(t *testing.T) {
	src := "[server]\nredirect_uri = \"" + tunnelRedirect + "\"\n"

	for _, tt := range []struct {
		name string
		auth *config.NewAuth
		want string
	}{
		{"authorization_code", &config.NewAuth{Type: config.AuthTypeOAuth}, tunnelRedirect},
		{"device_code", &config.NewAuth{Type: config.AuthTypeOAuth, Grant: config.GrantDeviceCode, ClientID: "id"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := config.AppendConnector([]byte(src), config.NewConnector{
				Name: "x", URL: "https://x.example.com/mcp", Auth: tt.auth,
			}, options())

			if err != nil {
				t.Fatalf("AppendConnector: %v", err)
			}

			if got := mustParse(t, string(out)).Connectors["x"].Auth.RedirectURI; got != tt.want {
				t.Errorf("redirect_uri = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestEditConnectorUnsetRedirectURIFallsBack: removing a connector's own
// redirect_uri puts it on server.redirect_uri.
func TestEditConnectorUnsetRedirectURIFallsBack(t *testing.T) {
	src := "[server]\nredirect_uri = \"" + tunnelRedirect + "\"\n\n[connectors.x]\nurl = \"https://x.example.com/mcp\"\n\n[connectors.x.auth]\ntype = \"oauth\"\nredirect_uri = \"https://cb.example.com/cb\"\n"

	out, err := config.EditConnector([]byte(src), "x", config.Edit{Unset: []config.Key{{"auth", "redirect_uri"}}}, options())

	if err != nil {
		t.Fatalf("EditConnector: %v", err)
	}

	if got := mustParse(t, string(out.File)).Connectors["x"].Auth.RedirectURI; got != tunnelRedirect {
		t.Errorf("redirect_uri = %q, want %q", got, tunnelRedirect)
	}
}

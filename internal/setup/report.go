package setup

import (
	"fmt"
	"io"
	"strings"

	"github.com/atomicpages/wayfindr/internal/secrets"
)

// Snippet is one harness's config for reaching Wayfindr.
type Snippet struct {
	// Title names the harness, the transport, and where the body goes.
	Title string
	Body  string
}

// Snippets returns the client config for Claude Code, Codex, and Cursor, over
// HTTP and through the stdio shim, for a daemon on listen.
//
// No snippet holds the client token (design §9). The HTTP ones reference
// WAYFINDR_CLIENT_TOKEN through each harness's own mechanism, and the shim
// reads the token itself. Formats, as documented on 2026-11-04:
//
//   - Claude Code: https://code.claude.com/docs/en/mcp — "type": "http" is
//     required for a url entry, and ${VAR} expands in url and headers.
//   - Codex: https://learn.chatgpt.com/docs/extend/mcp?surface=cli —
//     [mcp_servers.<name>] with url and bearer_token_env_var, or command
//     and args.
//   - Cursor: https://cursor.com/docs/context/mcp — ${env:NAME} expands in
//     url and headers; "type": "stdio" for a command entry.
func Snippets(listen string) []Snippet {
	url := "http://" + listen + "/mcp"
	return []Snippet{
		{Title: "Claude Code, HTTP: add to .mcp.json", Body: `{
  "mcpServers": {
    "wayfindr": {
      "type": "http",
      "url": "` + url + `",
      "headers": {
        "Authorization": "Bearer ${` + EnvClientToken + `}"
      }
    }
  }
}`},
		{Title: "Claude Code, stdio: run", Body: "  claude mcp add --scope user --transport stdio wayfindr -- wayfindr stdio"},
		{Title: "Codex, HTTP: add to ~/.codex/config.toml", Body: `[mcp_servers.wayfindr]
url = "` + url + `"
bearer_token_env_var = "` + EnvClientToken + `"`},
		{Title: "Codex, stdio: add to ~/.codex/config.toml", Body: `[mcp_servers.wayfindr]
command = "wayfindr"
args = ["stdio"]`},
		{Title: "Cursor, HTTP: add to ~/.cursor/mcp.json", Body: `{
  "mcpServers": {
    "wayfindr": {
      "url": "` + url + `",
      "headers": {
        "Authorization": "Bearer ${env:` + EnvClientToken + `}"
      }
    }
  }
}`},
		{Title: "Cursor, stdio: add to ~/.cursor/mcp.json", Body: `{
  "mcpServers": {
    "wayfindr": {
      "type": "stdio",
      "command": "wayfindr",
      "args": ["stdio"]
    }
  }
}`},
	}
}

// WriteReport prints what Init found or created, then the harness snippets.
// It never prints the client token or the master key.
func WriteReport(w io.Writer, r Result) error {
	var b strings.Builder
	b.WriteString("Wayfindr is set up.\n\n")
	fmt.Fprintf(&b, "  Config        %s (%s)\n", r.Paths.ConfigFile, createdOrKept(r.ConfigCreated))
	fmt.Fprintf(&b, "  Data dir      %s\n", r.Paths.DataDir)
	fmt.Fprintf(&b, "  Master key    %s\n", keySourceLabel(r))
	fmt.Fprintf(&b, "  Client token  %s (%s)\n", r.Paths.ClientTokenFile(), createdOrKept(r.TokenCreated))
	if r.TokenFromEnv {
		fmt.Fprintf(&b, "                %s is set and takes precedence over this file.\n", EnvClientToken)
	}
	fmt.Fprintf(&b, `
Connect a client
----------------

Each harness can reach Wayfindr over HTTP or through the stdio shim.

HTTP needs a running daemon (wayfindr serve) and reads the client token
from %[1]s, which must be set where the harness runs:

  export %[1]s="$(cat %[2]s)"

The stdio shim (wayfindr stdio) reads the token itself and starts the
daemon if it is not running. It needs wayfindr on the harness's PATH. Use
it when the harness does not inherit your shell's environment.
`, EnvClientToken, shellQuote(r.Paths.ClientTokenFile()))
	for _, s := range Snippets(r.Listen) {
		fmt.Fprintf(&b, "\n%s\n%s\n", s.Title, s.Body)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write init report: %w", err)
	}
	return nil
}

func createdOrKept(created bool) string {
	if created {
		return "created"
	}
	return "kept"
}

func keySourceLabel(r Result) string {
	switch r.KeySource {
	case secrets.SourceEnv:
		return secrets.EnvSecretKey
	case secrets.SourceKeychain:
		return "OS keychain"
	case secrets.SourceFile:
		return "key file " + r.Paths.KeyFile()
	default:
		return string(r.KeySource)
	}
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

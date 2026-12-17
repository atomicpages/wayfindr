package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// addOnTerminal runs `connector add args...` with stdin on a
// pseudo-terminal, typed already holding every answer. Typing all of it
// ahead also checks that the questions leave the later answers, the secret
// values among them, for the prompts that read them.
func addOnTerminal(t *testing.T, host Host, typed string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	keys, tty := openTerminal(t)
	host.Stdin = tty

	if _, err := keys.WriteString(typed); err != nil {
		t.Fatalf("type %q: %v", typed, err)
	}

	var out, errOut bytes.Buffer
	done := make(chan int)

	go func() { done <- RunWith(append([]string{"connector", "add"}, args...), &out, &errOut, host) }()

	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		// End the input, so a question still waiting returns and the
		// terminal can close.
		_, _ = keys.WriteString("\n\x04")
		<-done
		t.Fatalf("connector add did not exit within 10s; stderr %q", errOut.String())
	}

	return out.String(), errOut.String(), code
}

// TestGuidedConnectorAddWithAHeaderSecret: asked on a terminal, an API key
// in a header is written and stored as --secret-header would, and the value
// typed at the no-echo prompt is never shown. A choice off the menu is
// asked again.
func TestGuidedConnectorAddWithAHeaderSecret(t *testing.T) {
	st := &fakeStore{tools: map[string]int{"github": 38}}
	addr := adminDaemonOver(t, &fakeUpstreams{states: []upstream.ConnectorStatus{
		{Connector: "github", State: upstream.StateReady},
	}}, st, admin.ConfigState{Connectors: []string{"github"}})
	host, path, before := connectorHost(t, addr)

	// name, URL, a wrong choice, the header choice, the default header
	// name, the default yes, the secret value.
	typed := "github\nhttps://api.githubcopilot.com/mcp/\n9\n3\n\n\nghp_s3cret\n"
	stdout, stderr, code := addOnTerminal(t, host, typed)

	if code != 0 {
		t.Fatalf("exit code = %d; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(map[string]string{"github_authorization": "ghp_s3cret"}, st.stored()); diff != "" {
		t.Errorf("secrets the daemon stored (-want +got):\n%s", diff)
	}

	wantOut := "Stored secret github_authorization.\nAdded connector github.\ngithub is ready (38 tools).\n"

	if diff := cmp.Diff(wantOut, stdout); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}

	wantFile := before + `
[connectors.github]
url = "https://api.githubcopilot.com/mcp/"
[connectors.github.headers]
Authorization = "${secret:github_authorization}"
`

	if diff := cmp.Diff(wantFile, readFile(t, path)); diff != "" {
		t.Errorf("file (-want +got):\n%s", diff)
	}

	for _, want := range []string{
		"Answer 1, 2, 3, or 4.",
		"This runs:\n  wayfindr connector add github --url https://api.githubcopilot.com/mcp/ --secret-header Authorization\n",
		"Value for header Authorization: ",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to hold %q", stderr, want)
		}
	}

	if strings.Contains(stdout+stderr, "s3cret") {
		t.Error("the output echoes the secret value")
	}
}

// TestGuidedConnectorAddDetectsOAuthAsTheFlagsDo: the default sign-in
// choice writes what `connector add <name> --url <url>` writes.
func TestGuidedConnectorAddDetectsOAuthAsTheFlagsDo(t *testing.T) {
	as := fakeas.Start(t)

	flagsHost, flagsPath, _ := connectorHost(t, "127.0.0.1:1")
	wantOut, stderr, code := run(t, flagsHost, "connector", "add", "acme", "--url", as.ResourceURL, "--no-wait")

	if code != 0 {
		t.Fatalf("flags: exit code = %d; stderr: %s", code, stderr)
	}

	host, path, _ := connectorHost(t, "127.0.0.1:1")
	stdout, stderr, code := addOnTerminal(t, host, as.ResourceURL+"\n\n\n", "acme", "--no-wait")

	if code != 0 {
		t.Fatalf("guided: exit code = %d; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(wantOut, stdout); diff != "" {
		t.Errorf("stdout, flags (-) and guided (+):\n%s", diff)
	}

	if diff := cmp.Diff(readFile(t, flagsPath), readFile(t, path)); diff != "" {
		t.Errorf("file, flags (-) and guided (+):\n%s", diff)
	}

	if want := "wayfindr connector add acme --url " + as.ResourceURL + " --no-wait\n"; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want the command line %q", stderr, want)
	}
}

// TestGuidedConnectorAddACommand: a command is split on spaces, each
// argument is shown as typed, with a note that no shell expands $HOME,
// and its secret environment variable is stored.
func TestGuidedConnectorAddACommand(t *testing.T) {
	st := &fakeStore{tools: map[string]int{"fs": 4}}
	addr := adminDaemonOver(t, &fakeUpstreams{states: []upstream.ConnectorStatus{
		{Connector: "fs", State: upstream.StateReady},
	}}, st, admin.ConfigState{Connectors: []string{"fs"}})
	host, path, before := connectorHost(t, addr)

	typed := "fs\nnpx  -y @modelcontextprotocol/server-filesystem $HOME/code\nAPI_KEY\ny\nk3y\n"
	stdout, stderr, code := addOnTerminal(t, host, typed)

	if code != 0 {
		t.Fatalf("exit code = %d; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(map[string]string{"fs_api_key": "k3y"}, st.stored()); diff != "" {
		t.Errorf("secrets the daemon stored (-want +got):\n%s", diff)
	}

	if want := "Added connector fs.\n"; !strings.Contains(stdout, want) {
		t.Errorf("stdout = %q, want it to hold %q", stdout, want)
	}

	wantFile := before + `
[connectors.fs]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "$HOME/code"]
[connectors.fs.env]
API_KEY = "${secret:fs_api_key}"
`

	if diff := cmp.Diff(wantFile, readFile(t, path)); diff != "" {
		t.Errorf("file (-want +got):\n%s", diff)
	}

	wantReview := `
This runs:
  wayfindr connector add fs --secret-env API_KEY -- npx -y @modelcontextprotocol/server-filesystem '$HOME/code'
Wayfindr will run npx with these arguments:
  -y
  @modelcontextprotocol/server-filesystem
  $HOME/code
No shell reads them: $VAR, quotes, and backslashes stay as typed; in an argument, write ${env:NAME} for a variable.
`

	if !strings.Contains(stderr, wantReview) {
		t.Errorf("stderr = %q, want the review %q", stderr, wantReview)
	}
}

// TestGuidedConnectorAddChangesNothingUnlessFinished: answering no at the
// review, or ending the input early, leaves the file as it was and asks
// no server anything.
func TestGuidedConnectorAddChangesNothingUnlessFinished(t *testing.T) {
	tests := []struct {
		name, typed string
		wantCode    int
		wantErr     string
	}{
		{"no at the review", "acme\nhttps://mcp.acme.test/mcp\n\nn\n", 0, "Nothing changed.\n"},
		{"end of input", "acme\n\x04", 1, "the input ended before the last answer, so nothing was added"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, path, before := connectorHost(t, "127.0.0.1:1")
			stdout, stderr, code := addOnTerminal(t, host, tt.typed)

			if code != tt.wantCode || stdout != "" || !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("exit code %d, stdout %q, stderr %q; want code %d, no stdout, stderr holding %q",
					code, stdout, stderr, tt.wantCode, tt.wantErr)
			}

			if diff := cmp.Diff(before, readFile(t, path)); diff != "" {
				t.Errorf("file (-want +got):\n%s", diff)
			}
		})
	}
}

// TestConnectorAddAsksOnlyOnATerminalWithoutFlags: off a terminal, or with
// a flag other than --no-wait, nothing is asked and the command line's
// errors stand.
func TestConnectorAddAsksOnlyOnATerminalWithoutFlags(t *testing.T) {
	t.Run("off a terminal", func(t *testing.T) {
		host, _, _ := connectorHost(t, "127.0.0.1:1")
		host.Stdin = strings.NewReader("acme\n")
		_, stderr, code := run(t, host, "connector", "add")

		if code == 0 || !strings.Contains(stderr, "give the connector's name") || strings.Contains(stderr, "Connector name:") {
			t.Errorf("exit code %d, stderr %q; want the name asked for, not a question", code, stderr)
		}
	})

	t.Run("a flag on a terminal", func(t *testing.T) {
		host, _, _ := connectorHost(t, "127.0.0.1:1")
		_, stderr, code := addOnTerminal(t, host, "", "acme", "--timeout", "5m")

		if code == 0 || !strings.Contains(stderr, "give --url <url> for an HTTP connector") || strings.Contains(stderr, "Server URL") {
			t.Errorf("exit code %d, stderr %q; want the --url error, not a question", code, stderr)
		}
	})

	t.Run("a command after -- without a name", func(t *testing.T) {
		host, _, _ := connectorHost(t, "127.0.0.1:1")
		_, stderr, code := run(t, host, "connector", "add", "--", "npx", "server")

		if code == 0 || !strings.Contains(stderr, "give the connector's name before --") {
			t.Errorf("exit code %d, stderr %q; want the name asked for before --", code, stderr)
		}
	})
}

// TestGuidedConnectorAddWithAnOAuthClient: the OAuth choice with a client
// ID, a secret, and comma-separated scopes writes and stores what the same
// flags do, and the review prints those flags.
func TestGuidedConnectorAddWithAnOAuthClient(t *testing.T) {
	// added is the table add appended: each daemon listens on its own
	// port, which the files' [server] tables hold.
	daemon := func() (Host, func() string, *fakeStore) {
		st := &fakeStore{tools: map[string]int{"gmail": 3}}
		addr := adminDaemonOver(t, &fakeUpstreams{states: []upstream.ConnectorStatus{
			{Connector: "gmail", State: upstream.StateReady},
		}}, st, admin.ConfigState{Connectors: []string{"gmail"}})
		host, path, before := connectorHost(t, addr)
		added := func() string { return strings.TrimPrefix(readFile(t, path), before) }

		return host, added, st
	}

	flagsHost, flagsAdded, flagsStore := daemon()
	flagsHost.Stdin = strings.NewReader("cl1ent-s3cret\n")
	_, stderr, code := run(t, flagsHost, "connector", "add", "gmail", "--url", "https://gmail.test/mcp",
		"--client-id", "my-client", "--client-secret", "--scope", "read", "--scope", "write")

	if code != 0 {
		t.Fatalf("flags: exit code = %d; stderr: %s", code, stderr)
	}

	host, added, st := daemon()
	typed := "gmail\nhttps://gmail.test/mcp\n2\nmy-client\ny\nread,write\n\ncl1ent-s3cret\n"
	_, stderr, code = addOnTerminal(t, host, typed)

	if code != 0 {
		t.Fatalf("guided: exit code = %d; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(flagsAdded(), added()); diff != "" {
		t.Errorf("table added, flags (-) and guided (+):\n%s", diff)
	}

	if diff := cmp.Diff(flagsStore.stored(), st.stored()); diff != "" {
		t.Errorf("stored secrets, flags (-) and guided (+):\n%s", diff)
	}

	want := "wayfindr connector add gmail --url https://gmail.test/mcp --client-id my-client --client-secret --scope read --scope write\n"

	if !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want the command line %q", stderr, want)
	}
}

// TestGuidedConnectorAddAsksAgain: a bad or taken name, a header name with
// a colon, and a typo at the review are asked again, saying why; the no
// sign-in choice then writes what --no-oauth does.
func TestGuidedConnectorAddAsksAgain(t *testing.T) {
	flagsHost, flagsPath, _ := connectorHost(t, "127.0.0.1:1")

	if _, stderr, code := run(t, flagsHost, "connector", "add", "plain", "--url", "https://plain.test/mcp", "--no-oauth", "--no-wait"); code != 0 {
		t.Fatalf("flags: exit code = %d; stderr: %s", code, stderr)
	}

	host, path, _ := connectorHost(t, "127.0.0.1:1")
	typed := "linear\nBad Name\nplain\nhttps://plain.test/mcp\n4\nyy\nyes\n"
	_, stderr, code := addOnTerminal(t, host, typed, "--no-wait")

	if code != 0 {
		t.Fatalf("guided: exit code = %d; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(readFile(t, flagsPath), readFile(t, path)); diff != "" {
		t.Errorf("file, flags (-) and guided (+):\n%s", diff)
	}

	for _, want := range []string{
		"  linear already exists; change it with `wayfindr connector edit linear`",
		"  a connector name must match ",
		"  answer y or n\n",
		"wayfindr connector add plain --url https://plain.test/mcp --no-oauth --no-wait\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to hold %q", stderr, want)
		}
	}

	t.Run("a header name with a colon", func(t *testing.T) {
		host, _, _ := connectorHost(t, "127.0.0.1:1")
		_, stderr, _ := addOnTerminal(t, host, "exa\nhttps://exa.test/mcp\n3\nx-api-key:\nx-api-key\nn\n")

		if !strings.Contains(stderr, "  give the header's name alone") || !strings.Contains(stderr, "--secret-header x-api-key\n") {
			t.Errorf("stderr = %q, want the colon refused and x-api-key taken", stderr)
		}
	})

	t.Run("a taken name given", func(t *testing.T) {
		host, takenPath, before := connectorHost(t, "127.0.0.1:1")
		_, stderr, code := addOnTerminal(t, host, "", "linear")

		if code == 0 || !strings.Contains(stderr, "linear already exists") || strings.Contains(stderr, "Server URL") {
			t.Errorf("exit code %d, stderr %q; want the taken name refused before any question", code, stderr)
		}

		if diff := cmp.Diff(before, readFile(t, takenPath)); diff != "" {
			t.Errorf("file (-want +got):\n%s", diff)
		}
	})
}

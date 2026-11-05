package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

const testToken = "wf_test-token"

// writeStatusHost writes the config, naming listen as the daemon's address,
// and the client token into the test host rooted at root.
func writeStatusHost(t *testing.T, root, listen string) {
	t.Helper()
	cfg := filepath.Join(root, "config", "wayfindr", "wayfindr.toml")
	token := filepath.Join(root, "data", "wayfindr", "client-token")
	for _, f := range []struct{ path, data string }{
		{cfg, fmt.Sprintf("[server]\nlisten = %q\n", listen)},
		{token, testToken + "\n"},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte(f.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// statusDaemon serves a daemon whose status has a ready connector, one
// that needs auth, an orphaned credential, and a config error; the table
// it prints is statusTable.
func statusDaemon(t *testing.T) string {
	t.Helper()
	since := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	return adminDaemonOver(t,
		&fakeUpstreams{states: []upstream.ConnectorStatus{
			{Connector: "github", State: upstream.StateReady, Since: since},
			{Connector: "linear", State: upstream.StateNeedsAuth, Since: since, Reason: "no credential",
				Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential, Link: "http://127.0.0.1:7777/auth/linear"},
		}},
		&fakeStore{
			tools: map[string]int{"github": 12},
			syncs: map[string]store.SyncRecord{"github": {At: time.Date(2026, 11, 4, 10, 5, 0, 0, time.UTC)}},
			creds: []string{"linear", "old"},
		},
		admin.ConfigState{
			Connectors:  []string{"github", "linear"},
			ConfigError: "load config wayfindr.toml: connectors.x.url: must be an absolute URL",
		})
}

const statusTable = `CONNECTOR  STATE       TOOLS  LAST SYNC
github     ready       12     2026-11-04T10:05:00Z
linear     needs_auth  0      never

linear: The connector has not been authorized yet.
  Open the link to authorize it.
  http://127.0.0.1:7777/auth/linear

Orphaned credentials (connectors no longer in the config): old
  Remove each with ` + "`wayfindr auth revoke <connector>`" + `.

Config error: the daemon keeps running its last good config.
  load config wayfindr.toml: connectors.x.url: must be an absolute URL
`

// sampleStatus has a connector in every situation the output renders.
func sampleStatus() admin.Status {
	since := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	synced := time.Date(2026, 11, 4, 10, 5, 0, 0, time.UTC)
	expires := time.Date(2026, 11, 4, 11, 0, 0, 0, time.UTC)
	return admin.Status{
		Connectors: []admin.Connector{
			{
				Name: "files", State: upstream.StateUnreachable, Since: since,
				Advice: &admin.Advice{
					Summary: "The upstream refused the connection.",
					Action:  "Check that the server is running at the connector's url. Wayfindr reconnects on the next call.",
				},
				LastSync: &admin.Sync{At: synced, Error: "connection refused"},
			},
			{
				Name: "github", State: upstream.StateReady, Since: since, Tools: 12,
				LastSync: &admin.Sync{At: synced}, TokenExpiresAt: &expires,
			},
			{
				Name: "linear", State: upstream.StateNeedsAuth, Since: since,
				Advice: &admin.Advice{
					Summary: "The connector has not been authorized yet.",
					Action:  "Open the link to authorize it.",
					Link:    "http://127.0.0.1:7777/auth/linear",
				},
			},
			{
				Name: "notes", State: upstream.StateUnreachable, Since: since,
				Advice: &admin.Advice{
					Summary: "The upstream cannot be reached.",
					Action:  "Check that it is running and the network. Wayfindr reconnects on the next call.",
				},
			},
			{
				Name: "search", State: upstream.StateStarting, Since: since,
				Advice: &admin.Advice{Summary: "The connector is still connecting.", Action: "Try again in a moment."},
			},
		},
		OrphanedCredentials: []string{"old", "older"},
		ConfigError:         "load config wayfindr.toml: connectors.x.url: must be an absolute URL",
	}
}

// The goldens pin how a Status renders, every situation included. The
// renderers get sampleStatus directly: the daemon does not fill
// token_expires_at yet (wayfindr-141). The tests below run the command
// against the admin API.
func TestStatusOutputMatchesGolden(t *testing.T) {
	for _, tt := range []struct {
		name   string
		write  func(io.Writer, admin.Status) error
		golden string
	}{
		{"table", writeStatusTable, "status.golden"},
		{"json", writeStatusJSON, "status.json.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer

			if err := tt.write(&stdout, sampleStatus()); err != nil {
				t.Fatal(err)
			}

			want, err := os.ReadFile(filepath.Join("testdata", tt.golden))
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(string(want), stdout.String()); diff != "" {
				t.Errorf("output differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

func TestStatusPrintsWhatTheDaemonReports(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, statusDaemon(t))
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status"}, &stdout, &stderr, host)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	if diff := cmp.Diff(statusTable, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func TestStatusJSONPrintsTheDaemonsStatus(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, statusDaemon(t))
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status", "--json"}, &stdout, &stderr, host)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	var got admin.Status
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not a Status: %v\n%s", err, stdout.String())
	}
	names := []string{}
	for _, c := range got.Connectors {
		names = append(names, c.Name)
	}
	if diff := cmp.Diff([]string{"github", "linear"}, names); diff != "" {
		t.Errorf("connectors (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"old"}, got.OrphanedCredentials); diff != "" {
		t.Errorf("orphaned credentials (-want +got):\n%s", diff)
	}
}

// A config the daemon can't load is when status matters most: the daemon
// keeps running its last good config and reports the error, so status reads
// only the listen address from the broken file.
func TestStatusWorksWhenTheConfigFileIsInvalid(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, statusDaemon(t))
	cfg := filepath.Join(root, "config", "wayfindr", "wayfindr.toml")
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // inside the test's temp dir
	if err != nil {
		t.Fatal(err)
	}
	// An unknown key and a connector that fails validation.
	if _, err := f.WriteString("bogus = 1\n[connectors.x]\nurl = \"not a url\"\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status"}, &stdout, &stderr, host)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	if diff := cmp.Diff(statusTable, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

// A file that doesn't parse has no listen address to trust, so status asks
// for the file to be fixed, and says whether a daemon still answers on the
// default address.
func TestStatusOnAConfigSyntaxErrorSuggestsFixingTheFile(t *testing.T) {
	for _, tt := range []struct {
		name    string
		running bool
	}{
		{"daemon running on the default address", true},
		{"no daemon", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host, root := testHost(t)
			writeStatusHost(t, root, "127.0.0.1:7777")
			cfg := filepath.Join(root, "config", "wayfindr", "wayfindr.toml")
			if err := os.WriteFile(cfg, []byte("[server\nlisten = \"127.0.0.1:7777\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var dialed []string
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/healthz" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, `{"version":"dev"}`)
			}))
			t.Cleanup(daemon.Close)
			host.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialed = append(dialed, addr)
				if !tt.running {
					return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("connection refused")}
				}
				var d net.Dialer
				return d.DialContext(ctx, network, daemon.Listener.Addr().String())
			}
			var stdout, stderr bytes.Buffer

			code := RunWith([]string{"status"}, &stdout, &stderr, host)

			if code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}
			if diff := cmp.Diff([]string{"127.0.0.1:7777"}, dialed); diff != "" {
				t.Errorf("dialed (-want +got):\n%s", diff)
			}
			msg := stderr.String()
			for _, want := range []string{cfg, "Fix the config file"} {
				if !strings.Contains(msg, want) {
					t.Errorf("stderr = %q, want it to contain %q", msg, want)
				}
			}
			const stillRunning = "The daemon is still running on 127.0.0.1:7777 with its last good config."
			if got := strings.Contains(msg, stillRunning); got != tt.running {
				t.Errorf("stderr = %q; mentions %q = %v, want %v", msg, stillRunning, got, tt.running)
			}
		})
	}
}

func TestStatusWithNoConnectorsSaysSo(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, adminDaemonOver(t, &fakeUpstreams{}, &fakeStore{}, admin.ConfigState{}))
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status"}, &stdout, &stderr, host)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	if diff := cmp.Diff("No connectors are configured.\n", stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func TestStatusWhenTheDaemonIsNotRunningSuggestsStartingIt(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	host, root := testHost(t)
	writeStatusHost(t, root, addr)
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status"}, &stdout, &stderr, host)

	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
	}
	msg := stderr.String()
	for _, want := range []string{"daemon is not running", addr, "`wayfindr serve`", "`wayfindr service install`"} {
		if !strings.Contains(msg, want) {
			t.Errorf("stderr = %q, want it to contain %q", msg, want)
		}
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

func TestStatusReportsAnAdminAPIRefusal(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, statusDaemon(t))
	// A token the daemon does not accept.
	tokenFile := filepath.Join(root, "data", "wayfindr", "client-token")
	if err := os.WriteFile(tokenFile, []byte("wf_wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"status"}, &stdout, &stderr, host)

	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
	}
	if msg := stderr.String(); !strings.Contains(msg, "401") || !strings.Contains(msg, "unauthorized") {
		t.Errorf("stderr = %q, want the status code and the daemon's message", msg)
	}
}

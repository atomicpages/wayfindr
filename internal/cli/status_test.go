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

// fakeDaemon serves s as GET /admin/status to requests that carry the test
// client token, and returns its host:port.
func fakeDaemon(t *testing.T, s admin.Status) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/admin/status" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// sampleStatus has a connector in every situation the output renders.
func sampleStatus() admin.Status {
	since := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	synced := time.Date(2026, 11, 4, 10, 5, 0, 0, time.UTC)
	expires := time.Date(2026, 11, 4, 11, 0, 0, 0, time.UTC)
	return admin.Status{
		Connectors: []admin.Connector{
			{
				Name: "files", State: upstream.StateUnreachable, Since: since,
				Reason: "dial tcp 127.0.0.1:9: connection refused", Kind: upstream.KindUnreachable, Case: upstream.CaseConnectRefused,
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
				Reason: "no credential", Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential,
				Advice: &admin.Advice{
					Summary: "The connector has not been authorized yet.",
					Action:  "Open the link to authorize it.",
					Link:    "http://127.0.0.1:7777/auth/linear",
				},
			},
			{Name: "notes", State: upstream.StateUnreachable, Since: since, Reason: "connect: i/o timeout"},
			{Name: "search", State: upstream.StateStarting, Since: since},
		},
		OrphanedCredentials: []string{"old", "older"},
		ConfigError:         "load config wayfindr.toml: connectors.x.url: must be an absolute URL",
	}
}

func TestStatusOutputMatchesGolden(t *testing.T) {
	for _, tt := range []struct {
		name   string
		args   []string
		golden string
	}{
		{"table", []string{"status"}, "status.golden"},
		{"json", []string{"status", "--json"}, "status.json.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host, root := testHost(t)
			writeStatusHost(t, root, fakeDaemon(t, sampleStatus()))
			var stdout, stderr bytes.Buffer

			code := RunWith(tt.args, &stdout, &stderr, host)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
			}
			want, err := os.ReadFile(filepath.Join("testdata", tt.golden))
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(string(want), stdout.String()); diff != "" {
				t.Errorf("stdout differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

// A config the daemon can't load is when status matters most: the daemon
// keeps running its last good config and reports the error, so status reads
// only the listen address from the broken file.
func TestStatusWorksWhenTheConfigFileIsInvalid(t *testing.T) {
	host, root := testHost(t)
	writeStatusHost(t, root, fakeDaemon(t, sampleStatus()))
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
	want, err := os.ReadFile(filepath.Join("testdata", "status.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string(want), stdout.String()); diff != "" {
		t.Errorf("stdout differs from testdata/status.golden (-want +got):\n%s", diff)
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
	writeStatusHost(t, root, fakeDaemon(t, admin.Status{Connectors: []admin.Connector{}, OrphanedCredentials: []string{}}))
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
	writeStatusHost(t, root, fakeDaemon(t, sampleStatus()))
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

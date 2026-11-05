package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// secretDaemon answers PUT /admin/secrets/{name} with resp, for requests
// that carry the test client token, and records each body's value in got.
func secretDaemon(t *testing.T, resp func(name string) admin.SecretSet, got *[]string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /admin/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body admin.SecretValue
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		*got = append(*got, body.Value)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp(r.PathValue("name")))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestSecretSetSendsPipedStdinAndReportsTheRetriedConnectors(t *testing.T) {
	resp := func(name string) admin.SecretSet {
		return admin.SecretSet{Name: name, Retried: []admin.Retried{
			{Name: "github", State: upstream.StateNeedsAuth, Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential,
				Advice: &admin.Advice{
					Summary: "The connector has not been authorized yet.",
					Action:  "Open the link to authorize it.",
					Link:    "http://127.0.0.1:7777/auth/github",
				}},
			{Name: "linear", State: upstream.StateReady},
		}}
	}
	for _, tt := range []struct {
		name, stdin, want string
	}{
		{"one trailing newline is trimmed", "s3cret\n", "s3cret"},
		{"a CRLF is trimmed", "s3cret\r\n", "s3cret"},
		{"only one newline is trimmed", "s3cret\n\n", "s3cret\n"},
		{"no newline", "s3cret", "s3cret"},
		{"inner spaces are kept", " s3 cret \n", " s3 cret "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			host, root := testHost(t)
			writeStatusHost(t, root, secretDaemon(t, resp, &got))
			host.Stdin = strings.NewReader(tt.stdin)
			var stdout, stderr bytes.Buffer

			code := RunWith([]string{"secret", "set", "tok"}, &stdout, &stderr, host)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
			}
			if diff := cmp.Diff([]string{tt.want}, got); diff != "" {
				t.Errorf("values the daemon received (-want +got):\n%s", diff)
			}
			want := `Secret tok set.
github: The connector has not been authorized yet.
  Open the link to authorize it.
  http://127.0.0.1:7777/auth/github
linear is ready.
`
			if diff := cmp.Diff(want, stdout.String()); diff != "" {
				t.Errorf("stdout (-want +got):\n%s", diff)
			}
			if strings.Contains(stdout.String()+stderr.String(), "s3") {
				t.Errorf("the output echoes the value")
			}
		})
	}
}

func TestSecretSetWithNoConnectorWaitingSaysWhenItTakesEffect(t *testing.T) {
	var got []string
	host, root := testHost(t)
	writeStatusHost(t, root, secretDaemon(t, func(name string) admin.SecretSet {
		return admin.SecretSet{Name: name, Retried: []admin.Retried{}}
	}, &got))
	host.Stdin = strings.NewReader("v\n")
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"secret", "set", "tok"}, &stdout, &stderr, host)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	want := "Secret tok set. Connectors that use it pick it up on their next connect.\n"
	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

func TestSecretSetRefusesBeforeCallingTheDaemon(t *testing.T) {
	for _, tt := range []struct {
		name, secret, stdin, wantErr string
	}{
		{"empty value", "tok", "", "empty"},
		{"only a newline", "tok", "\n", "empty"},
		{"name outside the grammar", "tok!", "v\n", "[A-Za-z0-9][A-Za-z0-9_.-]*"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			host, root := testHost(t)
			writeStatusHost(t, root, secretDaemon(t, func(name string) admin.SecretSet { return admin.SecretSet{Name: name} }, &got))
			host.Stdin = strings.NewReader(tt.stdin)
			var stdout, stderr bytes.Buffer

			code := RunWith([]string{"secret", "set", tt.secret}, &stdout, &stderr, host)

			if code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.wantErr)
			}
			if len(got) != 0 {
				t.Errorf("the daemon received %d values, want none", len(got))
			}
		})
	}
}

func TestSecretSetWhenTheDaemonIsNotRunningSuggestsStartingIt(t *testing.T) {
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
	host.Stdin = strings.NewReader("v\n")
	var stdout, stderr bytes.Buffer

	code := RunWith([]string{"secret", "set", "tok"}, &stdout, &stderr, host)

	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
	}
	if msg := stderr.String(); !strings.Contains(msg, "daemon is not running") || !strings.Contains(msg, "`wayfindr serve`") {
		t.Errorf("stderr = %q, want the not-running message", msg)
	}
}

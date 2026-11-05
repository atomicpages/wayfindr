package cli

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// secretDaemon serves a daemon on which github and linear wait on secret
// tok; setting it leaves github needing auth and linear ready. Values the
// daemon stores land in the returned store as they were sent.
func secretDaemon(t *testing.T) (string, *fakeStore) {
	t.Helper()
	waiting := func(c string) upstream.ConnectorStatus {
		return upstream.ConnectorStatus{Connector: c, State: upstream.StateAuthError, Reason: "secret:tok is not set",
			Kind: upstream.KindMissingValue, Case: upstream.CaseSecret, Ref: "secret:tok"}
	}
	st := &fakeStore{}
	addr := adminDaemonOver(t, &fakeUpstreams{
		states: []upstream.ConnectorStatus{waiting("github"), waiting("linear")},
		after: map[string]upstream.ConnectorStatus{
			"github": {Connector: "github", State: upstream.StateNeedsAuth, Reason: "no credential",
				Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential, Link: "http://127.0.0.1:7777/auth/github"},
			"linear": {Connector: "linear", State: upstream.StateReady},
		},
	}, st, admin.ConfigState{Connectors: []string{"github", "linear"}})
	return addr, st
}

func TestSecretSetSendsPipedStdinAndReportsTheRetriedConnectors(t *testing.T) {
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
			addr, st := secretDaemon(t)
			host, root := testHost(t)
			writeStatusHost(t, root, addr)
			host.Stdin = strings.NewReader(tt.stdin)
			var stdout, stderr bytes.Buffer

			code := RunWith([]string{"secret", "set", "tok"}, &stdout, &stderr, host)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
			}
			if diff := cmp.Diff(map[string]string{"tok": tt.want}, st.stored()); diff != "" {
				t.Errorf("secrets the daemon stored (-want +got):\n%s", diff)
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
	host, root := testHost(t)
	writeStatusHost(t, root, adminDaemonOver(t, &fakeUpstreams{}, &fakeStore{}, admin.ConfigState{}))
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
			addr, st := secretDaemon(t)
			host, root := testHost(t)
			writeStatusHost(t, root, addr)
			host.Stdin = strings.NewReader(tt.stdin)
			var stdout, stderr bytes.Buffer

			code := RunWith([]string{"secret", "set", tt.secret}, &stdout, &stderr, host)

			if code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.wantErr)
			}
			if got := st.stored(); len(got) != 0 {
				t.Errorf("the daemon stored %d secrets, want none", len(got))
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

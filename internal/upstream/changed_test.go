package upstream_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/resolve"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// secretStore is a store with the local user, and a sealer under the
// current master key, for tests that store secrets the resolver opens.
type secretStore struct {
	st     store.Store
	user   string
	sealer *secrets.Sealer
}

func newSecretStore(t *testing.T) secretStore {
	t.Helper()
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "wayfindr.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	user, err := st.EnsureUser(t.Context())
	if err != nil {
		t.Fatalf("ensure user: %v", err)
	}
	sealer, err := secrets.NewSealer([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("new sealer: %v", err)
	}
	return secretStore{st: st, user: user, sealer: sealer}
}

// put stores value as secret name, sealed by sealer.
func (s secretStore) put(t *testing.T, sealer *secrets.Sealer, name, value string) {
	t.Helper()
	if err := s.st.PutSecret(t.Context(), s.user, name, sealer.Seal([]byte(value), resolve.SecretAAD(s.user, name))); err != nil {
		t.Fatalf("put secret: %v", err)
	}
}

func (s secretStore) resolver() config.Resolver {
	return resolve.New(s.user, os.LookupEnv, s.st, s.sealer, zerolog.Nop())
}

func TestSecretChangedRetriesTheConnectorsWaitingOnTheSecret(t *testing.T) {
	oldKey, err := secrets.NewSealer([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatalf("new sealer: %v", err)
	}
	for _, tt := range []struct {
		name string
		// before stores what the secret is before it is set: nothing
		// (missing_value), or a value sealed under an old master key
		// (secret_unreadable).
		before   func(t *testing.T, s secretStore)
		wantKind upstream.Kind
		wantCase upstream.Case
	}{
		{"missing", func(*testing.T, secretStore) {}, upstream.KindMissingValue, upstream.CaseSecret},
		{"unreadable", func(t *testing.T, s secretStore) { s.put(t, oldKey, "token", "stale") },
			upstream.KindAuthConfig, upstream.CaseSecretUnreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSecretStore(t)
			tt.before(t, s)
			m, rec := newManager(t, s.resolver())
			waiting := stdioConnector(t, fakeupstream.V20251125)
			waiting.Env["TOKEN"] = "${secret:token}"
			other := stdioConnector(t, fakeupstream.V20251125)
			other.Env["TOKEN"] = "${secret:other}"
			apply(context.Background(), m, nil, config.Connectors{
				"gh": waiting, "notes": other, "plain": stdioConnector(t, fakeupstream.V20251125),
			})
			if got := statusOf(t, m, "gh"); got.Kind != tt.wantKind || got.Case != tt.wantCase || got.Ref != "secret:token" {
				t.Fatalf("status before the secret is set = %+v, want %s (%s) on secret:token", got, tt.wantKind, tt.wantCase)
			}
			rec.reset()

			// What `wayfindr secret set token` does.
			s.put(t, s.sealer, "token", "s3cret")
			got := m.SecretChanged(context.Background(), "token")

			want := []upstream.ConnectorStatus{{Connector: "gh", State: upstream.StateReady}}
			if diff := cmp.Diff(want, got, ignoreSince, ignoreReason); diff != "" {
				t.Errorf("SecretChanged (-want +got):\n%s", diff)
			}
			for _, c := range []string{"notes", "plain"} {
				if got := rec.of(c); len(got) != 0 {
					t.Errorf("%s: OnStateChanged = %v, want none: it was not waiting on the secret", c, got)
				}
			}
			if got := statusOf(t, m, "notes"); got.Kind != upstream.KindMissingValue || got.Ref != "secret:other" {
				t.Errorf("notes: status = %+v, want still missing_value on secret:other", got)
			}
		})
	}
}

func TestCredentialChangedRecoversANeedsAuthConnectorOnceItHasAToken(t *testing.T) {
	srv := fakeupstream.StartStreamable(t, fakeupstream.V20260728)
	stub := &authStub{}
	stub.fail(&needsAuthErr{link: "http://127.0.0.1:7777/auth/c"}) // never authorized
	m, rec := newManager(t, nil, func(o *upstream.Options) { o.AuthTransport = stub.transport })
	apply(context.Background(), m, nil, config.Connectors{"c": {URL: config.Template(srv.URL)}})
	if got := statusOf(t, m, "c").State; got != upstream.StateNeedsAuth {
		t.Fatalf("state = %q, want needs_auth before the token is stored", got)
	}
	rec.reset()

	stub.fail(nil) // the auth flow stored a token
	got := m.CredentialChanged(context.Background(), "c")

	want := upstream.ConnectorStatus{Connector: "c", State: upstream.StateReady}
	if diff := cmp.Diff(want, got, ignoreSince, ignoreReason); diff != "" {
		t.Errorf("CredentialChanged (-want +got):\n%s", diff)
	}
	wantStates := []upstream.State{upstream.StateStarting, upstream.StateReady}
	if diff := cmp.Diff(wantStates, rec.of("c")); diff != "" {
		t.Errorf("OnStateChanged (-want +got):\n%s", diff)
	}
	if got := rec.toolsChangedOf("c"); got != 1 {
		t.Errorf("OnToolsChanged calls = %d, want 1: the new session may serve new tools", got)
	}
}

func TestCredentialChangedMovesAReadyConnectorToNeedsAuthOnceItsCredentialIsDeleted(t *testing.T) {
	const link = "http://127.0.0.1:7777/auth/c"
	srv := fakeupstream.StartStreamable(t, fakeupstream.V20260728)
	stub := &authStub{}
	m, _ := newManager(t, nil, func(o *upstream.Options) { o.AuthTransport = stub.transport })
	apply(context.Background(), m, nil, config.Connectors{"c": {URL: config.Template(srv.URL)}})
	if got := statusOf(t, m, "c").State; got != upstream.StateReady {
		t.Fatalf("state = %q, want ready before the revoke", got)
	}

	stub.fail(&needsAuthErr{link: link}) // the credential was deleted
	got := m.CredentialChanged(context.Background(), "c")

	// At once, not on the next call.
	want := upstream.ConnectorStatus{Connector: "c", State: upstream.StateNeedsAuth,
		Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential, Link: link}
	if diff := cmp.Diff(want, got, ignoreSince, ignoreReason); diff != "" {
		t.Errorf("CredentialChanged (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want, statusOf(t, m, "c"), ignoreSince, ignoreReason); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
}

func TestCredentialChangedOfAnUnknownConnectorIsUnknownConnector(t *testing.T) {
	m, _ := newManager(t, nil)

	got := m.CredentialChanged(context.Background(), "nope")

	want := upstream.ConnectorStatus{Connector: "nope", Kind: upstream.KindUnknownConnector}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("CredentialChanged (-want +got):\n%s", diff)
	}
}

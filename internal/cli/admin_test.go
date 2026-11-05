package cli

import (
	"context"
	"maps"
	"net"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/httpd"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The CLI tests run against the real admin API (admin.New behind httpd's
// guards) over stub dependencies, so they speak the wire the daemon does.

// fakeUpstreams stands in for the manager: it reports states, and a
// SecretChanged reports the connectors in retried under the secret's name,
// in their states after the retry.
type fakeUpstreams struct {
	states  []upstream.ConnectorStatus
	retried map[string][]upstream.ConnectorStatus
}

func (u *fakeUpstreams) Status() []upstream.ConnectorStatus { return slices.Clone(u.states) }

func (u *fakeUpstreams) SecretChanged(_ context.Context, name string) []upstream.ConnectorStatus {
	return slices.Clone(u.retried[name])
}

// fakeStore is the part of the store the admin API uses, in memory.
type fakeStore struct {
	mu      sync.Mutex
	tools   map[string]int
	syncs   map[string]store.SyncRecord
	creds   []string
	secrets map[string]string
}

func (s *fakeStore) ToolCounts(context.Context, string) (map[string]int, error) {
	return s.tools, nil
}

func (s *fakeStore) LastSync(_ context.Context, _, connector string) (store.SyncRecord, error) {
	rec, ok := s.syncs[connector]
	if !ok {
		return store.SyncRecord{}, store.ErrNotFound
	}
	return rec, nil
}

func (s *fakeStore) ListCredentialConnectors(context.Context, string) ([]string, error) {
	return s.creds, nil
}

func (s *fakeStore) PutSecret(_ context.Context, _, name string, sealed []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secrets == nil {
		s.secrets = map[string]string{}
	}
	s.secrets[name] = string(sealed)
	return nil
}

// stored returns the secrets the daemon stored, by name.
func (s *fakeStore) stored() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.secrets)
}

// adminDaemonOver serves the admin API over u, st, and cfg behind httpd's
// guards with the test client token, and returns its host:port. Seal
// stores values as they are.
func adminDaemonOver(t *testing.T, u admin.Upstreams, st *fakeStore, cfg admin.ConfigState) string {
	t.Helper()
	return serveAdminAPI(t, admin.Options{
		Upstreams: u,
		Store:     st,
		UserID:    "local",
		Seal:      func(_ string, v []byte) []byte { return v },
		Config:    func() admin.ConfigState { return cfg },
		Logger:    zerolog.New(zerolog.NewTestWriter(t)),
	})
}

// serveAdminAPI serves admin.New(opts) behind httpd's guards with the test
// client token, and returns its host:port.
func serveAdminAPI(t *testing.T, opts admin.Options) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	h, err := httpd.NewHandler(httpd.Config{
		Port:     srv.Listener.Addr().(*net.TCPAddr).Port,
		Token:    testToken,
		Logger:   zerolog.Nop(),
		Handlers: httpd.Handlers{Admin: admin.New(opts)},
	})
	if err != nil {
		t.Fatalf("httpd.NewHandler: %v", err)
	}
	srv.Config.Handler = h
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

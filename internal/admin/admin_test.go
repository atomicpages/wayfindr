package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// fakeUpstreams stands in for the manager: it reports states, and a Retry
// moves a connector to its state in after, or fails when after has none.
type fakeUpstreams struct {
	mu     sync.Mutex
	states []upstream.ConnectorStatus
	after  map[string]upstream.ConnectorStatus
}

func (u *fakeUpstreams) Status() []upstream.ConnectorStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.states)
}

func (u *fakeUpstreams) Retry(_ context.Context, name string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	next, ok := u.after[name]
	if !ok {
		return errors.New("unexpected retry of " + name)
	}
	for i, cs := range u.states {
		if cs.Connector == name {
			u.states[i] = next
		}
	}
	return nil
}

// newStore opens a SQLite store in a temp dir and returns it with the
// local user.
func newStore(t *testing.T) (store.Store, string) {
	t.Helper()
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "wayfindr.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	user, err := st.EnsureUser(t.Context())
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	return st, user
}

func tool(t *testing.T, connector, name string) store.Tool {
	t.Helper()
	tl, err := store.NewTool(connector, json.RawMessage(`{"name":"`+name+`","inputSchema":{"type":"object"}}`), []byte(name))
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	return tl
}

// options are admin.Options over st and u, with a seal that prefixes the
// secret's name so a test can see which name sealed a value.
func options(t *testing.T, st store.Store, user string, u admin.Upstreams, cfg admin.ConfigState) admin.Options {
	t.Helper()
	return admin.Options{
		Upstreams: u,
		Store:     st,
		UserID:    user,
		Seal:      func(name string, v []byte) []byte { return append([]byte(name+":"), v...) },
		Config:    func() admin.ConfigState { return cfg },
		AuthURL:   func(c string) string { return "http://127.0.0.1:7777/auth/" + c },
		Logger:    zerolog.New(zerolog.NewTestWriter(t)),
	}
}

// serve serves admin.New(opts) and returns a client for it with no
// bearer: the admin API itself checks none (httpd does).
func serve(t *testing.T, opts admin.Options) (*admin.Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(admin.New(opts))
	t.Cleanup(srv.Close)
	return admin.NewClient(srv.URL, "", srv.Client()), srv
}

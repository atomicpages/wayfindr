package admin_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// upstreams is a fixed snapshot of the manager's connector states.
type upstreams []upstream.ConnectorStatus

func (u upstreams) Status() []upstream.ConnectorStatus { return u }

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

// get serves GET /admin/status from h and returns the response.
func get(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/status", nil))
	return rec
}

func TestStatusReportsEachConnectorWithAdviceToolsAndLastSync(t *testing.T) {
	ctx := t.Context()
	st, user := newStore(t)
	// A zone other than UTC: the response normalises every time to UTC.
	zone := time.FixedZone("UTC+2", 2*60*60)
	since := time.Date(2026, 11, 4, 12, 0, 0, 0, zone)
	synced := time.Date(2026, 11, 4, 12, 5, 0, 0, zone)

	if _, err := st.ReplaceTools(ctx, user, "github", []store.Tool{tool(t, "github", "create_pr"), tool(t, "github", "list_prs")}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSync(ctx, user, "github", synced, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSync(ctx, user, "files", synced, errors.New("connection refused")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"linear", "old"} {
		if err := st.PutCredential(ctx, store.Credential{UserID: user, Connector: c, Resource: "https://" + c + ".example/mcp"}); err != nil {
			t.Fatal(err)
		}
	}

	h := admin.NewStatusHandler(admin.StatusOptions{
		Upstreams: upstreams{
			{Connector: "files", State: upstream.StateUnreachable, Reason: "dial tcp 127.0.0.1:9: connection refused", Since: since,
				Kind: upstream.KindUnreachable, Case: upstream.CaseConnectRefused},
			{Connector: "github", State: upstream.StateReady, Since: since},
			{Connector: "linear", State: upstream.StateNeedsAuth, Reason: "no credential", Since: since,
				Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential},
			{Connector: "notes", State: upstream.StateUnreachable, Reason: "secret:notes is not set", Since: since,
				Kind: upstream.KindMissingValue, Case: upstream.CaseSecret, Ref: "secret:notes"},
		},
		Store:  st,
		UserID: user,
		Config: func() admin.ConfigState {
			return admin.ConfigState{Connectors: []string{"files", "github", "linear", "notes"}}
		},
		AuthURL: func(c string) string { return "http://127.0.0.1:7777/auth/" + c },
		Logger:  zerolog.New(zerolog.NewTestWriter(t)),
	})
	rec := get(t, h)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	// The JSON shape is a public contract (`wayfindr status --json`), so it
	// is pinned byte for byte.
	want, err := os.ReadFile(filepath.Join("testdata", "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Indent(&got, rec.Body.Bytes(), "", "  "); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, rec.Body)
	}
	if diff := cmp.Diff(string(want), got.String()); diff != "" {
		t.Errorf("response differs from testdata/status.json (-want +got):\n%s", diff)
	}
}

func TestStatusReportsTheConfigErrorAndEmptyListsAsArrays(t *testing.T) {
	st, user := newStore(t)
	h := admin.NewStatusHandler(admin.StatusOptions{
		Upstreams: upstreams{},
		Store:     st,
		UserID:    user,
		Config: func() admin.ConfigState {
			return admin.ConfigState{ConfigError: "load config wayfindr.toml: connectors.x.url: must be an absolute URL"}
		},
		AuthURL: func(c string) string { return "http://127.0.0.1:7777/auth/" + c },
		Logger:  zerolog.New(zerolog.NewTestWriter(t)),
	})
	rec := get(t, h)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	want := `{"connectors":[],"orphaned_credentials":[],"config_error":"load config wayfindr.toml: connectors.x.url: must be an absolute URL"}` + "\n"
	if diff := cmp.Diff(want, rec.Body.String()); diff != "" {
		t.Errorf("body (-want +got):\n%s", diff)
	}
}

func TestStatusFailsWhenTheStoreFails(t *testing.T) {
	st, user := newStore(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	h := admin.NewStatusHandler(admin.StatusOptions{
		Upstreams: upstreams{{Connector: "github", State: upstream.StateReady}},
		Store:     st,
		UserID:    user,
		Config:    func() admin.ConfigState { return admin.ConfigState{Connectors: []string{"github"}} },
		AuthURL:   func(c string) string { return "http://127.0.0.1:7777/auth/" + c },
		Logger:    zerolog.New(zerolog.NewTestWriter(t)),
	})
	rec := get(t, h)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500; body: %s", rec.Code, rec.Body)
	}
}

package admin_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	opts := options(t, st, user, &fakeUpstreams{states: []upstream.ConnectorStatus{
		{Connector: "files", State: upstream.StateUnreachable, Reason: "dial tcp 127.0.0.1:9: connection refused", Since: since,
			Kind: upstream.KindUnreachable, Case: upstream.CaseConnectRefused},
		{Connector: "github", State: upstream.StateReady, Since: since},
		{Connector: "linear", State: upstream.StateNeedsAuth, Reason: "no credential", Since: since,
			Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential, Link: "http://127.0.0.1:7777/auth/linear"},
		{Connector: "notes", State: upstream.StateUnreachable, Reason: "secret:notes is not set", Since: since,
			Kind: upstream.KindMissingValue, Case: upstream.CaseSecret, Ref: "secret:notes"},
		{Connector: "search", State: upstream.StateStarting, Since: since},
	}}, admin.ConfigState{Connectors: []string{"files", "github", "linear", "notes", "search"}})
	// github's OAuth token expires an hour after it synced.
	opts.Credentials = &fakeCredentials{expiries: map[string]time.Time{"github": synced.Add(time.Hour)}}
	c, srv := serve(t, opts)

	// The JSON shape is a public contract (`wayfindr status --json`), so the
	// wire is pinned byte for byte.
	golden, err := os.ReadFile(filepath.Join("testdata", "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/admin/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/status = %s, want 200; body: %s", resp.Status, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, body, "", "  "); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, body)
	}
	if diff := cmp.Diff(string(golden), indented.String()); diff != "" {
		t.Errorf("response differs from testdata/status.json (-want +got):\n%s", diff)
	}

	// The client reads the same contract back.
	var want admin.Status
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatal(err)
	}
	got, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Status (-want +got):\n%s", diff)
	}
}

func TestStatusReportsTheConfigErrorAndEmptyListsAsArrays(t *testing.T) {
	st, user := newStore(t)
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{
		ConfigError: "load config wayfindr.toml: connectors.x.url: must be an absolute URL",
	}))

	got, err := c.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	want := admin.Status{
		Connectors:          []admin.Connector{},
		OrphanedCredentials: []string{},
		ConfigError:         "load config wayfindr.toml: connectors.x.url: must be an absolute URL",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Status (-want +got):\n%s", diff)
	}
}

func TestStatusFailsWithTheDaemonsMessageWhenTheStoreFails(t *testing.T) {
	st, user := newStore(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{states: []upstream.ConnectorStatus{
		{Connector: "github", State: upstream.StateReady},
	}}, admin.ConfigState{Connectors: []string{"github"}}))

	_, err := c.Status(t.Context())

	if err == nil {
		t.Fatal("Status: want an error")
	}
	for _, want := range []string{"GET /admin/status", "500", "status unavailable; see the daemon log"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
}

func TestUnknownRoutesAndMethodsAreRefused(t *testing.T) {
	st, user := newStore(t)
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))
	for _, tt := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/admin/status", http.StatusMethodNotAllowed},
		{http.MethodGet, "/admin/secrets/tok", http.StatusMethodNotAllowed},
		{http.MethodGet, "/admin/nope", http.StatusNotFound},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tt.method, srv.URL+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}

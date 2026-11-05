package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/daemon"
	"github.com/atomicpages/wayfindr/internal/setup"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/drivers"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

func TestAdminStatusReportsConnectorsToolCountsAndOrphanedCredentials(t *testing.T) {
	h := newHost(t)
	h.writeConfig(t, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20250618)},
	})
	refuse := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no daemon") }
	if _, err := setup.Init(t.Context(), setup.Options{Env: h.env, Keychain: h.keychain, Dial: refuse, Logger: zerolog.Nop()}); err != nil {
		t.Fatalf("setup.Init: %v", err)
	}
	token, err := clienttoken.Read(t.Context(), h.env, h.paths)
	if err != nil {
		t.Fatalf("clienttoken.Read: %v", err)
	}
	// A credential left behind by a connector no longer in the config.
	st, err := drivers.Open(t.Context(), "sqlite", h.paths.DBFile())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	user, err := st.EnsureUser(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutCredential(t.Context(), store.Credential{UserID: user, Connector: "gone", Resource: "https://gone.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := daemon.New(ctx, h.options(t))
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: bearer{token: token, next: transport}}

	// The catalog fills in the background after startup.
	var got admin.Status
	deadline := time.Now().Add(15 * time.Second)
	for {
		got = getStatus(t, client, "http://"+d.Addr().String()+"/admin/status")
		if len(got.Connectors) == 1 && got.Connectors[0].State == upstream.StateReady && got.Connectors[0].Tools == 1 && got.Connectors[0].LastSync != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("files never became ready with its one tool synced; last status: %+v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if diff := cmp.Diff([]string{"gone"}, got.OrphanedCredentials); diff != "" {
		t.Errorf("orphaned credentials (-want +got):\n%s", diff)
	}
	if got.ConfigError != "" {
		t.Errorf("config error = %q, want none", got.ConfigError)
	}
	if c := got.Connectors[0]; c.Name != "files" || c.Advice != nil || c.LastSync.Error != "" {
		t.Errorf("connector = %+v, want files, without advice, last synced successfully", c)
	}

	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not return after its context was cancelled")
	}
}

func getStatus(t *testing.T, client *http.Client, url string) admin.Status {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /admin/status: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/status: %s", resp.Status)
	}
	var s admin.Status
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return s
}

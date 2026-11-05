package admin_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// retriedOnTok is what the manager reports after secret tok is set: github
// still needs auth, and linear is ready.
func retriedOnTok() map[string][]upstream.ConnectorStatus {
	return map[string][]upstream.ConnectorStatus{"tok": {
		{Connector: "github", State: upstream.StateNeedsAuth, Reason: "no credential",
			Kind: upstream.KindNeedsAuth, Case: upstream.CaseNoCredential, Link: "http://127.0.0.1:7777/auth/github"},
		{Connector: "linear", State: upstream.StateReady},
	}}
}

func TestPutSecretStoresTheSealedValueAndReportsTheRetriedConnectors(t *testing.T) {
	st, user := newStore(t)
	u := &fakeUpstreams{retried: retriedOnTok()}
	// Each retried connector is reported as its full status row.
	if _, err := st.ReplaceTools(t.Context(), user, "github", []store.Tool{tool(t, "github", "create_pr")}); err != nil {
		t.Fatal(err)
	}
	c, _ := serve(t, options(t, st, user, u, admin.ConfigState{}))

	got, err := c.PutSecret(t.Context(), "tok", "s3cret")
	if err != nil {
		t.Fatalf("PutSecret: %v", err)
	}

	want := admin.SecretSet{Name: "tok", Retried: []admin.Connector{
		{Name: "github", State: upstream.StateNeedsAuth, Tools: 1,
			Advice: &admin.Advice{
				Summary: "The connector has not been authorized yet.",
				Action:  "Open the link to authorize it.",
				Link:    "http://127.0.0.1:7777/auth/github",
			}},
		{Name: "linear", State: upstream.StateReady},
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PutSecret (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"tok"}, u.secretsChanged()); diff != "" {
		t.Errorf("SecretChanged calls (-want +got):\n%s", diff)
	}
	sealed, err := st.GetSecret(t.Context(), user, "tok")
	if err != nil {
		t.Fatalf("GetSecret: %v", err)
	}
	if string(sealed) != "tok:s3cret" {
		t.Errorf("stored %q, want the value sealed under its name, %q", sealed, "tok:s3cret")
	}
}

func TestPutSecretWithNoConnectorWaitingRetriesNone(t *testing.T) {
	st, user := newStore(t)
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	got, err := c.PutSecret(t.Context(), "tok", "v")
	if err != nil {
		t.Fatalf("PutSecret: %v", err)
	}

	if diff := cmp.Diff(admin.SecretSet{Name: "tok", Retried: []admin.Connector{}}, got); diff != "" {
		t.Errorf("PutSecret (-want +got):\n%s", diff)
	}
}

// failingReads is a store whose reads for the rows fail; its writes work.
type failingReads struct{ store.Store }

func (failingReads) ToolCounts(context.Context, string) (map[string]int, error) {
	return nil, errors.New("tool counts unavailable")
}

func (failingReads) LastSync(context.Context, string, string) (store.SyncRecord, error) {
	return store.SyncRecord{}, errors.New("last sync unavailable")
}

// The secret is stored by then, so the set succeeded: the rows are
// reported as far as they could be built, and the failure is logged.
func TestPutSecretSucceedsWhenTheRetriedRowsCannotBeRead(t *testing.T) {
	st, user := newStore(t)
	c, _ := serve(t, options(t, failingReads{st}, user, &fakeUpstreams{retried: retriedOnTok()}, admin.ConfigState{}))

	got, err := c.PutSecret(t.Context(), "tok", "s3cret")
	if err != nil {
		t.Fatalf("PutSecret: %v, want success: the secret was stored", err)
	}

	want := admin.SecretSet{Name: "tok", Retried: []admin.Connector{
		{Name: "github", State: upstream.StateNeedsAuth,
			Advice: &admin.Advice{
				Summary: "The connector has not been authorized yet.",
				Action:  "Open the link to authorize it.",
				Link:    "http://127.0.0.1:7777/auth/github",
			}},
		{Name: "linear", State: upstream.StateReady},
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PutSecret (-want +got):\n%s", diff)
	}
	if sealed, err := st.GetSecret(t.Context(), user, "tok"); err != nil || string(sealed) != "tok:s3cret" {
		t.Errorf("GetSecret = %q, %v; want the value stored", sealed, err)
	}
}

func TestPutSecretRejectsABadNameOrValueAndStoresNothing(t *testing.T) {
	for _, tt := range []struct {
		name, secret, value string
		wantErr             []string
	}{
		{"name outside the grammar", "-tok", "v", []string{"400", "must match"}},
		{"name with a slash", "a/b", "v", []string{"400", "must match"}},
		{"empty value", "tok", "", []string{"400", "secret value is empty"}},
		{"value over the limit", "tok", strings.Repeat("x", admin.MaxSecretBody), []string{"413", "secret value is too large"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, user := newStore(t)
			c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

			_, err := c.PutSecret(t.Context(), tt.secret, tt.value)

			if err == nil {
				t.Fatal("PutSecret: want an error")
			}
			for _, want := range append([]string{"PUT /admin/secrets/"}, tt.wantErr...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
			for _, name := range []string{"tok", tt.secret} {
				if _, err := st.GetSecret(t.Context(), user, name); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("GetSecret(%q) after a rejected set: %v, want not found", name, err)
				}
			}
		})
	}
}

// A body the client never sends: the handler decodes strictly.
func TestPutSecretRejectsABodyThatIsNotExactlyAValue(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"not JSON", `v`},
		{"an unknown field", `{"value":"v","extra":1}`},
		{"trailing data", `{"value":"v"}{"value":"w"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, user := newStore(t)
			_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL+"/admin/secrets/tok", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}

			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body: %s", resp.StatusCode, body)
			}
			if _, err := st.GetSecret(t.Context(), user, "tok"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetSecret after a rejected set: %v, want not found", err)
			}
		})
	}
}

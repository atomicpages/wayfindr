package storetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

func testRecordSyncKeepsTheLatestOutcome(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	failedAt := time.UnixMilli(1_762_000_000_000)
	okAt := time.UnixMilli(1_762_000_060_000)

	if _, err := s.LastSync(ctx, user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("LastSync before any sync: err = %v, want ErrNotFound", err)
	}

	if err := s.RecordSync(ctx, user, "linear", failedAt, errors.New("connection refused")); err != nil {
		t.Fatalf("RecordSync(failure): %v", err)
	}
	got, err := s.LastSync(ctx, user, "linear")
	if err != nil {
		t.Fatalf("LastSync: %v", err)
	}
	if diff := cmp.Diff(store.SyncRecord{At: failedAt, Error: "connection refused"}, got); diff != "" {
		t.Errorf("after failure (-want +got):\n%s", diff)
	}

	if err := s.RecordSync(ctx, user, "linear", okAt, nil); err != nil {
		t.Fatalf("RecordSync(success): %v", err)
	}
	got, err = s.LastSync(ctx, user, "linear")
	if err != nil {
		t.Fatalf("LastSync: %v", err)
	}
	if diff := cmp.Diff(store.SyncRecord{At: okAt}, got); diff != "" {
		t.Errorf("after success (-want +got):\n%s", diff)
	}
}

// testDeleteSyncRecordDropsOnlyThatConnectorsRecord pins what Remove needs:
// a removed connector's last sync is gone, other connectors keep theirs, its
// credential stays, and deleting again is not an error, so a failed Remove
// can be retried.
func testDeleteSyncRecordDropsOnlyThatConnectorsRecord(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	at := time.UnixMilli(1_762_000_000_000)
	for _, c := range []string{"linear", "github"} {
		if err := s.RecordSync(ctx, user, c, at, nil); err != nil {
			t.Fatalf("RecordSync(%s): %v", c, err)
		}
	}
	cred := store.Credential{UserID: user, Connector: "linear", Resource: "https://mcp.linear.app/mcp"}
	if err := s.PutCredential(ctx, cred); err != nil {
		t.Fatalf("PutCredential: %v", err)
	}

	if err := s.DeleteSyncRecord(ctx, user, "linear"); err != nil {
		t.Fatalf("DeleteSyncRecord: %v", err)
	}
	if err := s.DeleteSyncRecord(ctx, user, "linear"); err != nil {
		t.Errorf("DeleteSyncRecord again: %v, want nil", err)
	}

	if _, err := s.LastSync(ctx, user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LastSync(linear): err = %v, want ErrNotFound", err)
	}
	got, err := s.LastSync(ctx, user, "github")
	if err != nil {
		t.Fatalf("LastSync(github): %v", err)
	}
	if diff := cmp.Diff(store.SyncRecord{At: at}, got); diff != "" {
		t.Errorf("LastSync(github) (-want +got):\n%s", diff)
	}
	gotCred, err := s.GetCredential(ctx, user, "linear")
	if err != nil {
		t.Fatalf("GetCredential(linear): %v", err)
	}
	if diff := cmp.Diff(cred, gotCred); diff != "" {
		t.Errorf("credential after DeleteSyncRecord (-want +got):\n%s", diff)
	}
}

func testCredentialRoundTripAndReplace(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	full := store.Credential{
		UserID:          user,
		Connector:       "linear",
		Resource:        "https://mcp.linear.app/mcp",
		Issuer:          "https://linear.app",
		RedirectURI:     "http://127.0.0.1:8765/oauth/callback",
		DCRClientID:     "client-123",
		DCRClient:       []byte{1, 2, 3},
		Token:           []byte{4, 5, 6},
		GrantedScopes:   "read write",
		RequestedScopes: "read write admin",
	}
	minimal := store.Credential{UserID: user, Connector: "linear", Resource: "https://mcp.linear.app/v2"}

	if _, err := s.GetCredential(ctx, user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetCredential before put: err = %v, want ErrNotFound", err)
	}
	for _, want := range []store.Credential{full, minimal} {
		if err := s.PutCredential(ctx, want); err != nil {
			t.Fatalf("PutCredential: %v", err)
		}
		got, err := s.GetCredential(ctx, user, "linear")
		if err != nil {
			t.Fatalf("GetCredential: %v", err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("GetCredential (-want +got):\n%s", diff)
		}
	}
}

func testListAndDeleteCredentials(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	for _, c := range []string{"linear", "github", "notion"} {
		if err := s.PutCredential(ctx, store.Credential{UserID: user, Connector: c, Resource: "https://" + c}); err != nil {
			t.Fatalf("PutCredential(%s): %v", c, err)
		}
	}

	if err := s.DeleteCredential(ctx, user, "linear"); err != nil {
		t.Fatalf("DeleteCredential: %v", err)
	}
	if err := s.DeleteCredential(ctx, user, "never-existed"); err != nil {
		t.Errorf("DeleteCredential(missing): %v, want nil", err)
	}

	got, err := s.ListCredentialConnectors(ctx, user)
	if err != nil {
		t.Fatalf("ListCredentialConnectors: %v", err)
	}
	if diff := cmp.Diff([]string{"github", "notion"}, got); diff != "" {
		t.Errorf("ListCredentialConnectors (-want +got):\n%s", diff)
	}
	if _, err := s.GetCredential(ctx, user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetCredential after delete: err = %v, want ErrNotFound", err)
	}
	if got, err := s.ListCredentialConnectors(ctx, unknownUser(t)); err != nil || len(got) != 0 {
		t.Errorf("ListCredentialConnectors(other user) = %v, %v; want empty, nil", got, err)
	}
}

func testSecretRoundTripAndReplace(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	if _, err := s.GetSecret(ctx, user, "linear_key"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetSecret before put: err = %v, want ErrNotFound", err)
	}
	for _, want := range [][]byte{{0x01, 0xaa}, {0x01, 0xbb, 0xcc}} {
		if err := s.PutSecret(ctx, user, "linear_key", want); err != nil {
			t.Fatalf("PutSecret: %v", err)
		}
		got, err := s.GetSecret(ctx, user, "linear_key")
		if err != nil {
			t.Fatalf("GetSecret: %v", err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("GetSecret (-want +got):\n%s", diff)
		}
	}
}

func testMetadataRoundTripAndReplace(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, _ := newStore(t, newDatabase)
	const url = "https://mcp.linear.app/.well-known/oauth-protected-resource"

	if _, err := s.GetMetadata(ctx, url); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetMetadata before put: err = %v, want ErrNotFound", err)
	}
	for _, want := range []store.Metadata{
		{URL: url, Kind: store.MetadataPRM, Document: []byte(`{"resource":"a"}`), FetchedAt: time.UnixMilli(1_762_000_000_000)},
		{URL: url, Kind: store.MetadataPRM, Document: []byte(`{"resource":"b"}`), FetchedAt: time.UnixMilli(1_762_000_100_000)},
	} {
		if err := s.PutMetadata(ctx, want); err != nil {
			t.Fatalf("PutMetadata: %v", err)
		}
		got, err := s.GetMetadata(ctx, url)
		if err != nil {
			t.Fatalf("GetMetadata: %v", err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("GetMetadata (-want +got):\n%s", diff)
		}
	}
}

// testRecordSyncRedactsURLQueries keeps a secret in an upstream URL's query
// out of the stored error that status displays (design §9).
func testRecordSyncRedactsURLQueries(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	at := time.UnixMilli(1_762_000_000_000)
	syncErr := fmt.Errorf("list tools: %w", &url.Error{Op: "Post", URL: "https://x.example.com/mcp?key=hunter2", Err: io.EOF})

	if err := s.RecordSync(ctx, user, "linear", at, syncErr); err != nil {
		t.Fatalf("RecordSync: %v", err)
	}
	got, err := s.LastSync(ctx, user, "linear")
	if err != nil {
		t.Fatalf("LastSync: %v", err)
	}
	want := store.SyncRecord{At: at, Error: `list tools: Post "https://x.example.com/mcp?REDACTED": EOF`}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("stored sync (-want +got):\n%s", diff)
	}
}

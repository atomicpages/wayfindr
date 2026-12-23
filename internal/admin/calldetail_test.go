package admin_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

// versionOne and versionTwo are two definitions of one tool, a change to
// its input schema apart. Both are valid JSON as an upstream serves them.
const (
	versionOne = `{"name":"create_issue","title":"Create an issue","inputSchema":{"type":"object","properties":{"repo":{"description":"The repository"}},"required":["repo"]}}`
	versionTwo = `{"name":"create_issue","title":"Create an issue","inputSchema":{"type":"object","properties":{"repo":{"description":"The repository"},"labels":{"description":"The labels"}},"required":["repo"]}}`
)

// writeVersion stores one tool under github with definition, as a sync
// would, and seeds the definition history, so the catalog row and the
// version agree. classOf is every definition's class. It returns the
// catalog row, whose DefinitionHash is the version's key.
func writeVersion(t *testing.T, st store.Store, user, definition string, class store.ToolClass, now time.Time) store.Tool {
	t.Helper()
	const connector = "github"
	tl, err := store.NewTool(connector, json.RawMessage(definition), []byte(connector+"."+definition))

	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}

	// A sync must class every tool it lists (store.Tool.Class), and the
	// sync writes the version itself; the seeding below then finds nothing
	// to do.
	tl.Class = class

	if _, err := st.ApplySync(t.Context(), user, store.SyncOutcome{Connector: connector, At: now, Tools: []store.Tool{tl}}); err != nil {
		t.Fatalf("ApplySync: %v", err)
	}

	if _, err := st.SeedToolVersions(t.Context(), user, func(json.RawMessage) store.ToolClass { return class }, now); err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	got, err := st.GetTool(t.Context(), user, connector, tl.Name)

	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}

	return got
}

// definitionKeys decodes the detail body's definition object as the wire
// carries it, so a test can check exactly which keys it has and what each
// holds.
func definitionKeys(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()

	var got struct {
		Definition map[string]json.RawMessage `json:"definition"`
	}

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v; body: %s", err, body)
	}

	return got.Definition
}

// sortedKeys is a definition object's keys, sorted, so a test can compare
// them as a set.
func sortedKeys(object map[string]json.RawMessage) []string {
	return slices.Sorted(maps.Keys(object))
}

// TestCallDetailResolvesTheCurrentDefinition: a call whose hash names a
// current version reads available, with every field of it, and with
// retired_at absent while the version is the catalog's.
func TestCallDetailResolvesTheCurrentDefinition(t *testing.T) {
	st, user := newStore(t)
	seen := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	tl := writeVersion(t, st, user, versionOne, store.ToolWrite, seen)
	calls := recordWithIDs(t, st, []store.Call{{UserID: user, Client: "claude-code", TokenName: "default",
		Connector: "github", Tool: "create_issue", StartedAt: seen.Add(time.Minute), Duration: durationMS(38),
		Result: store.CallOK, Class: "write", DefinitionHash: tl.DefinitionHash}})
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	want := admin.CallDefinition{
		State:     admin.DefinitionAvailable,
		Class:     "write",
		Name:      "create_issue",
		FirstSeen: seen,
		LastSeen:  seen,
		Text:      versionOne,
	}

	var got admin.CallDetail

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if diff := cmp.Diff(want, got.Definition); diff != "" {
		t.Errorf("definition (-want +got):\n%s", diff)
	}

	// And the object carries exactly its keys, no retired_at and no
	// definition_hash of its own: the row's is the hash it answers for.
	keys := definitionKeys(t, body)

	if diff := cmp.Diff([]string{"class", "first_seen", "last_seen", "name", "state", "text"}, sortedKeys(keys)); diff != "" {
		t.Errorf("the available definition's keys (-want +got):\n%s", diff)
	}
}

// TestCallDetailResolvesTheFirstVersionAfterAChange: a call made under a
// tool's first definition still reads that definition back, by its hash,
// after a second version of the same tool is stored. It does not fall back
// to the catalog's current one, and the first version reads as retired by
// the sync that replaced it (ADR 0027).
func TestCallDetailResolvesTheFirstVersionAfterAChange(t *testing.T) {
	st, user := newStore(t)
	firstSeen := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	secondSeen := firstSeen.Add(2 * time.Hour)
	first := writeVersion(t, st, user, versionOne, store.ToolWrite, firstSeen)
	calls := recordWithIDs(t, st, []store.Call{{UserID: user, Client: "claude-code", TokenName: "default",
		Connector: "github", Tool: "create_issue", StartedAt: firstSeen.Add(time.Minute), Duration: durationMS(38),
		Result: store.CallOK, Class: "write", DefinitionHash: first.DefinitionHash}})
	// The catalog moves on: the same tool, another definition, a later
	// sync, and the history seeded with it.
	second := writeVersion(t, st, user, versionTwo, store.ToolWrite, secondSeen)

	if bytes.Equal(first.DefinitionHash, second.DefinitionHash) {
		t.Fatal("the two definitions hashed the same, so the test resolves nothing")
	}

	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	want := admin.CallDefinition{
		State:     admin.DefinitionAvailable,
		Class:     "write",
		Name:      "create_issue",
		FirstSeen: firstSeen,
		LastSeen:  firstSeen,
		// The sync that stored the second version retired the first, at
		// its own time (ADR 0027).
		RetiredAt: &secondSeen,
		Text:      versionOne,
	}

	var got admin.CallDetail

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if diff := cmp.Diff(want, got.Definition); diff != "" {
		t.Errorf("definition (-want +got):\n%s", diff)
	}

	if got.Definition.Text == versionTwo || strings.Contains(got.Definition.Text, "labels") {
		t.Errorf("the call resolved to the current definition, not the one it ran under: %.80s", got.Definition.Text)
	}
}

// TestCallDetailResolvesAClippedName: a call row's tool is the agent's
// words, clipped for display, so a name longer than the clip must still
// resolve. The lookup is by hash, and the version carries the exact name
// the definition was stored under.
func TestCallDetailResolvesAClippedName(t *testing.T) {
	st, user := newStore(t)
	seen := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	// Destructive, as this test's classOf classes it: the definition's
	// class, not the row's.
	tl := writeVersion(t, st, user, versionOne, store.ToolDestructive, seen)
	// "cre…", what the call log keeps of "create_issue" at its clip.
	calls := recordWithIDs(t, st, []store.Call{{UserID: user, Client: "claude-code", TokenName: "default",
		Connector: "github", Tool: "creat", StartedAt: seen.Add(time.Minute), Duration: durationMS(38),
		Result: store.CallOK, Class: "write", DefinitionHash: tl.DefinitionHash}})
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	want := admin.CallDefinition{
		State:     admin.DefinitionAvailable,
		Class:     "destructive",
		Name:      "create_issue",
		FirstSeen: seen,
		LastSeen:  seen,
		Text:      versionOne,
	}

	var got admin.CallDetail

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if diff := cmp.Diff(want, got.Definition); diff != "" {
		t.Errorf("definition (-want +got):\n%s", diff)
	}
}

// TestCallDetailReportsAMissingDefinition: a hash no version of the user's
// holds — one replaced before the history began — reads
// missing, with the row's hash as lowercase hex and nothing else.
func TestCallDetailReportsAMissingDefinition(t *testing.T) {
	st, user := newStore(t)
	seen := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)

	// A hash nothing holds: 32 bytes, as a real one is.
	orphan := bytes.Repeat([]byte{0x55}, 32)

	calls := recordWithIDs(t, st, []store.Call{
		{UserID: user, Connector: "github", Tool: "get_file", StartedAt: seen, Result: store.CallOK,
			DefinitionHash: orphan},
	})
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	want := admin.CallDefinition{
		State:          admin.DefinitionMissing,
		DefinitionHash: hex.EncodeToString(orphan),
	}

	var got admin.CallDetail

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if diff := cmp.Diff(want, got.Definition); diff != "" {
		t.Errorf("definition (-want +got):\n%s", diff)
	}

	keys := definitionKeys(t, body)

	if diff := cmp.Diff([]string{"definition_hash", "state"}, sortedKeys(keys)); diff != "" {
		t.Errorf("the missing definition's keys (-want +got):\n%s", diff)
	}
}

// versionLookups is a store that records whose history GetToolVersion
// reads, and finds nothing for anyone: it answers as the store answers for
// a hash that is another user's, which it holds alone (its own suite
// covers that scoping; no method on the store creates a second user for a
// test to read across).
type versionLookups struct {
	store.Store
	mu    sync.Mutex
	users []string
}

func (s *versionLookups) GetToolVersion(_ context.Context, userID, _ string, _ []byte) (store.ToolVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = append(s.users, userID)

	return store.ToolVersion{}, store.ErrNotFound
}

// lookedUp is whose history GetToolVersion read, in order.
func (s *versionLookups) lookedUp() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.users)
}

// TestCallDetailLooksUpTheUsersHistory: the route resolves a hash against
// the authenticated user's history alone, so another user's version is
// missing, never handed out.
func TestCallDetailLooksUpTheUsersHistory(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	calls := recordWithIDs(t, st, []store.Call{{UserID: user, Connector: "github", Tool: "create_issue",
		StartedAt: base, Result: store.CallOK, DefinitionHash: bytes.Repeat([]byte{0x22}, 32)}})
	lookups := &versionLookups{Store: st}
	opts := options(t, lookups, user, &fakeUpstreams{}, admin.ConfigState{})
	_, srv := serve(t, opts)

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	if diff := cmp.Diff([]string{user}, lookups.lookedUp()); diff != "" {
		t.Errorf("GetToolVersion read the history of (-want +got):\n%s", diff)
	}

	var got admin.CallDetail

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if got.Definition.State != admin.DefinitionMissing || got.Definition.DefinitionHash == "" {
		t.Errorf("definition = %+v, want missing with the row's hash", got.Definition)
	}
}

// TestCallDetailWithoutAHashSaysNone: a row with no definition hash — a
// legacy one, or a refusal that resolved no tool — reads none, with no
// other field at all.
func TestCallDetailWithoutAHashSaysNone(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	calls := recordWithIDs(t, st, []store.Call{
		// Logged before hashes were: a plain ok call.
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: base, Duration: durationMS(412), Result: store.CallOK, ResultBytes: size(312)},
		// Refused before it resolved anything.
		{UserID: user, Connector: "github", Tool: "get_file", StartedAt: base.Add(time.Minute),
			Result: store.CallRejected, ErrorKind: "invalid_arguments", ErrorCase: "schema_mismatch"},
	})
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	for i, tt := range []struct{ name, what string }{
		{"a legacy row", "the legacy call"},
		{"a refused call", "the refused call"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[i].ID)

			if code != http.StatusOK {
				t.Fatalf("GET /admin/calls/{id} of %s = %d, want 200; body: %s", tt.what, code, body)
			}

			var got struct {
				Definition json.RawMessage `json:"definition"`
			}

			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("response does not decode: %v", err)
			}

			if want := `{"state":"none"}`; string(got.Definition) != want {
				t.Errorf("%s carries %s, want %s", tt.what, got.Definition, want)
			}
		})
	}
}

// brokenVersions is a store whose definition history can't be read.
type brokenVersions struct{ store.Store }

func (brokenVersions) GetToolVersion(context.Context, string, string, []byte) (store.ToolVersion, error) {
	return store.ToolVersion{}, errors.New("boom")
}

// TestCallDetailAnswers500WhenTheVersionCannotBeRead: a store error
// resolving the hash is the route's 500, not a detail that reads missing.
// A row with no hash is never looked up, and still reads.
func TestCallDetailAnswers500WhenTheVersionCannotBeRead(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	calls := recordWithIDs(t, st, []store.Call{
		{UserID: user, Connector: "github", Tool: "create_issue", StartedAt: base, Result: store.CallOK,
			DefinitionHash: bytes.Repeat([]byte{0x22}, 32)},
		{UserID: user, Connector: "linear", Tool: "create_issue", StartedAt: base.Add(time.Minute), Result: store.CallOK},
	})
	_, srv := serve(t, options(t, brokenVersions{st}, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if want := "call log unavailable; see the daemon log\n"; code != http.StatusInternalServerError || string(body) != want {
		t.Errorf("GET /admin/calls/{id} of a hashed call = %d %q, want 500 %q", code, body, want)
	}

	if code, _ := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID); code != http.StatusOK {
		t.Errorf("GET /admin/calls/{id} of a call with no hash = %d, want 200: there is nothing to look up", code)
	}
}

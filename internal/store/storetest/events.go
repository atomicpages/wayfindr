package storetest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/uuid"

	"github.com/atomicpages/wayfindr/internal/store"
)

// recordEvents stores events with RecordEvents.
func recordEvents(t *testing.T, s store.Store, events []store.Event) {
	t.Helper()

	if err := s.RecordEvents(context.Background(), events); err != nil {
		t.Fatalf("RecordEvents: %v", err)
	}
}

func listEvents(t *testing.T, s store.Store, f store.EventFilter) []store.Event {
	t.Helper()

	got, err := s.ListEvents(context.Background(), f)

	if err != nil {
		t.Fatalf("ListEvents(%+v): %v", f, err)
	}

	return got
}

// ignoreEventID compares events without the IDs RecordEvents mints.
func ignoreEventID() cmp.Option { return cmpopts.IgnoreFields(store.Event{}, "ID") }

// newestFirst is events oldest first, as ListEvents lists them.
func newestFirst[T any](xs []T) []T {
	out := slices.Clone(xs)
	slices.Reverse(out)

	return out
}

// decodedDetail is events with each Detail replaced by the compact encoding
// of the JSON value it holds, so that two details compare by value:
// Postgres's jsonb keeps a detail in its own key order.
func decodedDetail(t *testing.T, events []store.Event) []store.Event {
	t.Helper()

	out := slices.Clone(events)

	for i := range out {
		if out[i].Detail == "" {
			continue
		}

		var v any

		if err := json.Unmarshal([]byte(out[i].Detail), &v); err != nil {
			t.Fatalf("detail %s: %v", out[i].Detail, err)
		}

		b, err := json.Marshal(v)

		if err != nil {
			t.Fatalf("detail %s: %v", out[i].Detail, err)
		}

		out[i].Detail = string(b)
	}

	return out
}

// kindsOf is the connector and kind of each event, in order, for a message.
func kindsOf(events []store.Event) string {
	names := make([]string, len(events))

	for i, e := range events {
		names[i] = e.Connector + "." + string(e.Kind)
	}

	return strings.Join(names, " ")
}

// eventsAt returns the fixture events of user, one per kind, a second apart
// from base, oldest first. Every column is set somewhere and empty
// elsewhere, so the round trip proves each set and each empty: events[0]
// and events[2] name a definition, and events[1] the one it replaced, as a
// change does; the token and secret events are no connector's, so their
// connector is empty; the secret events have no detail. The details carry
// what the plan's table says of each kind, keys in no particular order.
func eventsAt(user string, base time.Time) []store.Event {
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Second) }

	const (
		created  = "2026-12-19T09:41:07.123456789Z"
		instance = "nightly@1763000000000"
	)

	oldHash, argsFP := hex.EncodeToString(hash32('1')), hex.EncodeToString(fp16('a'))

	return []store.Event{
		// Tools: added, changed, and removed.
		{UserID: user, At: at(0), Kind: store.EventToolAdded, Connector: "linear", Subject: "create_issue",
			DefinitionHash: hash32('1'), Detail: `{"class":"write"}`},
		{UserID: user, At: at(1), Kind: store.EventToolChanged, Connector: "linear", Subject: "create_issue",
			DefinitionHash: hash32('2'), PreviousDefinitionHash: hash32('1'),
			Detail: `{"changed":["description","input schema"],"previous_definition_hash":"` + oldHash + `","class":"write"}`},
		{UserID: user, At: at(2), Kind: store.EventToolRemoved, Connector: "github", Subject: "list_prs",
			DefinitionHash: hash32('3'), Detail: `{"class":"read"}`},
		// Connectors: added, removed, and changed.
		{UserID: user, At: at(3), Kind: store.EventConnectorAdded, Connector: "slack", Subject: "slack", Detail: `{}`},
		{UserID: user, At: at(4), Kind: store.EventConnectorRemoved, Connector: "notion", Subject: "notion"},
		{UserID: user, At: at(5), Kind: store.EventConnectorChanged, Connector: "linear", Subject: "linear",
			Detail: `{"url_changed":false}`},
		// A remote client token, created and revoked: no connector is its own.
		{UserID: user, At: at(6), Kind: store.EventTokenCreated, Subject: "nightly",
			Detail: `{"kind":"remote","connectors":["github","linear"],"created_at":"` + created + `"}`},
		{UserID: user, At: at(7), Kind: store.EventTokenRevoked, Subject: "nightly", Detail: `{"kind":"remote"}`},
		// Secrets: the name, and nothing more.
		{UserID: user, At: at(8), Kind: store.EventSecretSet, Subject: "linear_key"},
		{UserID: user, At: at(9), Kind: store.EventSecretDeleted, Subject: "linear_key"},
		// Credentials: the connector's, and the grant kind.
		{UserID: user, At: at(10), Kind: store.EventCredentialStored, Connector: "slack", Subject: "slack",
			Detail: `{"grant_kind":"oauth"}`},
		{UserID: user, At: at(11), Kind: store.EventCredentialRevoked, Connector: "slack", Subject: "slack",
			Detail: `{"grant_kind":"oauth"}`},
		// Approvals: what joins a decision to the call it was shown for.
		{UserID: user, At: at(12), Kind: store.EventApprovalGranted, Connector: "linear", Subject: "a3f2c9", DefinitionHash: hash32('6'),
			Detail: `{"tool":"create_issue","created_at":"` + created + `","token_instance":"` + instance + `","args_fp":"` + argsFP + `"}`},
		{UserID: user, At: at(13), Kind: store.EventApprovalDenied, Connector: "linear", Subject: "a3f2c9", DefinitionHash: hash32('6'),
			Detail: `{"args_fp":"` + argsFP + `","token_instance":"` + instance + `","created_at":"` + created + `","tool":"create_issue"}`},
	}
}

// testRecordEventsRoundTripsEveryColumnNewestFirst: every column of an event
// comes back as it went in, each kind's text included, and the listing is
// newest first. Each ID is a UUIDv7 the store minted, and no two are one.
func testRecordEventsRoundTripsEveryColumnNewestFirst(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	events := eventsAt(user, time.UnixMilli(seededAt))
	recordEvents(t, s, events)

	got := listEvents(t, s, store.EventFilter{UserID: user, Limit: 100})

	if diff := cmp.Diff(decodedDetail(t, newestFirst(events)), decodedDetail(t, got), ignoreEventID()); diff != "" {
		t.Errorf("ListEvents (-want +got):\n%s", diff)
	}

	seen := map[string]bool{}

	for _, e := range got {
		id, err := uuid.Parse(e.ID)

		if err != nil || id.Version() != 7 {
			t.Errorf("ID %q is not a UUIDv7 (err %v)", e.ID, err)
		}

		if seen[e.ID] {
			t.Errorf("ID %q repeats", e.ID)
		}

		seen[e.ID] = true
	}
}

// testListEventsBreaksTiesByTheNewerID: two events that happened at the
// same instant list in the order of their ids, newest first, as calls do.
func testListEventsBreaksTiesByTheNewerID(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	at := time.UnixMilli(seededAt)
	recordEvents(t, s, []store.Event{
		{UserID: user, At: at, Kind: store.EventSecretSet, Subject: "first"},
		{UserID: user, At: at, Kind: store.EventSecretSet, Subject: "second"},
	})

	got := listEvents(t, s, store.EventFilter{UserID: user, Limit: 10})

	if len(got) != 2 {
		t.Fatalf("ListEvents listed %d events, want 2", len(got))
	}

	if got[0].ID < got[1].ID {
		t.Errorf("id %q lists before %q: want the newer id first", got[0].ID, got[1].ID)
	}
}

// testRecordEventsRefusesWhatItCannotStoreAndWritesNothing: a batch holding
// an event the store cannot record is refused whole, so the whole events
// beside it are not written either. CheckEvents refuses each one before the
// database, which is what lets a writer that asks it first turn a bad event
// away alone: a kind outside the closed set, a detail that is not a JSON
// object or holds a NUL escape, and a definition hash of another length
// than 32, which the column's CHECK refuses too. Each is refused on both
// drivers.
func testRecordEventsRefusesWhatItCannotStoreAndWritesNothing(t *testing.T, newDatabase NewDatabase) {
	tests := []struct {
		name string
		bad  store.Event
	}{
		{"a kind outside the set", store.Event{Kind: "tool_renamed", Connector: "linear", Subject: "x"}},
		{"no kind", store.Event{Connector: "linear", Subject: "x"}},
		{"a 31-byte definition hash", store.Event{Kind: store.EventToolAdded, Connector: "linear", Subject: "x",
			DefinitionHash: bytes.Repeat([]byte{'1'}, 31)}},
		{"a 33-byte previous definition hash", store.Event{Kind: store.EventToolChanged, Connector: "linear", Subject: "x",
			PreviousDefinitionHash: bytes.Repeat([]byte{'1'}, 33)}},
		{"a detail that is not JSON", store.Event{Kind: store.EventSecretSet, Subject: "x", Detail: "class: write"}},
		{"a detail that is not an object", store.Event{Kind: store.EventSecretSet, Subject: "x", Detail: `["write"]`}},
		{"a null detail", store.Event{Kind: store.EventSecretSet, Subject: "x", Detail: `null`}},
		{"a detail with a NUL escape", store.Event{Kind: store.EventSecretSet, Subject: "x", Detail: `{"name":"a\u0000b"}`}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, user := newStore(t, newDatabase)
			events := eventsAt(user, time.UnixMilli(seededAt))
			recordEvents(t, s, events[:1])

			// The bad event sits between two whole ones.
			bad := tt.bad
			bad.UserID, bad.At = user, events[4].At

			// Refused before the database, so a writer that asks first
			// never brings the batch.
			if err := store.CheckEvents([]store.Event{bad}); err == nil {
				t.Error("CheckEvents: err = nil, want it to refuse what RecordEvents refuses")
			}

			if err := s.RecordEvents(context.Background(), []store.Event{events[3], bad, events[5]}); err == nil {
				t.Fatal("RecordEvents: err = nil, want an error")
			}

			// The log still holds only the event that went before.
			if diff := cmp.Diff(decodedDetail(t, events[:1]), decodedDetail(t, listEvents(t, s, store.EventFilter{UserID: user, Limit: 10})), ignoreEventID()); diff != "" {
				t.Errorf("ListEvents after the refusal (-want +got):\n%s", diff)
			}
		})
	}
}

// testRecordEventsStoresAnEmptyHashAsNull: an empty definition hash or
// previous definition hash is stored as NULL, so the event reads back
// exactly like one that set none. It is never stored as an empty value,
// which the column's CHECK would refuse.
func testRecordEventsStoresAnEmptyHashAsNull(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(seededAt)

	none := store.Event{UserID: user, At: base, Kind: store.EventToolChanged, Connector: "linear", Subject: "x"}

	empty := none
	empty.At = base.Add(time.Second)
	empty.DefinitionHash, empty.PreviousDefinitionHash = []byte{}, []byte{}

	recordEvents(t, s, []store.Event{none, empty})

	// The listing is newest first, and the empty hashes read back as none.
	want := []store.Event{empty, none}
	want[0].DefinitionHash, want[0].PreviousDefinitionHash = nil, nil

	if diff := cmp.Diff(want, listEvents(t, s, store.EventFilter{UserID: user, Limit: 10}), ignoreEventID()); diff != "" {
		t.Errorf("ListEvents (-want +got):\n%s", diff)
	}
}

// testRecordEventsWithNoEventsIsANoOp: an empty batch, nil or empty, is not
// an error and writes nothing, so a writer with nothing to record need not
// check.
func testRecordEventsWithNoEventsIsANoOp(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)

	for _, batch := range [][]store.Event{nil, {}} {
		if err := s.RecordEvents(context.Background(), batch); err != nil {
			t.Errorf("RecordEvents(%d events): %v, want nil", len(batch), err)
		}
	}

	if got := listEvents(t, s, store.EventFilter{UserID: user, Limit: 10}); len(got) != 0 {
		t.Errorf("ListEvents after the empty batches = %v, want none", kindsOf(got))
	}
}

// testEventKindsKeepTheirRecordedValues: a kind's text is what the store
// records and what `wayfindr events --kind` and the admin API take, so it
// is part of the persisted format, not a name to rename.
func testEventKindsKeepTheirRecordedValues(t *testing.T, _ NewDatabase) {
	values := map[store.EventKind]string{
		store.EventToolAdded:         "tool_added",
		store.EventToolChanged:       "tool_changed",
		store.EventToolRemoved:       "tool_removed",
		store.EventConnectorAdded:    "connector_added",
		store.EventConnectorRemoved:  "connector_removed",
		store.EventConnectorChanged:  "connector_changed",
		store.EventTokenCreated:      "token_created",
		store.EventTokenRevoked:      "token_revoked",
		store.EventSecretSet:         "secret_set",
		store.EventSecretDeleted:     "secret_deleted",
		store.EventCredentialStored:  "credential_stored",
		store.EventCredentialRevoked: "credential_revoked",
		store.EventApprovalGranted:   "approval_granted",
		store.EventApprovalDenied:    "approval_denied",
	}

	for kind, want := range values {
		if string(kind) != want || !kind.Valid() {
			t.Errorf("kind %q = %q (valid %v); want %q, one of the set", kind, string(kind), kind.Valid(), want)
		}
	}

	// A kind of the set is one of these: the fixture holds every one.
	if kinds := eventsAt("user", time.UnixMilli(seededAt)); len(kinds) != len(values) {
		t.Errorf("the fixture holds %d kinds, the table %d", len(kinds), len(values))
	}
}

// testListEventsFilters: each filter of EventFilter applies alone and with
// the others, and the limit keeps the newest. Another user's very same
// events are in the log throughout, so a filter that ignored the user
// would list double.
func testListEventsFilters(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(seededAt)
	events := eventsAt(user, base)
	recordEvents(t, s, events)
	recordEvents(t, s, eventsAt(unknownUser(t), base))

	linearChanges := store.EventFilter{Connectors: []string{"linear"}, Kinds: []store.EventKind{store.EventToolAdded, store.EventToolChanged}}

	tests := []struct {
		name   string
		filter store.EventFilter
		want   []store.Event
	}{
		{"limit keeps the newest", store.EventFilter{Limit: 2}, newestFirst(events)[:2]},
		{"since is inclusive", store.EventFilter{Since: base.Add(10 * time.Second), Limit: 10},
			newestFirst(events)[:4]},
		{"one connector", store.EventFilter{Connectors: []string{"linear"}, Limit: 10},
			[]store.Event{events[13], events[12], events[5], events[1], events[0]}},
		{"two connectors", store.EventFilter{Connectors: []string{"slack", "notion"}, Limit: 10},
			[]store.Event{events[11], events[10], events[4], events[3]}},
		{"no connector, the token and secret events'", store.EventFilter{Connectors: []string{""}, Limit: 10},
			[]store.Event{events[9], events[8], events[7], events[6]}},
		{"a connector no event names", store.EventFilter{Connectors: []string{"gmail"}, Limit: 10}, nil},
		{"one kind", store.EventFilter{Kinds: []store.EventKind{store.EventToolChanged}, Limit: 10},
			[]store.Event{events[1]}},
		{"two kinds", store.EventFilter{Kinds: []store.EventKind{store.EventTokenCreated, store.EventTokenRevoked}, Limit: 10},
			[]store.Event{events[7], events[6]}},
		{"a kind that is not one matches nothing", store.EventFilter{Kinds: []store.EventKind{"tool_renamed"}, Limit: 10}, nil},
		{"filters combine", store.EventFilter{Connectors: linearChanges.Connectors, Kinds: linearChanges.Kinds, Limit: 10},
			[]store.Event{events[1], events[0]}},
		{"filters combine, then the limit", store.EventFilter{Connectors: linearChanges.Connectors, Kinds: linearChanges.Kinds, Limit: 1},
			[]store.Event{events[1]}},
		{"since with a connector and a kind", store.EventFilter{Connectors: []string{"linear"},
			Kinds: []store.EventKind{store.EventToolAdded}, Since: base.Add(time.Second), Limit: 10}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.filter
			f.UserID = user

			if diff := cmp.Diff(decodedDetail(t, tt.want), decodedDetail(t, listEvents(t, s, f)), ignoreEventID(), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("ListEvents (-want +got):\n%s", diff)
			}
		})
	}
}

// testListEventsNeverListsAnotherUsersEvents: a listing is the user's own
// events only; the other user's identical events are never in it, and are
// all in the other user's own.
func testListEventsNeverListsAnotherUsersEvents(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	other := unknownUser(t)
	base := time.UnixMilli(seededAt)
	recordEvents(t, s, eventsAt(user, base))
	recordEvents(t, s, eventsAt(other, base))

	for _, u := range []string{user, other} {
		got := listEvents(t, s, store.EventFilter{UserID: u, Limit: 100})

		if len(got) != 14 {
			t.Errorf("ListEvents listed %d events, want 14", len(got))
		}

		for _, e := range got {
			if e.UserID != u {
				t.Errorf("a listing for one user holds an event of another's")
			}
		}
	}
}

// testListEventsRejectsNonPositiveLimit: a listing needs a limit, so a
// caller cannot ask for the whole log by leaving it out.
func testListEventsRejectsNonPositiveLimit(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)

	for _, limit := range []int{0, -1} {
		if _, err := s.ListEvents(context.Background(), store.EventFilter{UserID: user, Limit: limit}); err == nil {
			t.Errorf("ListEvents(limit %d): err = nil, want an error", limit)
		}
	}
}

// testPruneEventsDeletesOnlyTheUsersOlderEvents: the prune deletes the
// user's events that happened before the cutoff, the one at the cutoff
// staying, and nothing of another user's; it counts what it deleted, so a
// second prune over the same events reports 0.
func testPruneEventsDeletesOnlyTheUsersOlderEvents(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	other := unknownUser(t)
	base := time.UnixMilli(seededAt)
	events := eventsAt(user, base)
	recordEvents(t, s, events)
	recordEvents(t, s, eventsAt(other, base))

	// before is exclusive: the event at base+10s stays.
	before := base.Add(10 * time.Second)

	n, err := s.PruneEvents(ctx, user, before)

	if err != nil {
		t.Fatalf("PruneEvents: %v", err)
	}

	if n != 10 {
		t.Errorf("PruneEvents deleted %d, want 10", n)
	}

	got := listEvents(t, s, store.EventFilter{UserID: user, Limit: 10})

	if diff := cmp.Diff(decodedDetail(t, newestFirst(events)[:4]), decodedDetail(t, got), ignoreEventID()); diff != "" {
		t.Errorf("user's events after the prune (-want +got):\n%s", diff)
	}

	if got := listEvents(t, s, store.EventFilter{UserID: other, Limit: 100}); len(got) != 14 {
		t.Errorf("other user's events after the prune = %d, want 14", len(got))
	}

	if n, err := s.PruneEvents(ctx, user, before); err != nil {
		t.Fatalf("second PruneEvents: %v", err)
	} else if n != 0 {
		t.Errorf("second PruneEvents deleted %d, want 0", n)
	}
}

// retire sets retired_at on the user's versions of connector at any time,
// as a sync does at its own when it replaces or removes a definition. Raw
// SQL, so a prune can be tested against retirements long before any
// retained cutoff.
func retire(t *testing.T, db Database, user, connector string, at time.Time) {
	t.Helper()

	if _, err := db.SQL(t).ExecContext(context.Background(),
		`UPDATE tool_versions SET retired_at = $3 WHERE user_id = $1 AND connector = $2`,
		user, connector, db.TimeArg(at)); err != nil {
		t.Fatalf("retire %s: %v", connector, err)
	}
}

// testPruneToolVersionsDeletesOnlyWhatNothingRetainedReferences: the prune
// deletes a version that was retired before the cutoff and that no retained
// call or event of the user's references, and nothing else. A call keeps a
// version by its definition hash, and an event by either of its two hashes,
// the one a change made and the one it replaced. A reference that was itself
// pruned keeps nothing, so a version goes once its last reference has
// expired. A current version is never deleted, a version retired after the
// cutoff stays until the cutoff passes it, and another user's rows keep
// nothing and are touched by nothing. Each prune counts what it deleted.
func testPruneToolVersionsDeletesOnlyWhatNothingRetainedReferences(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	other := unknownUser(t)
	addUser(t, db, other)

	base := time.UnixMilli(seededAt)
	cutoff := base.Add(2 * time.Hour) // the first prune's
	old := base.Add(time.Hour)        // retired long enough for it
	late := base.Add(3 * time.Hour)   // retired after it
	keptAt := base.Add(5 * time.Hour) // when the references that outlive it were made
	newDefinition := hash32('9')      // a change's new definition, which no version here is

	// One tool per connector, so one version per case, each with a hash of
	// its own. Every version but late and current is retired at old.
	oldOnes := []string{"unreferenced", "by_call", "by_event", "by_previous", "by_pruned_call",
		"by_pruned_event", "by_foreign_call", "by_foreign_event"}
	hashes := map[string][]byte{}

	for _, connector := range append(slices.Clone(oldOnes), "current", "late") {
		tl := tool(t, connector, "one", "On "+connector+".", 1)
		hashes[connector] = store.DefinitionHash(tl.Definition)
		apply(t, s, user, connector, tl)
	}

	theirs := tool(t, "theirs", "one", "Another user's.", 1)
	apply(t, s, other, "theirs", theirs)

	// The upgrade: the catalog is seeded as it stands, and nothing has
	// a history before it.
	forgetHistory(t, db, user)
	forgetHistory(t, db, other)

	classes := (&classifier{class: store.ToolWrite}).classOf

	if n, err := s.SeedToolVersions(ctx, user, classes, base); err != nil || n != 10 {
		t.Fatalf("SeedToolVersions: %d versions, %v; want 10, nil", n, err)
	}

	if n, err := s.SeedToolVersions(ctx, other, classes, base); err != nil || n != 1 {
		t.Fatalf("SeedToolVersions for the other user: %d versions, %v; want 1, nil", n, err)
	}

	for _, connector := range oldOnes {
		retire(t, db, user, connector, old)
	}

	retire(t, db, user, "late", late)
	retire(t, db, other, "theirs", old)

	// A call names the definition it ran under; an event of a change names
	// the definition it made and the one it replaced.
	call := func(user, connector string, at time.Time) store.Call {
		return store.Call{UserID: user, Connector: connector, Tool: "one", StartedAt: at, Duration: ms(12),
			Result: store.CallOK, Class: "write", DefinitionHash: hashes[connector], Door: "mcp"}
	}

	event := func(user, connector string, at time.Time) store.Event {
		return store.Event{UserID: user, At: at, Kind: store.EventToolChanged, Connector: connector, Subject: "one",
			DefinitionHash: newDefinition, PreviousDefinitionHash: hashes[connector]}
	}

	// The references that outlive the first cutoff...
	recordCalls(t, s, []store.Call{call(user, "by_call", keptAt), call(other, "by_foreign_call", keptAt)})
	recordEvents(t, s, []store.Event{
		{UserID: user, At: keptAt, Kind: store.EventToolChanged, Connector: "by_event", Subject: "one", DefinitionHash: hashes["by_event"]},
		event(user, "by_previous", keptAt),
		event(other, "by_foreign_event", keptAt),
	})
	// ... and those that do not.
	recordCalls(t, s, []store.Call{call(user, "by_pruned_call", old)})
	recordEvents(t, s, []store.Event{event(user, "by_pruned_event", old)})

	// The call log and the event log are pruned by their own retentions
	// first, as the daemon does.
	if n, err := s.PruneCalls(ctx, user, cutoff); err != nil || n != 1 {
		t.Fatalf("PruneCalls: %d deleted, %v; want 1, nil", n, err)
	}

	if n, err := s.PruneEvents(ctx, user, cutoff); err != nil || n != 1 {
		t.Fatalf("PruneEvents: %d deleted, %v; want 1, nil", n, err)
	}

	// check fails unless every version in gone is deleted and every one in
	// kept is still there, and the other user's version is untouched.
	check := func(after string, gone, kept []string) {
		t.Helper()

		for _, connector := range gone {
			if !versionMissing(t, s, user, connector, hashes[connector]) {
				t.Errorf("%s is still there after %s", connector, after)
			}
		}

		for _, connector := range kept {
			getToolVersion(t, s, user, connector, hashes[connector])
		}

		getToolVersion(t, s, other, "theirs", store.DefinitionHash(theirs.Definition))
	}

	pruneVersions := func(after string, at time.Time, want int64) {
		t.Helper()

		n, err := s.PruneToolVersions(ctx, user, at)

		if err != nil {
			t.Fatalf("PruneToolVersions %s: %v", after, err)
		}

		if n != want {
			t.Errorf("PruneToolVersions %s deleted %d, want %d", after, n, want)
		}
	}

	// The old versions that nothing retained keeps: the unreferenced one,
	// those whose reference was pruned, and those another user names.
	pruneVersions("at the first cutoff", cutoff, 5)
	check("the first prune",
		[]string{"unreferenced", "by_pruned_call", "by_pruned_event", "by_foreign_call", "by_foreign_event"},
		[]string{"by_call", "by_event", "by_previous", "current", "late"})

	// The references expire, and the versions they kept go with them.
	if n, err := s.PruneCalls(ctx, user, keptAt.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("PruneCalls: %d deleted, %v; want 1, nil", n, err)
	}

	if n, err := s.PruneEvents(ctx, user, keptAt.Add(time.Hour)); err != nil || n != 2 {
		t.Fatalf("PruneEvents: %d deleted, %v; want 2, nil", n, err)
	}

	pruneVersions("once the references are gone", cutoff, 3)
	check("the second prune", []string{"by_call", "by_event", "by_previous"}, []string{"current", "late"})

	// A later cutoff takes the late retirement; the current version stays.
	pruneVersions("at a later cutoff", late.Add(time.Hour), 1)
	check("the third prune", []string{"late"}, []string{"current"})

	pruneVersions("again", late.Add(time.Hour), 0)
}

// testGetToolVersionReturnsTheDefinitionAsStored: GetToolVersion returns
// the definition byte for byte, the odd bytes Postgres treats specially
// included, and ErrNotFound for another user's version, for a hash no
// version has, and for a connector the version is not on, which read alike
// so that none can be told from another.
func testGetToolVersionReturnsTheDefinitionAsStored(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	other := unknownUser(t)

	defs := []json.RawMessage{
		// Extra whitespace and a newline between JSON tokens; the
		// continuation lines are at column 0, so their bytes are exact.
		json.RawMessage(`{  "name" :  "spaced" ,
"description" : "odd whitespace",
"inputSchema" : { "type" : "object" } }`),
		json.RawMessage(`{"name":"nully","description":"nul \u0000 here","inputSchema":{"type":"object"}}`),
		json.RawMessage(`{"name":"exponent","description":"powers of ten","inputSchema":{"type":"object","properties":{"limit":{"type":"number","maximum":1e5}}}}`),
	}

	var tools []store.Tool

	for i, def := range defs {
		tl, err := store.NewTool("linear", def, []byte{byte(i + 1)})

		if err != nil {
			t.Fatalf("NewTool(%s): %v", def, err)
		}

		tl.Class = store.ToolDestructive
		tools = append(tools, tl)
	}

	apply(t, s, user, "linear", tools...)
	forgetHistory(t, db, user)
	at := time.UnixMilli(seededAt)

	if n, err := s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolRead}).classOf, at); err != nil || n != 3 {
		t.Fatalf("SeedToolVersions: %d versions, %v; want 3, nil", n, err)
	}

	for i, tl := range tools {
		want := store.ToolVersion{
			UserID: user, Connector: "linear", Name: tl.Name, DefinitionHash: store.DefinitionHash(defs[i]),
			Class: store.ToolRead, Definition: defs[i], FirstSeen: at, LastSeen: at,
		}

		if diff := cmp.Diff(want, getToolVersion(t, s, user, "linear", want.DefinitionHash)); diff != "" {
			t.Errorf("GetToolVersion(%s) (-want +got):\n%s", tl.Name, diff)
		}

		// Another user's version, an unknown hash, and another connector.
		for _, lookup := range []struct {
			user, connector string
			hash            []byte
		}{
			{other, "linear", want.DefinitionHash},
			{user, "linear", hash32('z')},
			{user, "github", want.DefinitionHash},
		} {
			if got, err := s.GetToolVersion(ctx, lookup.user, lookup.connector, lookup.hash); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetToolVersion(%s, %s, %x) = %+v, %v; want ErrNotFound", lookup.user, lookup.connector, lookup.hash, got, err)
			}
		}
	}
}

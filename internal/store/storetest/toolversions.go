package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/atomicpages/wayfindr/internal/store"
)

// seededAt is when every SeedToolVersions in these tests ran, in Unix
// milliseconds, so it survives both drivers' round trips.
const seededAt = 1_763_000_000_000

// definedLinear is a catalog entry of the linear connector with a literal
// definition and a one-byte content hash, as tool builds one from a
// generated definition.
func definedLinear(t *testing.T, definition string, contentHash byte) store.Tool {
	t.Helper()

	return entry(t, contentHash, store.ToolDestructive, definition)
}

// classifier is a classOf for SeedToolVersions. A definition is class,
// unless byName has an entry for the tool it names, and Asked holds every
// definition it was asked about, in order.
type classifier struct {
	class  store.ToolClass
	byName map[string]store.ToolClass
	Asked  []json.RawMessage
}

func (c *classifier) classOf(definition json.RawMessage) store.ToolClass {
	c.Asked = append(c.Asked, definition)

	if class, ok := c.byName[definedName(definition)]; ok {
		return class
	}

	return c.class
}

// definedName is the name a tool definition declares.
func definedName(definition json.RawMessage) string {
	var d struct {
		Name string `json:"name"`
	}

	_ = json.Unmarshal(definition, &d)

	return d.Name
}

// getToolVersion returns the user's version on connector as GetToolVersion
// reads it.
func getToolVersion(t *testing.T, s store.Store, user, connector string, hash []byte) store.ToolVersion {
	t.Helper()

	v, err := s.GetToolVersion(context.Background(), user, connector, hash)

	if err != nil {
		t.Fatalf("GetToolVersion(%s, %x): %v", connector, hash, err)
	}

	return v
}

// versionMissing reports whether GetToolVersion finds no version.
func versionMissing(t *testing.T, s store.Store, user, connector string, hash []byte) bool {
	t.Helper()

	_, err := s.GetToolVersion(context.Background(), user, connector, hash)

	if errors.Is(err, store.ErrNotFound) {
		return true
	}

	t.Errorf("GetToolVersion(%s, %x): err = %v, want ErrNotFound", connector, hash, err)

	return false
}

// forgetHistory leaves user's catalog as it was before the definition
// history existed (ADR 0027): no stored definition hash, and no version.
// No store method makes it, since a sync now writes both. SeedToolVersions
// then backfills and seeds it, as the upgrade does.
func forgetHistory(t *testing.T, db Database, user string) {
	t.Helper()
	ctx := context.Background()

	for _, stmt := range []string{
		`UPDATE tools SET definition_hash = NULL WHERE user_id = $1`,
		`DELETE FROM tool_versions WHERE user_id = $1`,
	} {
		if _, err := db.SQL(t).ExecContext(ctx, stmt, user); err != nil {
			t.Fatalf("%s user %s: %v", stmt, user, err)
		}
	}
}

// upgrade leaves user's catalog as the upgrade to the definition history
// did, and returns when the seeding ran: the catalog has no definition
// hashes and no versions, and SeedToolVersions backfills and seeds it,
// classing each definition as classOf classes it. It emits no events, so
// the first sync after it reports only real differences.
func upgrade(t *testing.T, db Database, s store.Store, user string, classOf func(json.RawMessage) store.ToolClass) time.Time {
	t.Helper()
	forgetHistory(t, db, user)

	at := time.UnixMilli(seededAt)

	if _, err := s.SeedToolVersions(context.Background(), user, classOf, at); err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	return at
}

// addUser inserts a second user row, which no store method does: the store
// has the one local user, and a definition history is each user's own.
func addUser(t *testing.T, db Database, id string) {
	t.Helper()

	if _, err := db.SQL(t).ExecContext(context.Background(), `INSERT INTO users (id, created_at) VALUES ($1, $2)`,
		id, db.TimeArg(time.UnixMilli(seededAt))); err != nil {
		t.Fatalf("insert user: %v", err)
	}
}

// expectedHash applies ADR 0027 directly to variable fixtures, independently
// of the store's definition handling. Fixed vectors live in definitionhash.go.
func expectedHash(def []byte) []byte {
	h := sha256.New()
	h.Write(def)

	return h.Sum(nil)
}

// hashedTools reads each named tool back with GetTool and checks that it
// carries the definition want gives it and the hash of that definition.
func hashedTools(t *testing.T, s store.Store, user, connector string, want map[string]string, when string) {
	t.Helper()

	for name, def := range want {
		got, err := s.GetTool(context.Background(), user, connector, name)

		if err != nil {
			t.Errorf("GetTool(%s.%s) %s: %v", connector, name, when, err)

			continue
		}

		if !bytes.Equal(got.Definition, []byte(def)) || !bytes.Equal(got.DefinitionHash, expectedHash([]byte(def))) {
			t.Errorf("GetTool(%s.%s) %s: definition %s, hash %x; want %s, %x", connector, name, when,
				got.Definition, got.DefinitionHash, def, expectedHash([]byte(def)))
		}
	}
}

// testSeedToolVersionsBackfillsTheHashAndSeedsAVersion: a tool stored
// before the definition hash column reads back with none. SeedToolVersions
// gives it the hash of its stored definition and a version under that hash,
// classed as classOf classes the stored definition, first seen and last
// seen at now, and not retired. Afterwards every read that returns the
// definition carries the hash: GetTool, PendingEmbeddings, and Search,
// which SQLite serves from an index built before the backfill.
func testSeedToolVersionsBackfillsTheHashAndSeedsAVersion(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	issue := tool(t, "linear", "create_issue", "Creates an issue.", 1)
	teams := tool(t, "github", "list_teams", "Lists teams.", 2)
	apply(t, s, user, "linear", issue)
	apply(t, s, user, "github", teams)
	forgetHistory(t, db, user)

	for _, tl := range []store.Tool{issue, teams} {
		got, err := s.GetTool(ctx, user, tl.Connector, tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s) before the backfill: %v", tl.Name, err)
		}

		if got.DefinitionHash != nil {
			t.Errorf("GetTool(%s) before the backfill: DefinitionHash = %x, want none", tl.Name, got.DefinitionHash)
		}
	}

	classes := &classifier{class: store.ToolWrite}
	at := time.UnixMilli(seededAt)

	n, err := s.SeedToolVersions(ctx, user, classes.classOf, at)

	if err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	if n != 2 {
		t.Errorf("SeedToolVersions seeded %d versions, want 2", n)
	}

	// classOf was asked about each stored definition, as stored.
	var defs []json.RawMessage

	for _, tl := range []store.Tool{issue, teams} {
		defs = append(defs, tl.Definition)
	}

	if diff := cmp.Diff(defs, classes.Asked, cmpopts.SortSlices(func(a, b json.RawMessage) bool { return string(a) < string(b) })); diff != "" {
		t.Errorf("classOf was asked about (-want +got):\n%s", diff)
	}

	for _, tl := range []store.Tool{issue, teams} {
		hash := expectedHash(tl.Definition)
		want := store.ToolVersion{
			UserID: user, Connector: tl.Connector, Name: tl.Name, DefinitionHash: hash,
			Class: store.ToolWrite, Definition: tl.Definition, FirstSeen: at, LastSeen: at,
		}

		if diff := cmp.Diff(want, getToolVersion(t, s, user, tl.Connector, hash)); diff != "" {
			t.Errorf("GetToolVersion(%s) (-want +got):\n%s", tl.Name, diff)
		}
	}

	hashedTools(t, s, user, "linear", map[string]string{"create_issue": string(issue.Definition)}, "after the backfill")
	hashedTools(t, s, user, "github", map[string]string{"list_teams": string(teams.Definition)}, "after the backfill")

	pending, err := s.PendingEmbeddings(ctx, user, "m1", 10)

	if err != nil {
		t.Fatalf("PendingEmbeddings: %v", err)
	}

	if len(pending) != 2 {
		t.Fatalf("PendingEmbeddings listed %d tools, want 2", len(pending))
	}

	for _, tl := range pending {
		if !bytes.Equal(tl.DefinitionHash, expectedHash(tl.Definition)) {
			t.Errorf("PendingEmbeddings(%s): DefinitionHash = %x, want the hash of its definition, %x", tl.Name, tl.DefinitionHash, expectedHash(tl.Definition))
		}
	}

	page := search(t, s, store.SearchQuery{UserID: user, Text: "issue", Page: 1, Size: 5})

	if len(page.Tools) != 1 || page.Tools[0].Name != "create_issue" {
		t.Fatalf("Search(issue) returned %v, want create_issue alone", qualified(page))
	}

	if diff := cmp.Diff(expectedHash(issue.Definition), page.Tools[0].DefinitionHash); diff != "" {
		t.Errorf("Search result's DefinitionHash (-want +got):\n%s", diff)
	}
}

// testSeedToolVersionsAgainSeedsNothingAndChangesNothing: a second run
// seeds nothing, and leaves what the first wrote: the hash, and a version
// that keeps its class from the first run and its first_seen and last_seen,
// though the second run comes later and would class the tool otherwise.
func testSeedToolVersionsAgainSeedsNothingAndChangesNothing(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	issue := tool(t, "linear", "create_issue", "Creates an issue.", 1)
	apply(t, s, user, "linear", issue)
	forgetHistory(t, db, user)

	at := time.UnixMilli(seededAt)

	n, err := s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolWrite}).classOf, at)

	if err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	if n != 1 {
		t.Fatalf("SeedToolVersions seeded %d versions, want 1", n)
	}

	hash := expectedHash(issue.Definition)
	before := getToolVersion(t, s, user, "linear", hash)

	later := at.Add(72 * time.Hour)

	n, err = s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolDestructive}).classOf, later)

	if err != nil {
		t.Fatalf("SeedToolVersions again: %v", err)
	}

	if n != 0 {
		t.Errorf("second SeedToolVersions seeded %d versions, want 0", n)
	}

	if diff := cmp.Diff(before, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("GetToolVersion after the second run (-before +after):\n%s", diff)
	}

	if !before.FirstSeen.Equal(at) || !before.LastSeen.Equal(at) || before.Class != store.ToolWrite {
		t.Errorf("first run's version = first seen %v, last seen %v, class %q; want %v, %v, %q",
			before.FirstSeen, before.LastSeen, before.Class, at, at, store.ToolWrite)
	}

	hashedTools(t, s, user, "linear", map[string]string{"create_issue": string(issue.Definition)}, "after the second run")
}

// testSeedToolVersionsKeepsEachUsersHistoryApart: two users with the same
// connector, tool, and definition each get their own version, with the
// class each seeding gave, and one user's seeding touches nothing of the
// other's: not its hash, and not its version.
func testSeedToolVersionsKeepsEachUsersHistoryApart(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	other := unknownUser(t)
	addUser(t, db, other)

	same := tool(t, "linear", "create_issue", "Creates an issue.", 1)
	apply(t, s, user, "linear", same)
	apply(t, s, other, "linear", same)
	forgetHistory(t, db, user)
	forgetHistory(t, db, other)

	at := time.UnixMilli(seededAt)
	hash := expectedHash(same.Definition)

	n, err := s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolRead}).classOf, at)

	if err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	if n != 1 {
		t.Fatalf("SeedToolVersions seeded %d versions, want 1", n)
	}

	mine := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "create_issue", DefinitionHash: hash,
		Class: store.ToolRead, Definition: same.Definition, FirstSeen: at, LastSeen: at,
	}

	if diff := cmp.Diff(mine, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("GetToolVersion (-want +got):\n%s", diff)
	}

	// The other user's tool is as it was: no hash, and no version.
	if got, err := s.GetTool(ctx, other, "linear", "create_issue"); err != nil {
		t.Fatalf("GetTool for the other user: %v", err)
	} else if got.DefinitionHash != nil {
		t.Errorf("GetTool for the other user: DefinitionHash = %x, want none", got.DefinitionHash)
	}

	if !versionMissing(t, s, other, "linear", hash) {
		t.Error("the other user has a version from this user's seeding")
	}

	later := at.Add(time.Hour)

	if n, err := s.SeedToolVersions(ctx, other, (&classifier{class: store.ToolDestructive}).classOf, later); err != nil {
		t.Fatalf("SeedToolVersions for the other user: %v", err)
	} else if n != 1 {
		t.Errorf("SeedToolVersions for the other user seeded %d versions, want 1", n)
	}

	theirs := store.ToolVersion{
		UserID: other, Connector: "linear", Name: "create_issue", DefinitionHash: hash,
		Class: store.ToolDestructive, Definition: same.Definition, FirstSeen: later, LastSeen: later,
	}

	if diff := cmp.Diff(theirs, getToolVersion(t, s, other, "linear", hash)); diff != "" {
		t.Errorf("GetToolVersion for the other user (-want +got):\n%s", diff)
	}

	// This user's version is as its own seeding left it.
	if diff := cmp.Diff(mine, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("GetToolVersion after the other user's seeding (-want +got):\n%s", diff)
	}
}

// testSeedToolVersionsKeepsEachConnectorsHistoryApart: the same tool name
// and definition on two connectors are two versions, each on its connector,
// though their hashes are equal.
func testSeedToolVersionsKeepsEachConnectorsHistoryApart(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	linear := tool(t, "linear", "create_issue", "Creates an issue.", 1)
	github := tool(t, "github", "create_issue", "Creates an issue.", 1)
	apply(t, s, user, "linear", linear)
	apply(t, s, user, "github", github)
	forgetHistory(t, db, user)

	at := time.UnixMilli(seededAt)

	n, err := s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolWrite}).classOf, at)

	if err != nil {
		t.Fatalf("SeedToolVersions: %v", err)
	}

	if n != 2 {
		t.Fatalf("SeedToolVersions seeded %d versions, want 2", n)
	}

	hash := expectedHash(linear.Definition)

	for _, connector := range []string{"linear", "github"} {
		want := store.ToolVersion{
			UserID: user, Connector: connector, Name: "create_issue", DefinitionHash: hash,
			Class: store.ToolWrite, Definition: linear.Definition, FirstSeen: at, LastSeen: at,
		}

		if diff := cmp.Diff(want, getToolVersion(t, s, user, connector, hash)); diff != "" {
			t.Errorf("GetToolVersion(%s) (-want +got):\n%s", connector, diff)
		}
	}
}

// testSeedToolVersionsWritesNothingWhenAClassIsNotOneOfTheThree: a classOf
// that gives a class outside the three fails the seeding, and the
// transaction leaves nothing behind, not even for the tools it had already
// hashed and seeded: no tool has a hash, none has a version, and the next
// run seeds every one. Each case classes one tool badly and the rest well,
// so the failure is the bad class's own.
func testSeedToolVersionsWritesNothingWhenAClassIsNotOneOfTheThree(t *testing.T, newDatabase NewDatabase) {
	tests := []struct {
		name string
		bad  store.ToolClass
	}{
		{"a class outside the three", "owner"},
		{"no class", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			db := newDatabase(t)
			s, user := newStoreOn(t, db)
			tools := []store.Tool{
				tool(t, "linear", "a_first", "First.", 1),
				tool(t, "linear", "b_bad", "Bad.", 2),
				tool(t, "linear", "c_last", "Last.", 3),
			}
			apply(t, s, user, "linear", tools...)
			forgetHistory(t, db, user)

			classes := &classifier{class: store.ToolRead, byName: map[string]store.ToolClass{"b_bad": tt.bad}}

			if _, err := s.SeedToolVersions(ctx, user, classes.classOf, time.UnixMilli(seededAt)); err == nil {
				t.Fatalf("SeedToolVersions with class %q: err = nil, want an error", tt.bad)
			}

			for _, tl := range tools {
				got, err := s.GetTool(ctx, user, "linear", tl.Name)

				if err != nil {
					t.Fatalf("GetTool(%s) after the failure: %v", tl.Name, err)
				}

				if got.DefinitionHash != nil {
					t.Errorf("GetTool(%s) after the failure: DefinitionHash = %x, want none", tl.Name, got.DefinitionHash)
				}

				if !versionMissing(t, s, user, "linear", expectedHash(tl.Definition)) {
					t.Errorf("%s has a version after the failure", tl.Name)
				}
			}

			// The next run finds nothing half-done: it seeds every tool.
			n, err := s.SeedToolVersions(ctx, user, (&classifier{class: store.ToolRead}).classOf, time.UnixMilli(seededAt))

			if err != nil {
				t.Fatalf("SeedToolVersions after the failure: %v", err)
			}

			if n != int64(len(tools)) {
				t.Errorf("SeedToolVersions after the failure seeded %d versions, want %d", n, len(tools))
			}
		})
	}
}

// testApplySyncStoresTheDefinitionHashOfEveryToolItWrites: a sync stores
// the hash of each definition it writes, on each of its three writes: a new
// tool, one whose content hash changed, and one whose content hash did not
// change but whose definition did, a schema-only change that the content
// hash alone missed. The hash is the definition's, never the caller's:
// every tool goes in carrying a stale one, and so does its version.
func testApplySyncStoresTheDefinitionHashOfEveryToolItWrites(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	const (
		kept = `{"name":"kept","description":"Unchanged.","inputSchema":{"type":"object"}}`
		// edited: new text, so a new content hash.
		editedOld = `{"name":"edited","description":"Old text.","inputSchema":{"type":"object"}}`
		edited    = `{"name":"edited","description":"New text.","inputSchema":{"type":"object"}}`
		// schema: the same text under a changed input schema, so the same
		// content hash.
		schemaOld = `{"name":"schema","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}}}`
		schema    = `{"name":"schema","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"integer"}}}}`
		added     = `{"name":"added","description":"Brand new.","inputSchema":{"type":"object"}}`
	)

	stale := []byte("the hash the caller left on the tool")

	carrying := func(tl store.Tool) store.Tool {
		tl.DefinitionHash = stale

		return tl
	}

	apply(t, s, user, "linear",
		carrying(definedLinear(t, kept, 1)),
		carrying(definedLinear(t, editedOld, 2)),
		carrying(definedLinear(t, schemaOld, 3)))

	keptBefore, err := s.GetTool(ctx, user, "linear", "kept")

	if err != nil {
		t.Fatalf("GetTool(kept): %v", err)
	}

	got := apply(t, s, user, "linear",
		carrying(definedLinear(t, kept, 1)),
		carrying(definedLinear(t, edited, 9)),
		carrying(definedLinear(t, schema, 3)),
		carrying(definedLinear(t, added, 4)))

	// Every tool but kept is in the diff: added, edited by its text, and
	// schema by its definition alone, which the content hash missed.
	want := store.CatalogDiff{
		Connector: "linear",
		Added:     []store.ToolChange{{Name: "added", Class: store.ToolDestructive, DefinitionHash: expectedHash([]byte(added))}},
		Changed: []store.ToolChange{
			{
				Name: "edited", Class: store.ToolDestructive, DefinitionHash: expectedHash([]byte(edited)),
				PreviousClass: store.ToolDestructive, PreviousDefinitionHash: expectedHash([]byte(editedOld)),
				Changed: []string{store.ChangeDescription},
			},
			{
				Name: "schema", Class: store.ToolDestructive, DefinitionHash: expectedHash([]byte(schema)),
				PreviousClass: store.ToolDestructive, PreviousDefinitionHash: expectedHash([]byte(schemaOld)),
				Changed: []string{store.ChangeInputSchema},
			},
		},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	hashedTools(t, s, user, "linear", map[string]string{
		"kept": kept, "edited": edited, "schema": schema, "added": added,
	}, "after the second sync")

	if !bytes.Equal(keptBefore.DefinitionHash, expectedHash([]byte(kept))) {
		t.Errorf("kept's hash after the first sync = %x, want %x", keptBefore.DefinitionHash, expectedHash([]byte(kept)))
	}

	// The schema-only change moved the hash, as the definition moved.
	schemaAfter, err := s.GetTool(ctx, user, "linear", "schema")

	if err != nil {
		t.Fatalf("GetTool(schema): %v", err)
	}

	if bytes.Equal(schemaAfter.DefinitionHash, expectedHash([]byte(schemaOld))) {
		t.Errorf("schema's hash after a schema-only change is still the old definition's, %x", schemaAfter.DefinitionHash)
	}

	// Each listed tool's version is under the hash its definition was
	// given, which the caller's stale hash is not; each replaced one's is
	// retired, and the first sync's were made at its time.
	for name, def := range map[string]string{"kept": kept, "edited": edited, "schema": schema, "added": added} {
		wantVersion := store.ToolVersion{
			UserID: user, Connector: "linear", Name: name, DefinitionHash: expectedHash([]byte(def)),
			Class: store.ToolDestructive, Definition: json.RawMessage(def), FirstSeen: time.UnixMilli(appliedAt), LastSeen: time.UnixMilli(appliedAt),
		}

		if diff := cmp.Diff(wantVersion, getToolVersion(t, s, user, "linear", wantVersion.DefinitionHash)); diff != "" {
			t.Errorf("GetToolVersion(%s) (-want +got):\n%s", name, diff)
		}
	}

	for name, def := range map[string]string{"edited": editedOld, "schema": schemaOld} {
		old := getToolVersion(t, s, user, "linear", expectedHash([]byte(def)))

		if old.RetiredAt == nil || !old.RetiredAt.Equal(time.UnixMilli(appliedAt)) {
			t.Errorf("the version %s replaced is retired at %v, want %v", name, old.RetiredAt, time.UnixMilli(appliedAt))
		}
	}
}

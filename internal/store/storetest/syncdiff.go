package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

// The tests in this file are what one sync reports and what it keeps of the
// definition history (ADR 0027): a change is detected by the definition,
// the diff is what the committed sync changed, and the versions move with
// the catalog, in the same transaction. They start from the upgrade, the
// catalog as SeedToolVersions left it, since the first sync after it must
// report only real differences.

// syncedAt is when the first sync after the upgrade runs in these tests, in
// Unix milliseconds: a minute after the seeding.
const syncedAt = seededAt + 60_000

// embedText embeds each tool under m1 with the same two-dimensional vector,
// so a sync that clears an embedding can be told from one that keeps it.
func embedText(t *testing.T, s store.Store, user string, tools ...store.Tool) {
	t.Helper()
	vecs := make([][]float32, len(tools))

	for i := range vecs {
		vecs[i] = []float32{1, 2}
	}

	embedAs(t, s, user, "m1", tools, vecs...)
}

// checkEmbedding reports whether the linear entry's embedding is as kept
// says: kept, the vector embedText stored under m1, or cleared, none at all.
func checkEmbedding(t *testing.T, s store.Store, user, name string, kept bool) {
	t.Helper()

	got, err := s.GetTool(context.Background(), user, "linear", name)

	if err != nil {
		t.Errorf("GetTool(%s): %v", name, err)

		return
	}

	if kept {
		if diff := cmp.Diff([]float32{1, 2}, got.Embedding); diff != "" || got.EmbeddingModel != "m1" {
			t.Errorf("%s's embedding after the sync = %v from %q, want it kept as [1 2] from m1", name, got.Embedding, got.EmbeddingModel)
		}

		return
	}

	if got.Embedding != nil || got.EmbeddingModel != "" {
		t.Errorf("%s's embedding after the sync = %v from %q, want it cleared", name, got.Embedding, got.EmbeddingModel)
	}
}

// testApplySyncOfAnUnchangedCatalogReportsAnEmptyDiff: the first sync after
// the upgrade finds the catalog as the seeding left it. It changes nothing
// it can report, the diff is empty; it clears no embedding; and of each
// version it moves only last_seen, first_seen and retired_at staying as
// they were.
func testApplySyncOfAnUnchangedCatalogReportsAnEmptyDiff(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	x := tool(t, "linear", "x", "X.", 1)
	y := tool(t, "linear", "y", "Y.", 2)
	apply(t, s, user, "linear", x, y)
	seeded := upgrade(t, db, s, user, (&classifier{class: store.ToolDestructive}).classOf)
	embedText(t, s, user, x, y)

	at := time.UnixMilli(syncedAt)
	got := applyAt(t, s, user, "linear", at, x, y)

	if diff := cmp.Diff(store.CatalogDiff{Connector: "linear"}, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	for _, tl := range []store.Tool{x, y} {
		want := store.ToolVersion{
			UserID: user, Connector: "linear", Name: tl.Name, DefinitionHash: store.DefinitionHash(tl.Definition),
			Class: store.ToolDestructive, Definition: tl.Definition, FirstSeen: seeded, LastSeen: at,
		}

		if diff := cmp.Diff(want, getToolVersion(t, s, user, "linear", want.DefinitionHash)); diff != "" {
			t.Errorf("GetToolVersion(%s) (-want +got):\n%s", tl.Name, diff)
		}

		checkEmbedding(t, s, user, tl.Name, true)
	}

	if got, err := s.LastSync(ctx, user, "linear"); err != nil || !got.At.Equal(at) || got.Error != "" {
		t.Errorf("LastSync = %+v, %v; want the sync at %v, successful", got, err, at)
	}
}

// testApplySyncAfterUpgradeReportsWhatChanged: a sync after the upgrade
// that changes one tool's definition reports one change with both hashes,
// the class it had and the class it has, and what differed, field by field
// as JSON. The version it replaced is retired at the sync and keeps the
// class the seeding gave it; the one it made is current. Only a change of
// the embedded text clears the embedding: a required list, an input schema,
// annotations, or any other field may change and the embedding stays.
func testApplySyncAfterUpgradeReportsWhatChanged(t *testing.T, newDatabase NewDatabase) {
	const (
		plain = `{"name":"x","description":"Same text.","inputSchema":{"type":"object"}}`
		query = `{"name":"x","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"a query"}}}}`
	)

	tests := []struct {
		name string
		// previous is the definition the upgrade seeded and next the one
		// the sync lists, under the content hashes and classes named.
		previous, next         string
		previousHash, nextHash byte
		class, previousClass   store.ToolClass
		want                   []string
		// wantEmbedding is whether the embedding survives the sync.
		wantEmbedding bool
	}{
		{
			name:     "the description, which clears the embedding",
			previous: `{"name":"x","description":"Old text.","inputSchema":{"type":"object"}}`, next: plain,
			previousHash: 1, nextHash: 2,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeDescription},
		},
		{
			name:         "the required list alone, which keeps the embedding",
			previous:     query,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"a query"}},"required":["q"]}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeRequired}, wantEmbedding: true,
		},
		{
			name:         "the input schema elsewhere, which keeps the embedding",
			previous:     query,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"integer","description":"a query"}}}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeInputSchema}, wantEmbedding: true,
		},
		{
			name:         "the annotations, and with them the class",
			previous:     plain,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolRead, previousClass: store.ToolDestructive,
			want: []string{store.ChangeAnnotations}, wantEmbedding: true,
		},
		{
			name:         "the annotations, the class kept",
			previous:     `{"name":"x","description":"Same text.","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}`,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true,"title":"Reads x."}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolRead, previousClass: store.ToolRead,
			want: []string{store.ChangeAnnotations}, wantEmbedding: true,
		},
		{
			name:         "the output schema, which keeps the embedding",
			previous:     plain,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeOutputSchema}, wantEmbedding: true,
		},
		{
			name:         "a field outside the named ones, which keeps the embedding",
			previous:     plain,
			next:         `{"name":"x","description":"Same text.","inputSchema":{"type":"object"},"_meta":{"a":1}}`,
			previousHash: 1, nextHash: 1,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeOther}, wantEmbedding: true,
		},
		{
			name:         "the same fields, spaced otherwise, which keeps the embedding",
			previous:     plain,
			next:         `{ "name": "x", "description": "Same text.", "inputSchema": { "type": "object" } }`,
			previousHash: 1, nextHash: 1,
			class: store.ToolDestructive, previousClass: store.ToolDestructive,
			want: []string{store.ChangeOther}, wantEmbedding: true,
		},
		{
			name:         "several fields at once, in a fixed order, the description clearing the embedding",
			previous:     plain,
			next:         `{"name":"x","title":"X","description":"New text.","inputSchema":{"type":"object","properties":{"q":{"type":"string"}},"required":[]},"annotations":{"readOnlyHint":true},"outputSchema":{"type":"object"}}`,
			previousHash: 1, nextHash: 2,
			class: store.ToolRead, previousClass: store.ToolDestructive,
			want: []string{store.ChangeTitle, store.ChangeDescription, store.ChangeInputSchema, store.ChangeRequired, store.ChangeAnnotations, store.ChangeOutputSchema},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newDatabase(t)
			s, user := newStoreOn(t, db)
			old := entry(t, tt.previousHash, tt.previousClass, tt.previous)
			apply(t, s, user, "linear", old)

			classes := &classifier{class: store.ToolRead, byName: map[string]store.ToolClass{"x": tt.previousClass}}
			seeded := upgrade(t, db, s, user, classes.classOf)
			embedText(t, s, user, old)

			next := entry(t, tt.nextHash, tt.class, tt.next)
			at := time.UnixMilli(syncedAt)
			got := applyAt(t, s, user, "linear", at, next)

			want := store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
				Name: "x", Class: tt.class, DefinitionHash: store.DefinitionHash(next.Definition),
				PreviousClass: tt.previousClass, PreviousDefinitionHash: store.DefinitionHash(old.Definition),
				Changed: tt.want,
			}}}

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("diff (-want +got):\n%s", diff)
			}

			// The version the change replaced is retired at the sync. The
			// sync did not see it, so its times are the seeding's.
			replaced := getToolVersion(t, s, user, "linear", store.DefinitionHash(old.Definition))

			if replaced.RetiredAt == nil || !replaced.RetiredAt.Equal(at) {
				t.Errorf("the replaced version is retired at %v, want %v", replaced.RetiredAt, at)
			}

			if !replaced.FirstSeen.Equal(seeded) || !replaced.LastSeen.Equal(seeded) || replaced.Class != tt.previousClass {
				t.Errorf("the replaced version = first seen %v, last seen %v, class %q; want %v, %v, %q",
					replaced.FirstSeen, replaced.LastSeen, replaced.Class, seeded, seeded, tt.previousClass)
			}

			// The one it made is current, first seen then.
			made := store.ToolVersion{
				UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(next.Definition),
				Class: tt.class, Definition: next.Definition, FirstSeen: at, LastSeen: at,
			}

			if diff := cmp.Diff(made, getToolVersion(t, s, user, "linear", made.DefinitionHash)); diff != "" {
				t.Errorf("the made version (-want +got):\n%s", diff)
			}

			hashedTools(t, s, user, "linear", map[string]string{"x": tt.next}, "after the sync")
			checkEmbedding(t, s, user, "x", tt.wantEmbedding)
		})
	}
}

// testApplySyncAfterUpgradeReportsARemovedAndAnAddedTool: a tool the first
// sync after the upgrade no longer lists, one removed while the daemon was
// down, is one removal carrying the hash and the class the seeding gave
// it, and its version is retired; a tool newly listed is one addition, with
// a version of its own; a tool still listed only moves its last_seen.
func testApplySyncAfterUpgradeReportsARemovedAndAnAddedTool(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	keep := tool(t, "linear", "keep", "Kept.", 1)
	gone := entry(t, 2, store.ToolWrite, `{"name":"gone","description":"Goes away.","inputSchema":{"type":"object"}}`)
	fresh := tool(t, "linear", "fresh", "New here.", 3)
	apply(t, s, user, "linear", keep, gone)
	seeded := upgrade(t, db, s, user, (&classifier{class: store.ToolDestructive, byName: map[string]store.ToolClass{"gone": store.ToolWrite}}).classOf)

	at := time.UnixMilli(syncedAt)
	got := applyAt(t, s, user, "linear", at, keep, fresh)

	want := store.CatalogDiff{
		Connector: "linear",
		Added:     []store.ToolChange{{Name: "fresh", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash(fresh.Definition)}},
		Removed: []store.ToolChange{{
			Name: "gone", PreviousClass: store.ToolWrite, PreviousDefinitionHash: store.DefinitionHash(gone.Definition),
		}},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	if _, err := s.GetTool(ctx, user, "linear", "gone"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(gone): err = %v, want ErrNotFound", err)
	}

	// The removed tool's version is retired at the sync, and keeps the
	// seeding's times and class: the entry is gone, the definition is not.
	goneVersion := getToolVersion(t, s, user, "linear", store.DefinitionHash(gone.Definition))

	if goneVersion.RetiredAt == nil || !goneVersion.RetiredAt.Equal(at) {
		t.Errorf("the removed tool's version is retired at %v, want %v", goneVersion.RetiredAt, at)
	}

	if !goneVersion.FirstSeen.Equal(seeded) || !goneVersion.LastSeen.Equal(seeded) || goneVersion.Class != store.ToolWrite {
		t.Errorf("the removed tool's version = first seen %v, last seen %v, class %q; want %v, %v, %q",
			goneVersion.FirstSeen, goneVersion.LastSeen, goneVersion.Class, seeded, seeded, store.ToolWrite)
	}

	keepVersion := getToolVersion(t, s, user, "linear", store.DefinitionHash(keep.Definition))

	if !keepVersion.FirstSeen.Equal(seeded) || !keepVersion.LastSeen.Equal(at) || keepVersion.RetiredAt != nil {
		t.Errorf("the kept tool's version = first seen %v, last seen %v, retired %v; want %v, %v, never",
			keepVersion.FirstSeen, keepVersion.LastSeen, keepVersion.RetiredAt, seeded, at)
	}

	freshVersion := getToolVersion(t, s, user, "linear", store.DefinitionHash(fresh.Definition))

	if !freshVersion.FirstSeen.Equal(at) || !freshVersion.LastSeen.Equal(at) || freshVersion.RetiredAt != nil {
		t.Errorf("the added tool's version = first seen %v, last seen %v, retired %v; want %v, %v, never",
			freshVersion.FirstSeen, freshVersion.LastSeen, freshVersion.RetiredAt, at, at)
	}
}

// testApplySyncMakesAReturningDefinitionCurrentAgain: a tool that changes
// and changes back has its first definition current again: the sync that
// lists it clears the retirement the earlier sync set, and never moves
// first_seen. The definition it replaced is retired at that sync.
func testApplySyncMakesAReturningDefinitionCurrentAgain(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	first := entry(t, 1, store.ToolRead, `{"name":"x","description":"First text.","inputSchema":{"type":"object"}}`)
	second := entry(t, 2, store.ToolDestructive, `{"name":"x","description":"Second text.","inputSchema":{"type":"object"}}`)
	apply(t, s, user, "linear", first)
	seeded := upgrade(t, db, s, user, (&classifier{class: store.ToolRead}).classOf)

	away := time.UnixMilli(syncedAt)
	got := applyAt(t, s, user, "linear", away, second)

	if diff := cmp.Diff([]string{"x"}, changeNames(got.Changed)); diff != "" {
		t.Errorf("Changed when it left (-want +got):\n%s", diff)
	}

	if retired := getToolVersion(t, s, user, "linear", store.DefinitionHash(first.Definition)).RetiredAt; retired == nil || !retired.Equal(away) {
		t.Errorf("the first version, once replaced, is retired at %v, want %v", retired, away)
	}

	back := away.Add(time.Hour)
	got = applyAt(t, s, user, "linear", back, first)

	want := store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
		Name: "x", Class: store.ToolRead, DefinitionHash: store.DefinitionHash(first.Definition),
		PreviousClass: store.ToolDestructive, PreviousDefinitionHash: store.DefinitionHash(second.Definition),
		Changed: []string{store.ChangeDescription},
	}}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff when it returned (-want +got):\n%s", diff)
	}

	// The returning version is current again, and was first seen at the
	// seeding.
	wantFirst := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(first.Definition),
		Class: store.ToolRead, Definition: first.Definition, FirstSeen: seeded, LastSeen: back,
	}

	if diff := cmp.Diff(wantFirst, getToolVersion(t, s, user, "linear", wantFirst.DefinitionHash)); diff != "" {
		t.Errorf("the returning version (-want +got):\n%s", diff)
	}

	// The one it replaced is retired, and was seen only while it was the
	// catalog's.
	wantSecond := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(second.Definition),
		Class: store.ToolDestructive, Definition: second.Definition, FirstSeen: away, LastSeen: away, RetiredAt: &back,
	}

	if diff := cmp.Diff(wantSecond, getToolVersion(t, s, user, "linear", wantSecond.DefinitionHash)); diff != "" {
		t.Errorf("the replaced version (-want +got):\n%s", diff)
	}

	if got, err := s.GetTool(ctx, user, "linear", "x"); err != nil || !cmp.Equal(got.Definition, first.Definition) {
		t.Errorf("GetTool(x) = %s, %v; want the first definition back", got.Definition, err)
	}
}

// testApplySyncOfAContentOnlyChangeRetiresNoVersion: a sync can change a
// tool's content hash and not its definition. The content hash covers the
// embedded text, which the definition does not hold, so the first sync
// under a build that changed the embedded text finds every tool so. The
// sync reports it as a change, with the one hash as both the previous and
// the new definition and no field that differs, and it clears the
// embedding, as a change of content hash does; but it replaces no version.
// The definition's version stays the catalog's: retired_at NULL,
// first_seen kept, last_seen advanced, and a prune with a cutoff far in
// the future leaves it alone. A later sync that changes the definition
// retires it, as a replacement does, and the same prune then deletes it.
func testApplySyncOfAContentOnlyChangeRetiresNoVersion(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	const definition = `{"name":"x","description":"Same text.","inputSchema":{"type":"object"}}`
	before := entry(t, 1, store.ToolRead, definition)
	apply(t, s, user, "linear", before)
	seeded := upgrade(t, db, s, user, (&classifier{class: store.ToolRead}).classOf)
	embedText(t, s, user, before)

	// The definition as stored, under another content hash.
	at := time.UnixMilli(syncedAt)
	got := applyAt(t, s, user, "linear", at, entry(t, 2, store.ToolRead, definition))

	hash := store.DefinitionHash(before.Definition)
	want := store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
		Name: "x", Class: store.ToolRead, DefinitionHash: hash, PreviousClass: store.ToolRead, PreviousDefinitionHash: hash,
	}}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	hashedTools(t, s, user, "linear", map[string]string{"x": definition}, "after the change")
	checkEmbedding(t, s, user, "x", false)

	// The version is the catalog's still, seen again at the sync.
	current := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: hash,
		Class: store.ToolRead, Definition: before.Definition, FirstSeen: seeded, LastSeen: at,
	}

	if diff := cmp.Diff(current, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("the version after the change (-want +got):\n%s", diff)
	}

	// A prune with a cutoff far in the future finds nothing to delete.
	far := at.Add(10 * 365 * 24 * time.Hour)

	if n, err := s.PruneToolVersions(ctx, user, far); err != nil || n != 0 {
		t.Errorf("PruneToolVersions at %v deleted %d, %v; want 0, nil", far, n, err)
	}

	if diff := cmp.Diff(current, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("the version after the prune (-want +got):\n%s", diff)
	}

	// A later sync changes the definition: the version it replaces is
	// retired at that sync, and was last seen by the one before.
	next := entry(t, 3, store.ToolRead, `{"name":"x","description":"Other text.","inputSchema":{"type":"object"}}`)
	later := at.Add(time.Hour)
	got = applyAt(t, s, user, "linear", later, next)

	want = store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
		Name: "x", Class: store.ToolRead, DefinitionHash: store.DefinitionHash(next.Definition),
		PreviousClass: store.ToolRead, PreviousDefinitionHash: hash, Changed: []string{store.ChangeDescription},
	}}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff of the change of definition (-want +got):\n%s", diff)
	}

	replaced := current
	replaced.RetiredAt = &later

	if diff := cmp.Diff(replaced, getToolVersion(t, s, user, "linear", hash)); diff != "" {
		t.Errorf("the replaced version (-want +got):\n%s", diff)
	}

	made := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(next.Definition),
		Class: store.ToolRead, Definition: next.Definition, FirstSeen: later, LastSeen: later,
	}

	if diff := cmp.Diff(made, getToolVersion(t, s, user, "linear", made.DefinitionHash)); diff != "" {
		t.Errorf("the made version (-want +got):\n%s", diff)
	}

	// The same prune now deletes the replaced version, and only it: the
	// one above was spared by being current, not by a prune that spares
	// everything.
	if n, err := s.PruneToolVersions(ctx, user, far); err != nil || n != 1 {
		t.Errorf("PruneToolVersions at %v deleted %d, %v; want 1, nil", far, n, err)
	}

	if !versionMissing(t, s, user, "linear", hash) {
		t.Error("the replaced version survived the prune")
	}

	if diff := cmp.Diff(made, getToolVersion(t, s, user, "linear", made.DefinitionHash)); diff != "" {
		t.Errorf("the current version after the prune (-want +got):\n%s", diff)
	}
}

// testApplySyncOfAFailedListingReportsNothingAndTouchesNoVersion: a failed
// listing records its failure and nothing else. It reports no diff, leaves
// the catalog as the last success made it, and touches no version: the
// tools its outcome carries are ignored, none is made, and none retires.
func testApplySyncOfAFailedListingReportsNothingAndTouchesNoVersion(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	x := tool(t, "linear", "x", "X.", 1)
	apply(t, s, user, "linear", x)
	unlisted := tool(t, "linear", "x", "Another x.", 2)

	at := time.UnixMilli(syncedAt)
	got, err := s.ApplySync(ctx, user, store.SyncOutcome{
		Connector: "linear", At: at, Error: "connection refused",
		Tools:  []store.Tool{unlisted},
		Hidden: []store.HiddenTool{{Name: "y", Class: "read"}},
	})

	if err != nil {
		t.Fatalf("ApplySync of a failed listing: %v", err)
	}

	if !cmp.Equal(store.CatalogDiff{}, got) {
		t.Errorf("diff of a failed listing = %+v, want none", got)
	}

	hashedTools(t, s, user, "linear", map[string]string{"x": string(x.Definition)}, "after the failed listing")

	if rec, err := s.LastSync(ctx, user, "linear"); err != nil || !rec.At.Equal(at) || rec.Error != "connection refused" || rec.Hidden != nil {
		t.Errorf("LastSync = %+v, %v; want the failure at %v recorded, with no hidden tools of its own", rec, err, at)
	}

	// The version is as the successful sync left it, and the definition
	// the failed outcome carried has none.
	kept := time.UnixMilli(appliedAt)
	want := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(x.Definition),
		Class: store.ToolDestructive, Definition: x.Definition, FirstSeen: kept, LastSeen: kept,
	}

	if diff := cmp.Diff(want, getToolVersion(t, s, user, "linear", want.DefinitionHash)); diff != "" {
		t.Errorf("GetToolVersion after the failed listing (-want +got):\n%s", diff)
	}

	if !versionMissing(t, s, user, "linear", store.DefinitionHash(unlisted.Definition)) {
		t.Error("the failed listing made a version")
	}
}

// testApplySyncRollsBackWhenAVersionWriteFails: the catalog, the sync
// record, and the versions are one transaction. When a version write fails
// after the catalog was written, nothing is committed: the tools the sync
// added, changed, and removed are as they were, the record still names the
// last successful sync, and no version is made or retired.
//
// The smallest way to make a version write fail on both drivers is to take
// away a column only a write names: last_seen is in the version's insert
// and not in the read of the classes that comes before it, so the sync
// gets as far as the catalog and then fails on its first version.
func testApplySyncRollsBackWhenAVersionWriteFails(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	keep, edited, gone := tool(t, "linear", "keep", "Kept.", 1), tool(t, "linear", "edited", "Old text.", 2), tool(t, "linear", "gone", "Goes away.", 3)
	apply(t, s, user, "linear", keep, edited, gone)

	if _, err := db.SQL(t).ExecContext(ctx, `ALTER TABLE tool_versions RENAME COLUMN last_seen TO last_seen_before`); err != nil {
		t.Fatalf("rename last_seen: %v", err)
	}

	replacement, fresh := tool(t, "linear", "edited", "New text.", 9), tool(t, "linear", "fresh", "New here.", 4)
	at := time.UnixMilli(syncedAt)

	got, err := s.ApplySync(ctx, user, store.SyncOutcome{Connector: "linear", At: at, Tools: []store.Tool{keep, replacement, fresh}})

	if err == nil {
		t.Fatal("ApplySync with a failing version write: err = nil, want the failure")
	}

	if !cmp.Equal(store.CatalogDiff{}, got) {
		t.Errorf("diff with the failure = %+v, want none", got)
	}

	// The column back, so the reads below work.
	if _, err := db.SQL(t).ExecContext(ctx, `ALTER TABLE tool_versions RENAME COLUMN last_seen_before TO last_seen`); err != nil {
		t.Fatalf("rename last_seen back: %v", err)
	}

	hashedTools(t, s, user, "linear", map[string]string{
		"keep": string(keep.Definition), "edited": string(edited.Definition), "gone": string(gone.Definition),
	}, "after the failed sync")

	if _, err := s.GetTool(ctx, user, "linear", "fresh"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(fresh) after the failed sync: err = %v, want ErrNotFound", err)
	}

	if rec, err := s.LastSync(ctx, user, "linear"); err != nil || !rec.At.Equal(time.UnixMilli(appliedAt)) {
		t.Errorf("LastSync after the failed sync = %+v, %v; want the first sync's", rec, err)
	}

	// No version was made or retired: each tool's is still current, seen
	// last by the first sync.
	for _, tl := range []store.Tool{keep, edited, gone} {
		v := getToolVersion(t, s, user, "linear", store.DefinitionHash(tl.Definition))

		if v.RetiredAt != nil || !v.LastSeen.Equal(time.UnixMilli(appliedAt)) {
			t.Errorf("%s's version after the failed sync = retired %v, last seen %v; want never, %v", tl.Name, v.RetiredAt, v.LastSeen, time.UnixMilli(appliedAt))
		}
	}

	for _, tl := range []store.Tool{replacement, fresh} {
		if !versionMissing(t, s, user, "linear", store.DefinitionHash(tl.Definition)) {
			t.Errorf("the failed sync made a version for %s", tl.Name)
		}
	}
}

// testDeleteCatalogRetiresTheConnectorsVersions: removing a connector
// retires its versions instead of deleting them, each one still current at
// the removal, and leaves a version retired before as it was. Another
// connector's versions are untouched. The connector back under its old
// name finds its definitions current again: the sync that lists one clears
// its retirement, and its first_seen never moves.
func testDeleteCatalogRetiresTheConnectorsVersions(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	issue := tool(t, "linear", "create_issue", "Creates.", 1)
	pr := tool(t, "github", "create_pr", "Opens.", 2)
	apply(t, s, user, "linear", issue)
	apply(t, s, user, "github", pr)

	// linear's create_issue changed once, so it has a version retired
	// before the removal and the one that is current.
	changed := tool(t, "linear", "create_issue", "Creates an issue.", 9)
	replaced := time.UnixMilli(appliedAt + 60_000)
	applyAt(t, s, user, "linear", replaced, changed)

	removed := replaced.Add(time.Hour)

	if err := s.DeleteCatalog(ctx, user, "linear", removed); err != nil {
		t.Fatalf("DeleteCatalog: %v", err)
	}

	wantCurrent := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "create_issue", DefinitionHash: store.DefinitionHash(changed.Definition),
		Class: store.ToolDestructive, Definition: changed.Definition, FirstSeen: replaced, LastSeen: replaced, RetiredAt: &removed,
	}

	if diff := cmp.Diff(wantCurrent, getToolVersion(t, s, user, "linear", wantCurrent.DefinitionHash)); diff != "" {
		t.Errorf("the current version after the removal (-want +got):\n%s", diff)
	}

	wantReplaced := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "create_issue", DefinitionHash: store.DefinitionHash(issue.Definition),
		Class: store.ToolDestructive, Definition: issue.Definition, FirstSeen: time.UnixMilli(appliedAt), LastSeen: time.UnixMilli(appliedAt), RetiredAt: &replaced,
	}

	if diff := cmp.Diff(wantReplaced, getToolVersion(t, s, user, "linear", wantReplaced.DefinitionHash)); diff != "" {
		t.Errorf("the version retired before the removal (-want +got):\n%s", diff)
	}

	wantTheirs := store.ToolVersion{
		UserID: user, Connector: "github", Name: "create_pr", DefinitionHash: store.DefinitionHash(pr.Definition),
		Class: store.ToolDestructive, Definition: pr.Definition, FirstSeen: time.UnixMilli(appliedAt), LastSeen: time.UnixMilli(appliedAt),
	}

	if diff := cmp.Diff(wantTheirs, getToolVersion(t, s, user, "github", wantTheirs.DefinitionHash)); diff != "" {
		t.Errorf("the other connector's version after the removal (-want +got):\n%s", diff)
	}

	// The connector comes back under its old name and lists the definition
	// it had: an addition, and its version is current again.
	back := removed.Add(time.Hour)
	got := applyAt(t, s, user, "linear", back, changed)

	if diff := cmp.Diff([]string{"create_issue"}, changeNames(got.Added)); diff != "" {
		t.Errorf("Added when the connector returned (-want +got):\n%s", diff)
	}

	wantBack := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "create_issue", DefinitionHash: store.DefinitionHash(changed.Definition),
		Class: store.ToolDestructive, Definition: changed.Definition, FirstSeen: replaced, LastSeen: back,
	}

	if diff := cmp.Diff(wantBack, getToolVersion(t, s, user, "linear", wantBack.DefinitionHash)); diff != "" {
		t.Errorf("the version when the connector returned (-want +got):\n%s", diff)
	}
}

// testApplySyncLeavesThePreviousClassEmptyWhenNoVersionHoldsTheHash: a
// stored definition no version holds, one the history never kept, leaves
// the previous class of its change and of its removal empty. Both are
// still reported, by hash, and the hash is the stored bytes', which a row
// from before the column has nowhere else.
func testApplySyncLeavesThePreviousClassEmptyWhenNoVersionHoldsTheHash(t *testing.T, newDatabase NewDatabase) {
	db := newDatabase(t)
	s, user := newStoreOn(t, db)
	old, gone := tool(t, "linear", "x", "X.", 1), tool(t, "linear", "gone", "Goes.", 2)
	apply(t, s, user, "linear", old, gone)

	// The catalog of a daemon that never ran the backfill: entries with
	// no stored hash, and no versions.
	forgetHistory(t, db, user)

	next := tool(t, "linear", "x", "Another x.", 1)
	at := time.UnixMilli(syncedAt)
	got := applyAt(t, s, user, "linear", at, next)

	want := store.CatalogDiff{
		Connector: "linear",
		Changed: []store.ToolChange{{
			Name: "x", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash(next.Definition),
			PreviousDefinitionHash: store.DefinitionHash(old.Definition), Changed: []string{store.ChangeDescription},
		}},
		Removed: []store.ToolChange{{Name: "gone", PreviousDefinitionHash: store.DefinitionHash(gone.Definition)}},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	// The sync made the versions it lists; the one it had to retire never
	// existed, and nothing was made for it.
	made := store.ToolVersion{
		UserID: user, Connector: "linear", Name: "x", DefinitionHash: store.DefinitionHash(next.Definition),
		Class: store.ToolDestructive, Definition: next.Definition, FirstSeen: at, LastSeen: at,
	}

	if diff := cmp.Diff(made, getToolVersion(t, s, user, "linear", made.DefinitionHash)); diff != "" {
		t.Errorf("the made version (-want +got):\n%s", diff)
	}

	if !versionMissing(t, s, user, "linear", store.DefinitionHash(old.Definition)) {
		t.Error("the sync made the version it was to retire")
	}

	hashedTools(t, s, user, "linear", map[string]string{"x": string(next.Definition)}, "after the sync")
}

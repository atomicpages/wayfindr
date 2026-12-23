package daemon_test

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/daemon"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/drivers"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
)

// The event log as the daemon wires it (ADR 0027): startup seeds the
// definition history before the first sync; each sync's committed diff
// becomes one tool event per entry, and a failed sync none; the writer
// prunes the events and the retired tool versions at start, hourly, and
// under a reloaded retention, and with events.retention "0s" records and
// prunes nothing. The writer's own queue, drops, and flush are the
// internal tests (events_internal_test.go): the daemon's seams give no
// way to hold the writer, since the store is opened inside the daemon.

// events reads GET /admin/events through the daemon's admin API.
func (r running) events(t *testing.T) admin.Events {
	t.Helper()
	res, err := admin.NewClient("http://"+r.addr, "", r.client).Events(t.Context(), admin.EventsQuery{Limit: admin.MaxCallsLimit})

	if err != nil {
		t.Fatalf("admin events: %v", err)
	}

	return res
}

// waitEvents polls /admin/events until it lists n events, and returns
// them.
func (r running) waitEvents(t *testing.T, n int) admin.Events {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for {
		got := r.events(t)

		if len(got.Events) == n {
			return got
		}

		if time.Now().After(deadline) {
			t.Fatalf("the event log never listed exactly %d events; last: %+v", n, got)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// waitEventRetention waits until GET /admin/events reports want: the mark
// that a reload to that events.retention has begun to apply, since Reload
// sets it beside the running config, before anything else it changes.
func (r running) waitEventRetention(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for got := r.events(t).Retention; got != want; {
		if time.Now().After(deadline) {
			t.Fatalf("the event log's retention never became %s", want)
		}

		time.Sleep(10 * time.Millisecond)

		got = r.events(t).Retention
	}
}

// eventLines summarizes a listing, in its order: each event's subject
// and kind.
func eventLines(events []admin.Event) []string {
	lines := make([]string, 0, len(events))

	for _, e := range events {
		lines = append(lines, e.Subject+":"+string(e.Kind))
	}

	return lines
}

// withoutIDs is how two listings are compared: the ids are the store's
// and the instants the clock's.
var withoutIDs = cmpopts.IgnoreFields(admin.Event{}, "ID", "At")

// bySubjectAndKind returns the events sorted by subject, then kind, since
// the store lists a burst recorded in one instant in an order of its own.
func bySubjectAndKind(events []admin.Event) []admin.Event {
	sorted := slices.Clone(events)
	slices.SortFunc(sorted, func(a, b admin.Event) int {
		if a.Subject != b.Subject {
			return strings.Compare(a.Subject, b.Subject)
		}

		return strings.Compare(string(a.Kind), string(b.Kind))
	})

	return sorted
}

// tool is an upstream tool with one string property, as the fakes serve
// them; nil annotations leave it destructive, and readOnly makes it read
// (GLOSSARY: Tool class).
func tool(name, description string, annotations *mcp.ToolAnnotations) *mcp.Tool {
	return &mcp.Tool{
		Name:        name,
		Description: description,
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
		Annotations: annotations,
	}
}

// readOnly is the annotations of a read-only tool.
func readOnly() *mcp.ToolAnnotations { return &mcp.ToolAnnotations{ReadOnlyHint: true} }

// hashOf is the definition hash the daemon stores for tl (GLOSSARY:
// Definition hash): the SHA-256 of the JSON the SDK gives for the tool,
// which is what a version is keyed by.
func hashOf(t *testing.T, tl *mcp.Tool) []byte {
	t.Helper()
	def, err := json.Marshal(tl)

	if err != nil {
		t.Fatalf("marshal tool %s: %v", tl.Name, err)
	}

	return store.DefinitionHash(def)
}

func hexOf(b []byte) string { return hex.EncodeToString(b) }

// upstreams is a proxy in front of several stateless Streamable fakes
// (2026-07-28): it forwards to the one serve names, so a connector's
// tools change between two syncs while its url stays the same, and no
// session has to survive the change.
type upstreams struct {
	*httptest.Server
	serving atomic.Int64
}

func newUpstreams(t *testing.T, toolSets ...[]*mcp.Tool) *upstreams {
	t.Helper()
	var proxies []*httputil.ReverseProxy

	for _, tools := range toolSets {
		up := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools(tools...))
		proxies = append(proxies, reverseProxy(t, up.URL))
	}

	u := &upstreams{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxies[u.serving.Load()].ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		u.CloseClientConnections()
		u.Close()
	})

	return u
}

// serve makes the proxy forward to the i-th fake from now on.
func (u *upstreams) serve(i int) { u.serving.Store(int64(i)) }

// pollOnce moves the fake clock over the connector's n-th poll and waits
// until the poll after it is armed, so the sync the poll made is over
// and has reached the event log. With refresh_interval 1h and a jitter
// draw of 0, polls fall 54 minutes apart.
func pollOnce(t *testing.T, clock *fakeClock, n int) {
	t.Helper()
	at := epoch.Add(time.Duration(n) * 54 * time.Minute)
	clock.waitArmed(t, at)
	clock.advance(54 * time.Minute)
	clock.waitArmed(t, at.Add(54*time.Minute))
}

// polledConfig is a config with one Streamable connector, files, at url,
// polled every hour, and [events] as given (nil for the table's absence).
func polledConfig(listen, url string, events map[string]any) map[string]any {
	cfg := map[string]any{
		"server":     map[string]any{"listen": listen},
		"index":      map[string]any{"refresh_interval": "1h"},
		"connectors": map[string]any{"files": map[string]any{"url": url}},
	}

	if events != nil {
		cfg["events"] = events
	}

	return cfg
}

// TestEventsANewConnectorWritesOneToolAddedPerTool: a connector new to
// the daemon has every tool of its first sync added, so the event log
// holds one tool_added per tool, with the tool's definition hash and its
// class, and nothing else. GET /admin/events reports the 90-day default.
func TestEventsANewConnectorWritesOneToolAddedPerTool(t *testing.T) {
	echo := tool("echo", "Echo the arguments back.", nil)
	peek := tool("peek", "Reads a file.", readOnly())
	h := newHost(t)
	up := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools(echo, peek))
	r := serve(t, h, h.options(t), map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{"files": map[string]any{"url": up.URL}},
	})
	r.waitStatus(t, "files synced", synced("files"))

	got := r.waitEvents(t, 2)

	if got.Retention != "2160h0m0s" {
		t.Errorf("retention = %q, want the 90-day default", got.Retention)
	}

	want := []admin.Event{
		{Kind: "tool_added", Connector: "files", Subject: "echo", DefinitionHash: hexOf(hashOf(t, echo)), Detail: json.RawMessage(`{"class":"destructive"}`)},
		{Kind: "tool_added", Connector: "files", Subject: "peek", DefinitionHash: hexOf(hashOf(t, peek)), Detail: json.RawMessage(`{"class":"read"}`)},
	}

	if diff := cmp.Diff(want, bySubjectAndKind(got.Events), withoutIDs); diff != "" {
		t.Errorf("the event log after a new connector's first sync (-want +got):\n%s", diff)
	}

	for _, e := range got.Events {
		if e.ID == "" || e.At.IsZero() || e.At.After(time.Now()) {
			t.Errorf("event %+v has no id or no instant of its own", e)
		}
	}
}

// TestEventsAChangedToolAndARemovedToolAreOneEventEach: the upstream
// changes between two syncs while the daemon runs. A tool whose
// description changed is one tool_changed with both definition hashes,
// both classes, and changed naming the description alone; one whose class
// changed too names the annotations as well; and a tool the list no
// longer has is one tool_removed with the hash and the class it had. The
// poll makes the second sync.
func TestEventsAChangedToolAndARemovedToolAreOneEventEach(t *testing.T) {
	echo, peek, gone := tool("echo", "Echo the arguments back.", nil), tool("peek", "Reads a file.", nil), tool("gone", "Deletes a file.", readOnly())
	echoNow := tool("echo", "Echo the arguments back, or an error.", nil)
	peekNow := tool("peek", "Reads a whole file.", readOnly())
	clock := newFakeClock()
	h := newHost(t)
	up := newUpstreams(t, []*mcp.Tool{echo, gone, peek}, []*mcp.Tool{echoNow, peekNow})
	r := serve(t, h, pollOptions(t, h, clock), polledConfig(freeAddr(t), up.URL, nil))
	r.waitStatus(t, "files synced", synced("files"))
	r.waitEvents(t, 3)

	up.serve(1)
	pollOnce(t, clock, 1)

	got := r.waitEvents(t, 6)
	want := []admin.Event{
		{Kind: "tool_added", Connector: "files", Subject: "echo", DefinitionHash: hexOf(hashOf(t, echo)), Detail: json.RawMessage(`{"class":"destructive"}`)},
		{
			Kind: "tool_changed", Connector: "files", Subject: "echo",
			DefinitionHash: hexOf(hashOf(t, echoNow)), PreviousDefinitionHash: hexOf(hashOf(t, echo)),
			Detail: json.RawMessage(`{"class":"destructive","previous_class":"destructive","changed":["description"]}`),
		},
		{Kind: "tool_added", Connector: "files", Subject: "gone", DefinitionHash: hexOf(hashOf(t, gone)), Detail: json.RawMessage(`{"class":"read"}`)},
		{Kind: "tool_removed", Connector: "files", Subject: "gone", DefinitionHash: hexOf(hashOf(t, gone)), Detail: json.RawMessage(`{"class":"read"}`)},
		{Kind: "tool_added", Connector: "files", Subject: "peek", DefinitionHash: hexOf(hashOf(t, peek)), Detail: json.RawMessage(`{"class":"destructive"}`)},
		{
			Kind: "tool_changed", Connector: "files", Subject: "peek",
			DefinitionHash: hexOf(hashOf(t, peekNow)), PreviousDefinitionHash: hexOf(hashOf(t, peek)),
			Detail: json.RawMessage(`{"class":"read","previous_class":"destructive","changed":["description","annotations"]}`),
		},
	}

	if diff := cmp.Diff(want, bySubjectAndKind(got.Events), withoutIDs); diff != "" {
		t.Errorf("the event log after the upstream changed (-want +got):\n%s", diff)
	}
}

// TestEventsAFailedSyncWritesNone: a sync whose tools/list the upstream
// refuses commits nothing, so it writes no event. The sync after it, the
// upstream back with one more tool, writes that tool's addition alone,
// which is what shows the failed one wrote nothing: anything it wrote
// would be listed beside it.
func TestEventsAFailedSyncWritesNone(t *testing.T) {
	echo, gone, extra := tool("echo", "Echo the arguments back.", nil), tool("gone", "Deletes a file.", readOnly()), tool("extra", "Does nothing.", nil)
	clock := newFakeClock()
	h := newHost(t)
	up := newUpstreams(t, []*mcp.Tool{echo, gone}, []*mcp.Tool{echo, extra, gone})
	issues := listFailer(t, up.URL)
	r := serve(t, h, pollOptions(t, h, clock), polledConfig(freeAddr(t), issues.URL, nil))
	r.waitStatus(t, "files synced", synced("files"))
	r.waitEvents(t, 2)

	// The upstream refuses tools/list: the poll's sync fails.
	issues.failing.Store(true)
	pollOnce(t, clock, 1)
	r.waitStatus(t, "files sync failed", func(s admin.Status) bool {
		c, _ := connector(s, "files")

		return c.LastSync != nil && c.LastSync.Error != ""
	})

	// The upstream answers again, with one more tool.
	issues.failing.Store(false)
	up.serve(1)
	pollOnce(t, clock, 2)

	if diff := cmp.Diff([]string{"extra:tool_added", "gone:tool_added", "echo:tool_added"}, eventLines(r.waitEvents(t, 3).Events)); diff != "" {
		t.Errorf("the event log after a failed sync and a good one (-want +got):\n%s", diff)
	}
}

// preUpgrade leaves h's store as a daemon from before the definition
// history wrote it (ADR 0027): every catalog row without its definition
// hash, no version, and no event. tools are the connector's tools, each
// checked to read as such a row now.
func preUpgrade(t *testing.T, h host, tools ...*mcp.Tool) {
	t.Helper()
	execSQL(t, h, "UPDATE tools SET definition_hash = NULL")
	execSQL(t, h, "DELETE FROM tool_versions")
	execSQL(t, h, "DELETE FROM events")

	st, user := openStored(t, h)

	for _, tl := range tools {
		got, err := st.GetTool(t.Context(), user, "files", tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s) after the strip: %v", tl.Name, err)
		}

		if got.DefinitionHash != nil {
			t.Errorf("%s still has a definition hash, %x, after the strip", tl.Name, got.DefinitionHash)
		}

		if _, err := st.GetToolVersion(t.Context(), user, "files", hashOf(t, tl)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("GetToolVersion(%s) after the strip = %v, want ErrNotFound", tl.Name, err)
		}
	}
}

// TestUpgradeSeedsTheCatalogBeforeTheFirstSync (ADR 0027, Upgrade): a
// daemon started on a store whose catalog a daemon from before the
// definition history wrote gives every stored tool its hash and a current
// version, before its first sync. That sync then reports only real
// differences from the seeded catalog: a tool removed while the daemon
// was down is one tool_removed, with the hash and the class it had, and
// the tools still listed make none. The removed tool's version is
// retired, not lost, since it was seeded before the sync removed it.
func TestUpgradeSeedsTheCatalogBeforeTheFirstSync(t *testing.T) {
	echo, peek, gone := tool("echo", "Echo the arguments back.", nil), tool("peek", "Reads a file.", readOnly()), tool("gone", "Deletes a file.", readOnly())
	extra := tool("extra", "Does nothing.", nil)
	h := newHost(t)
	up := newUpstreams(t, []*mcp.Tool{echo, gone, peek}, []*mcp.Tool{echo, peek}, []*mcp.Tool{echo, extra, peek})

	// The daemon from before: its sync writes the catalog as it was.
	before := serve(t, h, h.options(t), polledConfig(freeAddr(t), up.URL, nil))
	before.waitStatus(t, "files synced", synced("files"))
	before.stop()

	preUpgrade(t, h, echo, peek, gone)

	// gone was removed while the daemon was down. The upgraded daemon
	// starts on the store: the seeding runs before the first sync.
	up.serve(1)
	clock := newFakeClock()
	r := start(t, h, pollOptions(t, h, clock))
	r.waitStatus(t, "files synced", synced("files"))

	want := []admin.Event{
		{Kind: "tool_removed", Connector: "files", Subject: "gone", DefinitionHash: hexOf(hashOf(t, gone)), Detail: json.RawMessage(`{"class":"read"}`)},
	}

	if diff := cmp.Diff(want, r.waitEvents(t, 1).Events, withoutIDs); diff != "" {
		t.Fatalf("the event log after the first sync of the upgraded daemon (-want +got):\n%s", diff)
	}

	// A later sync that adds a tool is listed beside it: so the first
	// sync's one event is the one above, and echo and peek, still listed,
	// made none.
	up.serve(2)
	pollOnce(t, clock, 1)

	if diff := cmp.Diff([]string{"extra:tool_added", "gone:tool_removed"}, eventLines(r.waitEvents(t, 2).Events)); diff != "" {
		t.Errorf("the event log once a later sync added a tool (-want +got):\n%s", diff)
	}

	// What the store holds once the daemon has stopped: every tool the
	// catalog still has is hashed, with a current version the seeding
	// made on the daemon's clock, classed by its definition; and the
	// removed tool's version, seeded before the sync, is retired.
	r.stop()
	st, user := openStored(t, h)

	for _, tl := range []*mcp.Tool{echo, peek} {
		row, err := st.GetTool(t.Context(), user, "files", tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s): %v", tl.Name, err)
		}

		if !slices.Equal(row.DefinitionHash, hashOf(t, tl)) {
			t.Errorf("%s's definition hash = %x, want %x", tl.Name, row.DefinitionHash, hashOf(t, tl))

			continue
		}

		v, err := st.GetToolVersion(t.Context(), user, "files", row.DefinitionHash)

		if err != nil {
			t.Errorf("GetToolVersion(%s): %v", tl.Name, err)

			continue
		}

		if v.RetiredAt != nil || !v.FirstSeen.Equal(epoch) {
			t.Errorf("the version of %s: retired %v, first seen %v; want current, first seen at the seeding (%v)", tl.Name, v.RetiredAt, v.FirstSeen, epoch)
		}

		if want := map[string]store.ToolClass{"echo": store.ToolDestructive, "peek": store.ToolRead}[tl.Name]; v.Class != want {
			t.Errorf("the version of %s is class %q, want %q", tl.Name, v.Class, want)
		}
	}

	if _, err := st.GetTool(t.Context(), user, "files", "gone"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(gone) = %v, want ErrNotFound: the first sync removed it", err)
	}

	goneVersion, err := st.GetToolVersion(t.Context(), user, "files", hashOf(t, gone))

	if err != nil {
		t.Fatalf("GetToolVersion(gone): %v, want the version seeded before the sync removed the tool", err)
	}

	if goneVersion.RetiredAt == nil || goneVersion.Class != store.ToolRead {
		t.Errorf("the version of gone: retired %v, class %q; want retired, read", goneVersion.RetiredAt, goneVersion.Class)
	}
}

// TestAFailedSeedingFailsStartupWithNothingHalfSeeded (ADR 0027, Upgrade):
// a store that refuses to seed a version fails daemon.New, as a store
// error at startup does, and the one transaction leaves nothing behind:
// no hash and no version. The same store starts once it answers.
func TestAFailedSeedingFailsStartupWithNothingHalfSeeded(t *testing.T) {
	echo, peek, gone := tool("echo", "Echo the arguments back.", nil), tool("peek", "Reads a file.", readOnly()), tool("gone", "Deletes a file.", readOnly())
	h := newHost(t)
	up := newUpstreams(t, []*mcp.Tool{echo, gone, peek})
	before := serve(t, h, h.options(t), polledConfig(freeAddr(t), up.URL, nil))
	before.waitStatus(t, "files synced", synced("files"))
	before.stop()

	preUpgrade(t, h, echo, peek, gone)

	// The store refuses every new version, as one whose history cannot
	// be written does.
	execSQL(t, h, `CREATE TRIGGER refuse_versions BEFORE INSERT ON tool_versions
		BEGIN SELECT RAISE(ABORT, 'versions refused'); END`)

	_, err := daemon.New(t.Context(), h.options(t))

	if err == nil || !strings.Contains(err.Error(), "seed tool versions") || !strings.Contains(err.Error(), "versions refused") {
		t.Fatalf("daemon.New on a store that refuses the seeding = %v, want an error wrapping the store's", err)
	}

	// Nothing half-seeded: the hashes the transaction wrote rolled back
	// with its versions.
	st, user := openStored(t, h)

	for _, tl := range []*mcp.Tool{echo, peek, gone} {
		row, err := st.GetTool(t.Context(), user, "files", tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s): %v", tl.Name, err)
		}

		if row.DefinitionHash != nil {
			t.Errorf("%s was left with a definition hash, %x, by the failed seeding", tl.Name, row.DefinitionHash)
		}

		if _, err := st.GetToolVersion(t.Context(), user, "files", hashOf(t, tl)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("GetToolVersion(%s) after the failed seeding = %v, want ErrNotFound", tl.Name, err)
		}
	}

	// The daemon that refused holds nothing: the same data directory
	// starts a daemon once the store answers, which seeds the history.
	execSQL(t, h, "DROP TRIGGER refuse_versions")
	r := start(t, h, h.options(t))
	r.waitStatus(t, "files synced", synced("files"))
	r.stop()

	st, user = openStored(t, h)

	for _, tl := range []*mcp.Tool{echo, peek, gone} {
		row, err := st.GetTool(t.Context(), user, "files", tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s): %v", tl.Name, err)
		}

		if !slices.Equal(row.DefinitionHash, hashOf(t, tl)) {
			t.Errorf("%s's definition hash = %x, want %x", tl.Name, row.DefinitionHash, hashOf(t, tl))

			continue
		}

		if _, err := st.GetToolVersion(t.Context(), user, "files", row.DefinitionHash); err != nil {
			t.Errorf("GetToolVersion(%s): %v", tl.Name, err)
		}
	}
}

// trail is what seedTrail leaves in a store before a daemon starts on
// it, for the prunes: the definition hashes of three retired versions of
// files' tools.
type trail struct {
	// gone is echo's first definition, retired 5h before the clock's
	// epoch when a sync replaced it; cited is echo's second and straddling
	// is look's only one, both retired 2h30m before it when a sync removed
	// them. A retained call names cited, so it is referenced, and nothing
	// names the other two.
	gone, cited, straddling []byte
}

// seedTrail stores, for h's user, three events 5h, 3h30m, and 30m before
// the fake clock's epoch (the secrets stale, aging, and fresh set), and
// the retired versions of trail, each left by a sync that replaced or
// removed it. A call from 2h before the epoch ran under echo's second
// definition, so that one is cited.
func seedTrail(t *testing.T, h host) trail {
	t.Helper()
	st, err := drivers.Open(t.Context(), "sqlite", h.paths.DBFile())

	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	user, err := st.EnsureUser(t.Context())

	if err != nil {
		t.Fatal(err)
	}

	definition := func(name, text string) store.Tool {
		t.Helper()
		// The content hash is any bytes: it decides re-embedding, which
		// no prune here is about.
		tl, err := store.NewTool("files", json.RawMessage(`{"name":"`+name+`","description":"`+text+`","inputSchema":{"type":"object"}}`), []byte(text))

		if err != nil {
			t.Fatal(err)
		}

		tl.Class = store.ToolRead

		return tl
	}

	gone, cited, straddling := definition("echo", "first"), definition("echo", "second"), definition("look", "only")

	sync := func(at time.Time, tools ...store.Tool) {
		t.Helper()

		if _, err := st.ApplySync(t.Context(), user, store.SyncOutcome{Connector: "files", At: at, Tools: tools}); err != nil {
			t.Fatalf("apply the sync at %v: %v", at, err)
		}
	}

	sync(epoch.Add(-6*time.Hour), gone)
	sync(epoch.Add(-5*time.Hour), cited, straddling)
	sync(epoch.Add(-150 * time.Minute))

	err = st.RecordCall(t.Context(), store.Call{
		UserID: user, Connector: "files", Tool: "echo", StartedAt: epoch.Add(-2 * time.Hour), Result: store.CallOK,
		Class: "read", DefinitionHash: store.DefinitionHash(cited.Definition),
	})

	if err != nil {
		t.Fatalf("record the citing call: %v", err)
	}

	events := []store.Event{
		{Kind: store.EventSecretSet, Subject: "stale", At: epoch.Add(-5 * time.Hour)},
		{Kind: store.EventSecretSet, Subject: "aging", At: epoch.Add(-210 * time.Minute)},
		{Kind: store.EventSecretSet, Subject: "fresh", At: epoch.Add(-30 * time.Minute)},
	}

	for i := range events {
		events[i].UserID = user
	}

	if err := st.RecordEvents(t.Context(), events); err != nil {
		t.Fatalf("record the events: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	return trail{
		gone:       store.DefinitionHash(gone.Definition),
		cited:      store.DefinitionHash(cited.Definition),
		straddling: store.DefinitionHash(straddling.Definition),
	}
}

// readVersion opens h's store beside the running daemon and returns the
// user's version of files with the definition hash: what the prunes have
// left, read between two of them. False once no version has it.
func readVersion(t *testing.T, h host, hash []byte) (store.ToolVersion, bool) {
	t.Helper()
	st, err := drivers.Open(t.Context(), "sqlite", h.paths.DBFile())

	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	defer func() { _ = st.Close() }()

	user, err := st.EnsureUser(t.Context())

	if err != nil {
		t.Fatal(err)
	}

	v, err := st.GetToolVersion(t.Context(), user, "files", hash)

	if errors.Is(err, store.ErrNotFound) {
		return store.ToolVersion{}, false
	}

	if err != nil {
		t.Fatalf("GetToolVersion: %v", err)
	}

	return v, true
}

// wantVersion fails the test, naming which, unless the version with the
// hash is in the store exactly when want says so.
func wantVersion(t *testing.T, h host, name string, hash []byte, want bool) {
	t.Helper()

	if _, ok := readVersion(t, h, hash); ok != want {
		t.Errorf("the version %s is in the store: %v, want %v", name, ok, want)
	}
}

// pruned is a daemon started on a seeded store for a prune test: it runs
// on the fake clock, with its log kept at debug so that a prune that
// changed something is counted, and both hourly writers have run their
// startup prune.
type pruned struct {
	running
	// host, listen, and url are the config's, so a reload rewrites the
	// same daemon's with another [events].
	host        host
	listen, url string
	trail       trail
	clock       *fakeClock
	logs        *syncBuffer
	// hours is how many hourly prunes the clock has moved over.
	hours int
}

// startPruned initializes h with [events] events, seeds its store, and
// starts the daemon on the fake clock.
func startPruned(t *testing.T, h host, events map[string]any) *pruned {
	t.Helper()
	up := fakeupstream.StartStreamable(t, fakeupstream.V20260728)
	listen := freeAddr(t)
	initHost(t, h, polledConfig(listen, up.URL, events))
	tr := seedTrail(t, h)

	clock := newFakeClock()
	logs := &syncBuffer{}
	opts := pollOptions(t, h, clock)

	// Debug, so a prune that changed something is in the log to be
	// counted, and one that changed nothing is seen not to be.
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
	r := start(t, h, opts)
	r.waitStatus(t, "files synced", synced("files"))

	// Both hourly writers arm their timers once their startup prunes are
	// done.
	clock.waitPruned(t, epoch.Add(time.Hour))

	return &pruned{running: r, host: h, listen: listen, url: up.URL, trail: tr, clock: clock, logs: logs}
}

// anHour moves the clock over the next hourly prune and waits until both
// hourly writers have run it and armed the one after.
func (p *pruned) anHour(t *testing.T) {
	t.Helper()
	p.hours++
	p.clock.advance(time.Hour)
	p.clock.waitPruned(t, epoch.Add(time.Duration(p.hours+1)*time.Hour))
}

// reloadEvents rewrites the config with events.retention as given, the
// daemon's connectors as they were, and waits until the event log reports
// it: the reload has begun to apply, and set the retention, before
// anything else it changes.
func (p *pruned) reloadEvents(t *testing.T, retention, reported string) {
	t.Helper()
	p.host.writeConfig(t, polledConfig(p.listen, p.url, map[string]any{"retention": retention}))
	p.waitEventRetention(t, reported)
}

// wantNoFailedPrune fails if a prune was logged as failed, or if the
// prunes that changed the event log or the versions are not as many as
// the ones that did.
func (p *pruned) wantNoFailedPrune(t *testing.T, eventPrunes, versionPrunes int) {
	t.Helper()
	logged := p.logs.String()

	if strings.Contains(logged, `"message":"prune event log"`) || strings.Contains(logged, `"message":"prune tool versions"`) {
		t.Errorf("a prune was logged as failed:\n%s", logged)
	}

	for message, want := range map[string]int{"pruned event log": eventPrunes, "pruned tool versions": versionPrunes} {
		if got := strings.Count(logged, `"message":"`+message+`"`); got != want {
			t.Errorf("the log has %d lines for %q, want %d:\n%s", got, message, want, logged)
		}
	}
}

// TestEventsAndRetiredVersionsArePrunedAtStartupAndEveryHour (ADR 0027,
// The writer, Retention): the writer prunes at start and then hourly,
// deleting the events older than events.retention and the versions
// retired longer than it that nothing retained names. A current version
// is never deleted, nor one a retained call names. A reload's shorter
// retention applies at the next prune, and not before.
func TestEventsAndRetiredVersionsArePrunedAtStartupAndEveryHour(t *testing.T) {
	h := newHost(t)
	p := startPruned(t, h, map[string]any{"retention": "4h"})
	tr := p.trail

	if got := p.events(t).Retention; got != "4h0m0s" {
		t.Fatalf("retention = %s, want 4h0m0s", got)
	}

	// The startup prune takes the event and the version 5h old, and
	// leaves the rest; the first sync's addition is one event more.
	if diff := cmp.Diff([]string{"echo:tool_added", "fresh:secret_set", "aging:secret_set"}, eventLines(p.waitEvents(t, 3).Events)); diff != "" {
		t.Fatalf("the event log after the startup prune (-want +got):\n%s", diff)
	}

	wantVersion(t, h, "gone", tr.gone, false)
	wantVersion(t, h, "straddling", tr.straddling, true)
	wantVersion(t, h, "cited", tr.cited, true)

	// A shorter retention applies at the next prune, and not before it:
	// the reload leaves the event 3h30m old and the version 2h30m retired
	// as they are.
	p.reloadEvents(t, "2h", "2h0m0s")

	if got := eventLines(p.events(t).Events); !slices.Contains(got, "aging:secret_set") {
		t.Errorf("the reload pruned the event aging before a prune ran: %v", got)
	}

	wantVersion(t, h, "straddling", tr.straddling, true)

	// An hour on, the event is 4h30m old and the version 3h30m retired:
	// past the 2h just reloaded, and under the 4h so far, so a reload
	// that left the retention alone would have kept both.
	p.anHour(t)

	if diff := cmp.Diff([]string{"echo:tool_added", "fresh:secret_set"}, eventLines(p.waitEvents(t, 2).Events)); diff != "" {
		t.Errorf("the event log at the first prune after the reload (-want +got):\n%s", diff)
	}

	wantVersion(t, h, "straddling", tr.straddling, false)
	wantVersion(t, h, "cited", tr.cited, true)

	// An hour later the event 2h30m old goes; the addition, exactly 2h
	// old, stays, as does the version the call names.
	p.anHour(t)

	if diff := cmp.Diff([]string{"echo:tool_added"}, eventLines(p.waitEvents(t, 1).Events)); diff != "" {
		t.Errorf("the event log at the second prune after the reload (-want +got):\n%s", diff)
	}

	wantVersion(t, h, "cited", tr.cited, true)

	// No prune failed. Each that changed something said so once: the
	// startup prune and the first one after the reload changed the
	// versions, and those two and the next changed the events.
	p.wantNoFailedPrune(t, 3, 2)
}

// TestEventsOffRecordsAndPrunesNothingUntilAReloadTurnsItOn (ADR 0027,
// Retention): with events.retention "0s" the event log is off. GET
// /admin/events reports "0s", the first sync's event is recorded
// nowhere, and neither the startup prune nor an hourly one deletes a
// seeded event or version. A reload turns the log on, and its retention
// first applies at the next prune.
func TestEventsOffRecordsAndPrunesNothingUntilAReloadTurnsItOn(t *testing.T) {
	h := newHost(t)
	p := startPruned(t, h, map[string]any{"retention": "0s"})
	tr := p.trail

	if got := p.events(t).Retention; got != "0s" {
		t.Fatalf("retention = %s with the log off, want 0s", got)
	}

	// The three seeded events and nothing of the first sync's; every
	// seeded version.
	seeded := []string{"fresh:secret_set", "aging:secret_set", "stale:secret_set"}

	if diff := cmp.Diff(seeded, eventLines(p.waitEvents(t, 3).Events)); diff != "" {
		t.Fatalf("the event log after the startup prune with the log off (-want +got):\n%s", diff)
	}

	// An hour on, the log still off: nothing pruned, nothing recorded.
	p.anHour(t)

	if diff := cmp.Diff(seeded, eventLines(p.waitEvents(t, 3).Events)); diff != "" {
		t.Errorf("the event log an hour on with the log off (-want +got):\n%s", diff)
	}

	wantVersion(t, h, "gone", tr.gone, true)
	wantVersion(t, h, "straddling", tr.straddling, true)
	wantVersion(t, h, "cited", tr.cited, true)

	// The reload turns the log on; nothing is pruned before the next
	// prune.
	p.reloadEvents(t, "2h", "2h0m0s")

	if diff := cmp.Diff(seeded, eventLines(p.waitEvents(t, 3).Events)); diff != "" {
		t.Errorf("the event log after the reload turned it on, before a prune (-want +got):\n%s", diff)
	}

	// The next prune takes every seeded event, each past the 2h, and the
	// two versions nothing names. The cited version stays. Nothing else
	// was ever recorded, so the log is empty.
	p.anHour(t)

	if got := eventLines(p.waitEvents(t, 0).Events); len(got) != 0 {
		t.Errorf("the event log at the first prune after the log was turned on = %v, want empty", got)
	}

	wantVersion(t, h, "gone", tr.gone, false)
	wantVersion(t, h, "straddling", tr.straddling, false)
	wantVersion(t, h, "cited", tr.cited, true)

	p.wantNoFailedPrune(t, 1, 1)
}

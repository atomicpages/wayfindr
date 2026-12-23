package daemon_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The connector events (ADR 0027, Connectors): a reload of a running
// config records one event per connector the config gained or lost and
// one per configured connector whose settings changed, the startup apply,
// a reload from no config, records none, and the startup drop of a
// connector removed while the daemon was stopped is one connector_removed
// whose tools make no tool_removed. What the pure table of these events
// holds, a rename included, is the internal test
// TestConnectorEventsIsOneEventPerChange. The fakes below serve no tools
// unless one is named (WithTools() with none replaces their default tool
// set), so a sync writes no tool event and the connector events can be
// asserted on the whole listing.

// ready is synced without the tool count: a connector serving no tools is
// ready and synced with zero of them, which synced refuses.
func ready(names ...string) func(admin.Status) bool {
	return func(s admin.Status) bool {
		if len(s.Connectors) != len(names) {
			return false
		}

		for _, name := range names {
			c, ok := connector(s, name)

			if !ok || c.State != upstream.StateReady || c.LastSync == nil {
				return false
			}
		}

		return true
	}
}

// reloadNow has the daemon apply the config file as a reload (design
// §7.8 step 2): it loads the file the way the watcher does and calls
// Reload, which returns once its changes are made, so the test reads the
// event log after a reload rather than racing the watcher to one. The
// watcher's own reload of the same file, whenever it lands, diffs to
// nothing and records nothing.
func reloadNow(t *testing.T, r running, h host) {
	t.Helper()
	cfg, err := config.Load(t.Context(), h.paths.ConfigFile, r.d.LoadOptions())

	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	r.d.Reload(t.Context(), cfg)
}

// waitConnectorEvents polls GET /admin/events for the connector kinds
// alone until it lists exactly n of them, and returns them.
func waitConnectorEvents(t *testing.T, r running, n int) []admin.Event {
	t.Helper()
	client := admin.NewClient("http://"+r.addr, "", r.client)
	kinds := []string{
		string(store.EventConnectorAdded),
		string(store.EventConnectorChanged),
		string(store.EventConnectorRemoved),
	}
	deadline := time.Now().Add(15 * time.Second)

	for {
		res, err := client.Events(t.Context(), admin.EventsQuery{Kinds: kinds, Limit: admin.MaxCallsLimit})

		if err != nil {
			t.Fatalf("admin connector events: %v", err)
		}

		if len(res.Events) == n {
			return res.Events
		}

		if time.Now().After(deadline) {
			t.Fatalf("the event log never listed exactly %d connector events; last: %+v", n, res.Events)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// TestConnectorEventsAReloadThatAddsOneAndRemovesAnother: a reload acts
// on one config.Changes, and its events come from that one Changes: the
// added connector one connector_added, the removed one one
// connector_removed, each its name for connector and subject and no
// detail, and no tool events, since a removal reports through no sync and
// the added connector serves no tools.
func TestConnectorEventsAReloadThatAddsOneAndRemovesAnother(t *testing.T) {
	files := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	up := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	// The running config changes before the first request to notes.
	clock := newFakeClock()
	notes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		clock.advance(time.Second)
		up.Config.Handler.ServeHTTP(w, req)
	}))
	t.Cleanup(notes.Close)

	h := newHost(t)
	listen := freeAddr(t)
	opts := h.options(t)
	opts.Clock = clock
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"files": map[string]any{"url": files.URL}},
	})
	r.waitStatus(t, "files synced", ready("files"))

	// The startup apply added files with no event, and files serves no
	// tools, so its first sync made none either.
	if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
		t.Fatalf("the event log after the startup apply = %v, want empty", got)
	}

	h.writeConfig(t, map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"notes": map[string]any{"url": notes.URL}},
	})
	reloadNow(t, r, h)
	r.waitStatus(t, "only notes", ready("notes"))

	// The listing is newest first, so the removal the reload recorded
	// second is listed first: the reload wrote the addition before the
	// removal.
	want := []admin.Event{
		{Kind: "connector_removed", Connector: "files", Subject: "files"},
		{Kind: "connector_added", Connector: "notes", Subject: "notes"},
	}

	events := r.waitEvents(t, 2).Events

	for _, e := range events {
		if !e.At.Equal(epoch) {
			t.Errorf("%s at %v, want the reload time %v before connecting", e.Kind, e.At, epoch)
		}
	}

	if diff := cmp.Diff(want, events, withoutIDs); diff != "" {
		t.Errorf("the event log after the reload (-want +got):\n%s", diff)
	}
}

// TestConnectorEventsAURLChangeAndASettingChange: both changes are one
// connector_changed, and the detail tells them apart: the url change's
// says so, another setting's says it was not the url. The re-sync of
// either lists no tools, so no tool event joins them.
func TestConnectorEventsAURLChangeAndASettingChange(t *testing.T) {
	before := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	after := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	h := newHost(t)
	listen := freeAddr(t)
	r := serve(t, h, h.options(t), map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"files": map[string]any{"url": before.URL}},
	})
	r.waitStatus(t, "files synced", ready("files"))
	r.waitEvents(t, 0)

	// The url changes: one connector_changed with url_changed true.
	h.writeConfig(t, map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"files": map[string]any{"url": after.URL}},
	})
	reloadNow(t, r, h)
	r.waitStatus(t, "files ready at the new url", ready("files"))

	want := []admin.Event{{Kind: "connector_changed", Connector: "files", Subject: "files", Detail: json.RawMessage(`{"url_changed":true}`)}}

	if diff := cmp.Diff(want, r.waitEvents(t, 1).Events, withoutIDs); diff != "" {
		t.Fatalf("the event log after the url changed (-want +got):\n%s", diff)
	}

	// Another setting changes, the url staying as it is: one
	// connector_changed with url_changed false, listed beside the first.
	h.writeConfig(t, map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"files": map[string]any{"url": after.URL, "headers": map[string]any{"x-wayfindr": "test"}}},
	})
	reloadNow(t, r, h)
	r.waitStatus(t, "files ready with the header", ready("files"))

	want = []admin.Event{
		{Kind: "connector_changed", Connector: "files", Subject: "files", Detail: json.RawMessage(`{"url_changed":false}`)},
		{Kind: "connector_changed", Connector: "files", Subject: "files", Detail: json.RawMessage(`{"url_changed":true}`)},
	}

	if diff := cmp.Diff(want, r.waitEvents(t, 2).Events, withoutIDs); diff != "" {
		t.Errorf("the event log after a setting changed too (-want +got):\n%s", diff)
	}
}

// TestConnectorEventsAReloadThatChangesNothing: a reload whose diff is
// all Unchanged records none, and one that does change something still
// does, so the empty reload left nothing behind that a later listing
// would count.
func TestConnectorEventsAReloadThatChangesNothing(t *testing.T) {
	first := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	second := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	h := newHost(t)
	listen := freeAddr(t)
	files := func(url string) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"connectors": map[string]any{"files": map[string]any{"url": url}},
		}
	}
	r := serve(t, h, h.options(t), files(first.URL))
	r.waitStatus(t, "files synced", ready("files"))

	if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
		t.Fatalf("the event log after the startup apply = %v, want empty", got)
	}

	h.writeConfig(t, files(first.URL))
	reloadNow(t, r, h)

	if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
		t.Errorf("the event log after a reload that changed nothing = %v, want empty", got)
	}

	h.writeConfig(t, files(second.URL))
	reloadNow(t, r, h)
	r.waitStatus(t, "files ready again", ready("files"))

	want := []admin.Event{{Kind: "connector_changed", Connector: "files", Subject: "files", Detail: json.RawMessage(`{"url_changed":true}`)}}

	if diff := cmp.Diff(want, r.waitEvents(t, 1).Events, withoutIDs); diff != "" {
		t.Errorf("the event log after the url change beside the empty reload (-want +got):\n%s", diff)
	}
}

// TestConnectorEventsASaveThatFollowsASaveNeverRemovesTheConnector: the
// harness writes the config atomically, as the CLI does through
// newfile.Replace, so however fast one save follows another, a reload reads
// a whole file, and both files of the alternation have the connector.
// Fifty saves of a few kilobytes, each following the one before at once,
// must leave the event log without a connector_removed and without a
// connector_added: no reload ever saw the file without its connector. An
// in-place write truncates first, and a reload that raced it read the
// empty half and removed the connector (wayfindr-xdyz).
func TestConnectorEventsASaveThatFollowsASaveNeverRemovesTheConnector(t *testing.T) {
	first := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	second := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	h := newHost(t)
	listen := freeAddr(t)

	// A few kilobytes of headers, so a save is real work and a reload has a
	// file of substance to read.
	headers := map[string]any{}

	for i := range 64 {
		headers[fmt.Sprintf("x-wayfindr-%02d", i)] = "0123456789abcdef0123456789abcdef"
	}

	files := func(url string) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"connectors": map[string]any{"files": map[string]any{"url": url, "headers": headers}},
		}
	}

	r := serve(t, h, h.options(t), files(first.URL))
	r.waitStatus(t, "files synced", ready("files"))
	r.waitEvents(t, 0)

	for i := range 50 {
		if i%2 == 0 {
			h.writeConfig(t, files(first.URL))
		} else {
			h.writeConfig(t, files(second.URL))
		}
	}

	// The event log is written in order, so once it has stopped growing for
	// two reads, longer than the watcher's debounce, every reload the saves
	// caused is in it.
	var events []admin.Event

	deadline := time.Now().Add(waitLimit)

	for quiet := 0; quiet < 2; {
		if time.Now().After(deadline) {
			t.Fatalf("the event log never settled; last: %v", eventLines(r.events(t).Events))
		}

		time.Sleep(300 * time.Millisecond)

		now := r.events(t).Events

		if len(now) == len(events) {
			quiet++
		} else {
			quiet = 0
		}

		events = now
	}

	if len(events) == 0 {
		t.Fatal("the event log holds no events; the saves reloaded nothing")
	}

	for _, e := range events {
		if e.Kind == "connector_removed" || e.Kind == "connector_added" {
			t.Errorf("the event log holds %s of %s: a reload saw the config without its connector", e.Kind, e.Connector)
		}
	}

	r.waitStatus(t, "files still ready", ready("files"))
}

// TestConnectorEventsTheStartupApplyWritesNone: the startup apply is a
// diff from no config, where every connector is Added, so it emits
// nothing, though it has connectors to add. The syncs it starts still
// write their tool events, so the log was on and working; a reload that
// then adds a connector writes its own, so the empty connector log is the
// startup's doing and not a dead log's.
func TestConnectorEventsTheStartupApplyWritesNone(t *testing.T) {
	echo := tool("echo", "Echo the arguments back.", nil)
	withTool := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools(echo))
	bare := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	later := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	h := newHost(t)
	listen := freeAddr(t)
	r := serve(t, h, h.options(t), map[string]any{
		"server": map[string]any{"listen": listen},
		"connectors": map[string]any{
			"echo": map[string]any{"url": withTool.URL},
			"bare": map[string]any{"url": bare.URL},
		},
	})
	r.waitStatus(t, "echo and bare synced", ready("echo", "bare"))

	if diff := cmp.Diff([]string{"echo:tool_added"}, eventLines(r.waitEvents(t, 1).Events)); diff != "" {
		t.Fatalf("the event log after the startup apply (-want +got):\n%s", diff)
	}

	// Wait out the writer before asking for the connector kinds alone:
	// Record queues and returns, and a queued event is stored a moment
	// later.
	time.Sleep(250 * time.Millisecond)

	if got := waitConnectorEvents(t, r, 0); len(got) != 0 {
		t.Errorf("connector events after the startup apply = %v, want none", got)
	}

	h.writeConfig(t, map[string]any{
		"server": map[string]any{"listen": listen},
		"connectors": map[string]any{
			"echo":  map[string]any{"url": withTool.URL},
			"bare":  map[string]any{"url": bare.URL},
			"later": map[string]any{"url": later.URL},
		},
	})
	reloadNow(t, r, h)
	r.waitStatus(t, "later ready too", ready("bare", "echo", "later"))

	// The listing is newest first: the reload's addition, then the
	// startup's tool event.
	want := []admin.Event{
		{Kind: "connector_added", Connector: "later", Subject: "later"},
		{Kind: "tool_added", Connector: "echo", Subject: "echo", DefinitionHash: hexOf(hashOf(t, echo)), Detail: json.RawMessage(`{"class":"destructive"}`)},
	}

	if diff := cmp.Diff(want, r.waitEvents(t, 2).Events, withoutIDs); diff != "" {
		t.Errorf("the event log after the reload added later (-want +got):\n%s", diff)
	}
}

// TestConnectorEventsWithTheLogOffRecordNone: [events] retention "0s"
// turns the log off, so nothing the startup apply, a sync, or any of the
// reloads above changes is recorded, and GET /admin/events reports 0s.
func TestConnectorEventsWithTheLogOffRecordNone(t *testing.T) {
	first := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools(tool("echo", "Echo the arguments back.", nil)))
	second := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	third := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools())
	off := func(listen, url string) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"events":     map[string]any{"retention": "0s"},
			"connectors": map[string]any{"files": map[string]any{"url": url}},
		}
	}
	h := newHost(t)
	listen := freeAddr(t)
	r := serve(t, h, h.options(t), off(listen, first.URL))
	r.waitStatus(t, "files synced", ready("files"))

	if got := r.events(t).Retention; got != "0s" {
		t.Fatalf("retention = %s with the log off, want 0s", got)
	}

	if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
		t.Fatalf("the event log after the startup apply and the first sync with the log off = %v, want empty", got)
	}

	// A reload that adds one connector and removes another.
	h.writeConfig(t, map[string]any{
		"server":     map[string]any{"listen": listen},
		"events":     map[string]any{"retention": "0s"},
		"connectors": map[string]any{"notes": map[string]any{"url": second.URL}},
	})
	reloadNow(t, r, h)
	r.waitStatus(t, "only notes", ready("notes"))

	if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
		t.Errorf("the event log after the add-and-remove reload with the log off = %v, want empty", got)
	}

	// A reload that changes the url, and one that changes another setting.
	for _, cfg := range []map[string]any{
		{
			"server":     map[string]any{"listen": listen},
			"events":     map[string]any{"retention": "0s"},
			"connectors": map[string]any{"notes": map[string]any{"url": third.URL}},
		},
		{
			"server":     map[string]any{"listen": listen},
			"events":     map[string]any{"retention": "0s"},
			"connectors": map[string]any{"notes": map[string]any{"url": third.URL, "headers": map[string]any{"x-wayfindr": "test"}}},
		},
	} {
		h.writeConfig(t, cfg)
		reloadNow(t, r, h)
		r.waitStatus(t, "notes ready again", ready("notes"))

		if got := eventLines(r.waitEvents(t, 0).Events); len(got) != 0 {
			t.Errorf("the event log after a reload with the log off = %v, want empty", got)
		}
	}
}

// TestConnectorEventsAConnectorRemovedWhileStoppedIsOneRemovalAtStartup:
// a connector removed from the config while the daemon was stopped has
// its catalog dropped at startup, and that drop is one connector_removed,
// its name for connector and subject and no detail. Its tools make no
// tool_removed: the drop reports through no sync, so the removal is the
// connector's event alone, and the startup apply, a diff from no config,
// adds nothing.
func TestConnectorEventsAConnectorRemovedWhileStoppedIsOneRemovalAtStartup(t *testing.T) {
	echo := tool("echo", "Echo the arguments back.", nil)
	up := fakeupstream.StartStreamable(t, fakeupstream.V20260728, fakeupstream.WithTools(echo))
	h := newHost(t)
	listen := freeAddr(t)
	initHost(t, h, map[string]any{
		"server":     map[string]any{"listen": listen},
		"connectors": map[string]any{"notes": map[string]any{"url": up.URL}},
	})
	before := start(t, h, h.options(t))
	before.waitStatus(t, "notes synced", synced("notes"))

	// The subject of a tool event is the tool's name, not the
	// connector's.
	if diff := cmp.Diff([]string{"echo:tool_added"}, eventLines(before.waitEvents(t, 1).Events)); diff != "" {
		t.Fatalf("the event log after the first daemon's startup (-want +got):\n%s", diff)
	}

	before.stop()

	// notes is gone from the config the next daemon starts with.
	h.writeConfig(t, map[string]any{"server": map[string]any{"listen": listen}})
	r := start(t, h, h.options(t))

	if diff := cmp.Diff([]string{"notes:connector_removed", "echo:tool_added"}, eventLines(r.waitEvents(t, 2).Events)); diff != "" {
		t.Fatalf("the event log after the startup drop (-want +got):\n%s", diff)
	}

	want := []admin.Event{{Kind: "connector_removed", Connector: "notes", Subject: "notes"}}

	if diff := cmp.Diff(want, waitConnectorEvents(t, r, 1), withoutIDs); diff != "" {
		t.Errorf("the startup drop's connector event (-want +got):\n%s", diff)
	}
}

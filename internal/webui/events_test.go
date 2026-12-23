package webui_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
	"github.com/atomicpages/wayfindr/internal/webui"
)

// The Events page (GET /ui/events): the event log as the console shows it
// (ADR 0027), through the console's handler with the admin API faked.

// Events is the event log the plain fakeAdmin answers: an empty log under
// the default retention, so a page that reads none of it answers alike.
// The events tests use an eventsAdmin, which replaces this method.
func (f *fakeAdmin) Events(context.Context, admin.EventsQuery) (admin.Events, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return admin.Events{Retention: "2160h0m0s"}, nil
}

// eventsAdmin is a fakeAdmin whose Events answers events and records what
// the page asked for, so a test can pin what reached the daemon.
type eventsAdmin struct {
	*fakeAdmin

	// events is what Events answers; queries records each query it got.
	events  admin.Events
	queries []admin.EventsQuery
}

func (f *eventsAdmin) Events(_ context.Context, q admin.EventsQuery) (admin.Events, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)

	return f.events, nil
}

// eventsConsole is a signed-in console whose daemon answers the event log
// with events.
func eventsConsole(t *testing.T, events admin.Events) (*console, *eventsAdmin, *http.Cookie) {
	t.Helper()

	clock := &fakeClock{now: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)}
	sessions := webui.NewSessions(clock.Now)
	fa := &eventsAdmin{fakeAdmin: &fakeAdmin{status: admin.Status{Version: "v1.2.3"}}, events: events}
	h, err := webui.New(webui.Options{Admin: fa, Sessions: sessions, Now: clock.Now, Logger: zerolog.New(zerolog.NewTestWriter(t))})

	if err != nil {
		t.Fatalf("New: %v", err)
	}

	c := &console{h: h, sessions: sessions, admin: fa.fakeAdmin, clock: clock}

	return c, fa, c.signIn(t)
}

// everyKind is the event log's closed set of kinds (ADR 0027), as this
// test knows it independently of the page.
func everyKind() []store.EventKind {
	return []store.EventKind{
		store.EventToolAdded, store.EventToolChanged, store.EventToolRemoved,
		store.EventConnectorAdded, store.EventConnectorRemoved, store.EventConnectorChanged,
		store.EventTokenCreated, store.EventTokenRevoked,
		store.EventSecretSet, store.EventSecretDeleted,
		store.EventCredentialStored, store.EventCredentialRevoked,
		store.EventApprovalGranted, store.EventApprovalDenied,
	}
}

// loggedEvents is the event log the events pages are tested with, newest
// first as the daemon lists it, at the fake clock's 2026-11-12 10:00 UTC.
// Oldest first, it holds one event of every kind, so every branch of the
// page's switch is pinned, and three more that say a kind differently: a
// connector change with the url changed and one without, a token created
// for an OAuth grant, and a credential revoked whose detail is empty.
func loggedEvents() []admin.Event {
	defRead, defWrite := strings.Repeat("aa", 32), strings.Repeat("bb", 32)
	defLost := strings.Repeat("cc", 32)
	fpGranted, fpDenied := strings.Repeat("71", 16), strings.Repeat("e5", 16)

	// at is m minutes past nine on the day of the fake clock.
	at := func(m int) time.Time { return time.Date(2026, 11, 12, 9, m, 0, 0, time.UTC) }

	return []admin.Event{
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b10", At: at(59), Kind: store.EventApprovalDenied, Connector: "github", Subject: "9f2a01",
			Detail: []byte(`{"created":"2026-11-12T09:51:07.000000009Z","tool":"delete_repo","client_token":"grok-bot@1763000100000","argument_fingerprint":"` + fpDenied + `"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0f", At: at(58), Kind: store.EventApprovalGranted, Connector: "github", Subject: "b7c1e0",
			Detail: []byte(`{"created":"2026-11-12T09:51:03.000000001Z","tool":"create_issue","client_token":"nightly-triage@1763000000000","argument_fingerprint":"` + fpGranted + `"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0e", At: at(57), Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear",
			Detail: []byte(`{"grant":"authorization_code"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0d", At: at(56), Kind: store.EventCredentialRevoked, Connector: "jira", Subject: "jira",
			Detail: []byte(`{"grant":"client_credentials"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0c", At: at(55), Kind: store.EventCredentialRevoked, Connector: "github", Subject: "github"},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0b", At: at(54), Kind: store.EventSecretDeleted, Subject: "smtp-password"},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b0a", At: at(53), Kind: store.EventSecretSet, Subject: "smtp-password"},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b09", At: at(52), Kind: store.EventTokenRevoked, Subject: "grok-bot",
			Detail: []byte(`{"kind":"remote","connectors":["github"],"created":"2026-11-10T08:00:00.000Z"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b08", At: at(51), Kind: store.EventTokenCreated, Subject: "nightly-triage",
			Detail: []byte(`{"kind":"scoped","connectors":["github","linear"],"created":"2026-11-12T09:00:00.000Z"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b07", At: at(50), Kind: store.EventTokenCreated, Subject: "chatgpt",
			Detail: []byte(`{"kind":"grant","connectors":["github"],"created":"2026-11-11T18:30:00.000Z"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b06", At: at(49), Kind: store.EventConnectorChanged, Connector: "jira", Subject: "jira",
			Detail: []byte(`{"url_changed":false}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b05", At: at(48), Kind: store.EventConnectorChanged, Connector: "linear", Subject: "linear",
			Detail: []byte(`{"url_changed":true}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b04", At: at(47), Kind: store.EventToolRemoved, Connector: "github", Subject: "delete_repo",
			DefinitionHash: defLost, Detail: []byte(`{"class":"destructive"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b03", At: at(46), Kind: store.EventToolChanged, Connector: "github", Subject: "create_issue",
			DefinitionHash: defWrite, PreviousDefinitionHash: defRead,
			Detail: []byte(`{"class":"write","previous_class":"read","changed":["description","input_schema"]}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b02", At: at(45), Kind: store.EventToolAdded, Connector: "github", Subject: "create_issue",
			DefinitionHash: defRead, Detail: []byte(`{"class":"read"}`)},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b01", At: at(44), Kind: store.EventConnectorAdded, Connector: "github", Subject: "github"},
		{ID: "0193f304-0000-7b2d-8c3a-9f1e2d3c4b00", At: at(43), Kind: store.EventConnectorRemoved, Connector: "notion", Subject: "notion"},
	}
}

// noCSRF is the placeholder content() substitutes on a page whose forms
// carry no csrf field, as the events page's filter form does not.
const noCSRF = "no-csrf-on-the-events-page"

func TestEventsPageGolden(t *testing.T) {
	c, _, ck := eventsConsole(t, admin.Events{Retention: "2160h0m0s", Events: loggedEvents()})
	rec := c.get("/ui/events", ck)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/events = %d, want 200", rec.Code)
	}

	golden(t, "events.html", content(t, rec.Body.String(), noCSRF))
}

func TestEventsPageGoldenWhenEmptyAndWhenOff(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		c, _, ck := eventsConsole(t, admin.Events{Retention: "2160h0m0s"})
		rec := c.get("/ui/events", ck)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /ui/events = %d, want 200", rec.Code)
		}

		golden(t, "events_empty.html", content(t, rec.Body.String(), noCSRF))
	})

	t.Run("off", func(t *testing.T) {
		c, _, ck := eventsConsole(t, admin.Events{Retention: "0s"})
		rec := c.get("/ui/events", ck)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /ui/events = %d, want 200", rec.Code)
		}

		golden(t, "events_off.html", content(t, rec.Body.String(), noCSRF))
	})
}

// TestEventsPageSendsTheFiltersToTheDaemon: the connector and kind the
// form chose reach the admin client as the query's Connectors and Kinds,
// and nothing is selected when the query string is empty. With nothing
// back, the page says so one way with a filter set and another without,
// and the selects keep the choice.
func TestEventsPageSendsTheFiltersToTheDaemon(t *testing.T) {
	c, fa, ck := eventsConsole(t, admin.Events{Retention: "2160h0m0s"})
	c.admin.status.Connectors = []admin.Connector{{Name: "github", State: upstream.StateReady}}
	c.get("/ui/events", ck)

	want := []admin.EventsQuery{{Limit: 100}}

	if diff := cmp.Diff(want, fa.queries); diff != "" {
		t.Errorf("an empty query string asked for (-want +got):\n%s", diff)
	}

	c.get("/ui/events?connector=github&kind=tool_changed", ck)
	want = append(want, admin.EventsQuery{Connectors: []string{"github"}, Kinds: []string{"tool_changed"}, Limit: 100})

	if diff := cmp.Diff(want, fa.queries); diff != "" {
		t.Errorf("the filters asked for (-want +got):\n%s", diff)
	}

	body := c.get("/ui/events?connector=github&kind=tool_changed", ck).Body.String()

	for _, w := range []string{
		`<option value="github" selected>`,
		`<option value="tool_changed" selected>`,
		"No events match these filters.",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the filtered page lacks %q", w)
		}
	}

	if strings.Contains(body, "No events yet.") {
		t.Error("the filtered page says there are no events yet")
	}
}

// TestEventsPageSaysWhenTheLogIsOff: the off state is set exactly when the
// retention is "0s", and the notice names the key that turns the log back
// on; otherwise the page says how long events are kept.
func TestEventsPageSaysWhenTheLogIsOff(t *testing.T) {
	for _, tc := range []struct {
		retention, kept string
		off             bool
	}{
		{retention: "0s", off: true},
		{retention: "2160h0m0s", kept: "Kept for 90 days."},
		{retention: "720h0m0s", kept: "Kept for 30 days."},
	} {
		t.Run(tc.retention, func(t *testing.T) {
			c, _, ck := eventsConsole(t, admin.Events{Retention: tc.retention})
			body := c.get("/ui/events", ck).Body.String()

			if got := strings.Contains(body, "The event log is off"); got != tc.off {
				t.Errorf("retention %s: the page says the log is off = %t, want %t", tc.retention, got, tc.off)
			}

			if tc.off {
				if !strings.Contains(body, "events.retention") {
					t.Error("the off notice does not name events.retention")
				}

				if strings.Contains(body, "Kept for") {
					t.Error("the page says how long events are kept while the log is off")
				}

				return
			}

			if !strings.Contains(body, tc.kept) {
				t.Errorf("the page lacks %q", tc.kept)
			}
		})
	}
}

// TestEventsPageOffersEveryKind: the kind filter lists every kind, each
// labelled in words, "any" first; and the fixture holds one event of every
// kind, so the golden page pins every branch of the switch.
func TestEventsPageOffersEveryKind(t *testing.T) {
	c, _, ck := eventsConsole(t, admin.Events{Retention: "2160h0m0s", Events: loggedEvents()})
	body := c.get("/ui/events", ck).Body.String()

	if !strings.Contains(body, `<option value="" selected>Any kind</option>`) {
		t.Error("the kind filter does not open with any, chosen")
	}

	for _, k := range everyKind() {
		if !strings.Contains(body, `<option value="`+string(k)+`">`) {
			t.Errorf("the kind filter lacks %s", k)
		}
	}

	seen := map[store.EventKind]bool{}

	for _, e := range loggedEvents() {
		seen[e.Kind] = true
	}

	for _, k := range everyKind() {
		if !seen[k] {
			t.Errorf("the fixture has no %s event, so the golden pins no branch for it", k)
		}
	}
}

// TestEventsPageEscapesWhatTheDaemonRecorded: an event's subject and
// detail are names from elsewhere, and none of them — the connector, the
// subject, a class, a token kind's word, a connector list, a client token
// instance, a fingerprint, a definition hash — reaches the page as markup.
func TestEventsPageEscapesWhatTheDaemonRecorded(t *testing.T) {
	events := admin.Events{Retention: "2160h0m0s", Events: []admin.Event{ //nolint:gosec // G101: markup in a fixture's detail fields, not a credential
		{ID: "e-1", At: time.Date(2026, 11, 12, 9, 45, 0, 0, time.UTC), Kind: store.EventToolAdded, Connector: `<b>c</b>`,
			Subject: `<script>alert(1)</script>`, DefinitionHash: `<i>h</i>`,
			Detail: []byte(`{"class":"write\" onclick=\"alert(2)"}`)},
		{ID: "e-2", At: time.Date(2026, 11, 12, 9, 46, 0, 0, time.UTC), Kind: store.EventTokenCreated, Subject: `<b>tok</b>`,
			Detail: []byte(`{"kind":"<b>k</b>","connectors":["<b>g</b>"],"created":"2026-11-12T09:00:00Z"}`)},
		{ID: "e-3", At: time.Date(2026, 11, 12, 9, 47, 0, 0, time.UTC), Kind: store.EventApprovalGranted, Connector: "github", Subject: `<b>ap</b>`,
			Detail: []byte(`{"created":"2026-11-12T09:00:00Z","tool":"<script>alert(3)</script>","client_token":"<b>i</b>","argument_fingerprint":"<u>fp</u>"}`)},
	}}
	c, _, ck := eventsConsole(t, events)
	body := c.get("/ui/events", ck).Body.String()

	for _, bad := range []string{
		"<script>alert", "<b>c</b>", "<b>tok</b>", "<b>k</b>", "<b>g</b>", "<b>ap</b>", "<b>i</b>", "<u>fp</u>", "<i>h</i>", `onclick="alert(2)"`,
	} {
		if strings.Contains(body, bad) {
			t.Errorf("the page holds %q as markup", bad)
		}
	}

	for _, good := range []string{
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"&lt;script&gt;alert(3)&lt;/script&gt;",
	} {
		if !strings.Contains(body, good) {
			t.Errorf("the page lacks %q", good)
		}
	}
}

// TestEventsPageMakesAnUpstreamsTextVisible: a subject, a connector, and
// the names inside a detail are someone else's text, which the store
// keeps unclipped, and the template escapes markup but not a character
// that would reorder the text or that the owner could not see. So each
// goes through redact.Visible first, as the approvals page's client and
// tool do, and the page holds it as an escape: in the scope cell, in the
// letter of the connector's logo, in a class badge, and in the detail.
func TestEventsPageMakesAnUpstreamsTextVisible(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 11, 12, 9, m, 0, 0, time.UTC) }
	fp := strings.Repeat("e5", 16)
	events := admin.Events{Retention: "2160h0m0s", Events: []admin.Event{
		// A tool an upstream published, under a connector a config
		// named: an escape sequence that would clear the screen, a
		// line break, and a tab.
		{ID: "e-1", At: at(45), Kind: store.EventToolAdded, Connector: "lin\x1b[2J\near", Subject: "a\x1b[2J\tb",
			Detail: []byte(`{"class":"write\u202e"}`)},
		// A token's connectors are names inside a detail.
		{ID: "e-2", At: at(46), Kind: store.EventTokenCreated, Subject: "nightly\u202Etriage",
			Detail: []byte(`{"kind":"scoped","connectors":["lin\tear","sl\u0007ack"],"created":"2026-11-12T09:00:00Z"}`)},
		// An approval's tool and token instance are too. The connector
		// begins with a bidi override, which would otherwise be the
		// first character of its logo's letter.
		{ID: "e-3", At: at(47), Kind: store.EventApprovalGranted, Connector: "\u202egithub", Subject: "b7c1e0\x1b[2J",
			Detail: []byte(`{"created":"2026-11-12T09:00:00Z","tool":"post\n\u001b[31mmessage","client_token":"grok-bot\u200b@1","argument_fingerprint":"` + fp + `"}`)},
	}}
	c, _, ck := eventsConsole(t, events)
	body := c.get("/ui/events", ck).Body.String()

	for _, bad := range []string{"\x1b", "\x07", "\u202e", "\u200b", "\t"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page holds %q, which would reorder the text or the owner could not see", bad)
		}
	}

	for _, want := range []string{
		// The scope: the connector's letter, its name before the
		// subject's, and the subject alone for a token.
		`<span class="letter">L</span>`, `<span class="ns">lin\u001B[2J\u000Aear.</span><wbr>a\u001B[2J\u0009b</td>`,
		`<td class="hide-sm">nightly\u202Etriage</td>`,
		`<span class="letter">\</span>`, `<span class="ns">\u202Egithub.</span><wbr>b7c1e0\u001B[2J</td>`,
		// A class badge, and the names inside the details.
		`<span class="badge cls-write\u202E">write\u202E</span>`,
		`scoped client token · lin\u0009ear, sl\u0007ack · created Nov 12, 2026, 09:00:00 UTC`,
		`post\u000A\u001B[31mmessage · grok-bot\u200B@1 · fingerprint <span class="mono" title="` + fp + `">e5e5e5e5e5e5</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

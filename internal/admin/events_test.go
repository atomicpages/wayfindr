package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/uuid"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

// eventFixtures are, a minute apart from base on, oldest first, rows of the
// event log that between them carry every shape the wire has:
//
//   - events[0] is a tool event: it names its definition hash and has a
//     detail, whose keys are in no sorted order, so re-encoding it would
//     show.
//   - events[1] is a change: it names the hash it replaced too, and has no
//     detail.
//   - events[2] is about no connector, and has a detail.
//   - events[3] has neither a connector, a hash, nor a detail.
func eventFixtures(user string, base time.Time) []store.Event {
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	definition := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

	return []store.Event{
		{UserID: user, At: at(0), Kind: store.EventToolAdded, Connector: "github", Subject: "create_issue",
			DefinitionHash: definition(0x22),
			Detail:         `{"what":"input_schema","changes":{"required":true,"annotations":false},"class":"write"}`},
		{UserID: user, At: at(1), Kind: store.EventToolChanged, Connector: "github", Subject: "create_issue",
			DefinitionHash:         definition(0x33),
			PreviousDefinitionHash: definition(0x22)},
		{UserID: user, At: at(2), Kind: store.EventTokenCreated, Subject: "nightly-triage",
			Detail: `{"kind":"scoped"}`},
		{UserID: user, At: at(3), Kind: store.EventSecretSet, Subject: "notes"},
	}
}

// recordEvents stores events and returns them with the ids the store
// minted, still oldest first. The listing reads the first event's user's
// rows alone, so a test that recorded another user's events alongside gets
// this fixture's back.
func recordEvents(t *testing.T, st store.Store, events []store.Event) []store.Event {
	t.Helper()

	if err := st.RecordEvents(t.Context(), events); err != nil {
		t.Fatal(err)
	}

	listed, err := st.ListEvents(t.Context(), store.EventFilter{UserID: events[0].UserID, Limit: len(events)})

	if err != nil {
		t.Fatal(err)
	}

	if len(listed) != len(events) {
		t.Fatalf("ListEvents listed %d events, want %d", len(listed), len(events))
	}

	// The listing is newest first.
	for i := range events {
		events[i].ID = listed[len(listed)-1-i].ID
	}

	return events
}

// eventPlaces maps each event's id to its place in its fixture, counted
// from 1 at the oldest.
func eventPlaces(events []store.Event) map[string]int {
	m := make(map[string]int, len(events))

	for i, e := range events {
		m[e.ID] = i + 1
	}

	return m
}

// withEventStandIns is a response body indented as the goldens are, with
// each of events' ids replaced by its stand-in: the store mints ids at
// random, so a golden pins every byte but them.
func withEventStandIns(t *testing.T, body []byte, events []store.Event) string {
	t.Helper()

	var indented bytes.Buffer

	if err := json.Indent(&indented, body, "", "  "); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, body)
	}

	got := indented.String()

	for i, e := range events {
		got = strings.ReplaceAll(got, strconv.Quote(e.ID), strconv.Quote(standIn(i+1)))
	}

	return got
}

// TestEventsListsTheLogNewestFirst walks the event log as a reader would:
// newest first, every column in its place, the hashes as lowercase hex,
// and a detail that is the stored object, byte for byte. The ids are the
// store's, UUIDv7s the golden shows stand-ins in place of.
func TestEventsListsTheLogNewestFirst(t *testing.T) {
	st, user := newStore(t)
	// A zone other than UTC: the response normalises every time to UTC.
	base := time.Date(2026, 11, 8, 11, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	events := recordEvents(t, st, eventFixtures(user, base))
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.EventRetention = func() time.Duration { return 2160 * time.Hour }
	c, srv := serve(t, opts)

	// The JSON shape is the wire the CLI and the console read, so it is
	// pinned byte for byte.
	code, body := get(t, srv, srv.URL+"/admin/events")

	if code != http.StatusOK {
		t.Fatalf("GET /admin/events = %d, want 200; body: %s", code, body)
	}

	for _, e := range events {
		if id, err := uuid.Parse(e.ID); err != nil || id.Version() != 7 {
			t.Errorf("listed id %q is not a UUIDv7 (err %v)", e.ID, err)
		}
	}

	if diff := cmp.Diff(golden(t, "events.json"), withEventStandIns(t, body, events)); diff != "" {
		t.Errorf("response differs from testdata/events.json (-want +got):\n%s", diff)
	}

	// The client reads the same contract back: the stand-ins in place of
	// the ids, and the details as the wire carries them, byte for byte.
	want := admin.Events{
		Retention: "2160h0m0s",
		Events: []admin.Event{
			{
				ID:      standIn(4),
				At:      time.Date(2026, 11, 8, 9, 3, 0, 0, time.UTC),
				Kind:    "secret_set",
				Subject: "notes",
			},
			{
				ID:      standIn(3),
				At:      time.Date(2026, 11, 8, 9, 2, 0, 0, time.UTC),
				Kind:    "token_created",
				Subject: "nightly-triage",
				Detail:  json.RawMessage(`{"kind":"scoped"}`),
			},
			{
				ID:                     standIn(2),
				At:                     time.Date(2026, 11, 8, 9, 1, 0, 0, time.UTC),
				Kind:                   "tool_changed",
				Connector:              "github",
				Subject:                "create_issue",
				DefinitionHash:         strings.Repeat("3", 64),
				PreviousDefinitionHash: strings.Repeat("2", 64),
			},
			{
				ID:             standIn(1),
				At:             time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC),
				Kind:           "tool_added",
				Connector:      "github",
				Subject:        "create_issue",
				DefinitionHash: strings.Repeat("2", 64),
				Detail:         json.RawMessage(`{"what":"input_schema","changes":{"required":true,"annotations":false},"class":"write"}`),
			},
		},
	}

	got, err := c.Events(t.Context(), admin.EventsQuery{})

	if err != nil {
		t.Fatalf("Client.Events: %v", err)
	}

	// The ids are the store's: the listing is newest first, so its first
	// event is the fixture's stand-in 4.
	for i := range got.Events {
		got.Events[i].ID = standIn(4 - i)
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Client.Events (-want +got):\n%s", diff)
	}
}

// TestEventsClientSendsEveryFilter: the client sends each filter, and the
// wire applies it, alone and with the others. The places are those of
// eventFixtures, newest first; the fifth event is another user's and never
// comes back, whatever the filter.
func TestEventsClientSendsEveryFilter(t *testing.T) {
	st, user := newStore(t)
	another := uuid.NewString()
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	// A fifth event of the user's, on another connector: the connector
	// filter has two of the user's connectors to name. Its place in the
	// fixture is 5, after the four of eventFixtures.
	events := recordEvents(t, st, append(eventFixtures(user, base), store.Event{UserID: user, At: base.Add(4 * time.Minute),
		Kind: store.EventToolRemoved, Connector: "linear", Subject: "post_message"}))
	// Another user's event, after every of the user's: never listed,
	// whatever the filter.
	if err := st.RecordEvents(t.Context(), []store.Event{{UserID: another, At: base.Add(5 * time.Minute),
		Kind: store.EventToolAdded, Connector: "github", Subject: "create_issue"}}); err != nil {
		t.Fatal(err)
	}

	ids := eventPlaces(events)
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	tests := []struct {
		name  string
		query admin.EventsQuery
		want  []int
	}{
		{"all", admin.EventsQuery{}, []int{5, 4, 3, 2, 1}},
		{"one connector", admin.EventsQuery{Connectors: []string{"github"}}, []int{2, 1}},
		{"two connectors", admin.EventsQuery{Connectors: []string{"github", "linear"}}, []int{5, 2, 1}},
		{"one kind", admin.EventsQuery{Kinds: []string{"tool_added"}}, []int{1}},
		{"two kinds", admin.EventsQuery{Kinds: []string{"tool_added", "tool_changed"}}, []int{2, 1}},
		{"since", admin.EventsQuery{Since: base.Add(time.Minute)}, []int{5, 4, 3, 2}},
		{"limit", admin.EventsQuery{Limit: 2}, []int{5, 4}},
		{"combined", admin.EventsQuery{Connectors: []string{"github"},
			Kinds: []string{"tool_added", "tool_changed"}, Since: base.Add(time.Minute), Limit: 1}, []int{2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := c.Events(t.Context(), tt.query)

			if err != nil {
				t.Fatalf("Client.Events: %v", err)
			}

			got := make([]int, 0, len(res.Events))

			for _, e := range res.Events {
				n, ok := ids[e.ID]

				if !ok {
					t.Fatalf("admin API listed event %q, which the fixture never recorded", e.ID)
				}

				got = append(got, n)
			}

			if diff := cmp.Diff(tt.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("events, by their place in the fixture (-want +got):\n%s", diff)
			}
		})
	}
}

// TestEventsNeverListAnotherUsers: the log is the user's. A filter that
// matches the other user's event by kind still lists none of it, and the
// raw body carries nothing of it.
func TestEventsNeverListAnotherUsers(t *testing.T) {
	st, user := newStore(t)
	another := uuid.NewString()
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	recordEvents(t, st, []store.Event{{UserID: user, At: base, Kind: store.EventSecretSet, Subject: "mine"}})
	recordEvents(t, st, []store.Event{{UserID: another, At: base.Add(time.Minute),
		Kind: store.EventSecretSet, Subject: "theirs"}})
	c, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	res, err := c.Events(t.Context(), admin.EventsQuery{Kinds: []string{"secret_set"}})

	if err != nil {
		t.Fatalf("Client.Events: %v", err)
	}

	var got []string

	for _, e := range res.Events {
		got = append(got, e.Subject)
	}

	if diff := cmp.Diff([]string{"mine"}, got); diff != "" {
		t.Errorf("subjects (-want +got):\n%s", diff)
	}

	code, body := get(t, srv, srv.URL+"/admin/events")

	if code != http.StatusOK {
		t.Fatalf("GET /admin/events = %d, want 200", code)
	}

	if strings.Contains(string(body), "theirs") {
		t.Errorf("the listing carries another user's event: %s", body)
	}
}

// TestEventsReportsTheLogOffWithAnEmptyArray: with no EventRetention the
// event log is off, and the body says so with "0s" and an empty array.
func TestEventsReportsTheLogOffWithAnEmptyArray(t *testing.T) {
	st, user := newStore(t)
	// No EventRetention: the event log is off.
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))
	code, body := get(t, srv, srv.URL+"/admin/events")

	if want := `{"retention":"0s","events":[]}`; code != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Errorf("GET /admin/events = %d %s, want 200 %s", code, body, want)
	}
}

// TestEventsReportsAZeroRetentionAsOff: a zero duration from the option is
// off, as no option is. What the store keeps still lists: that the log is
// off is the writer's business, not the listing's.
func TestEventsReportsAZeroRetentionAsOff(t *testing.T) {
	st, user := newStore(t)
	recordEvents(t, st, eventFixtures(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.EventRetention = func() time.Duration { return 0 }
	c, _ := serve(t, opts)

	res, err := c.Events(t.Context(), admin.EventsQuery{})

	if err != nil {
		t.Fatalf("Client.Events: %v", err)
	}

	if res.Retention != "0s" || len(res.Events) != 4 {
		t.Fatalf("Client.Events = retention %q with %d events, want \"0s\" with 4", res.Retention, len(res.Events))
	}
}

// TestEventsRefusesAMalformedQuery: a kind outside the set, and a since or
// a limit that is not one, are 400s. A parameter the route doesn't know is
// ignored, as it is for calls.
func TestEventsRefusesAMalformedQuery(t *testing.T) {
	st, user := newStore(t)
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	for _, query := range []string{
		"kind=bogus",
		"kind=",
		"kind=tool_addedd",
		"kind=TOOL_ADDED",
		"kind=tool_added&kind=bogus",
		"since=yesterday",
		"limit=0",
		"limit=1001",
		"limit=ten",
	} {
		t.Run(query, func(t *testing.T) {
			if code, body := get(t, srv, srv.URL+"/admin/events?"+query); code != http.StatusBadRequest {
				t.Errorf("GET /admin/events?%s = %d %s, want 400", query, code, body)
			}
		})
	}

	if code, _ := get(t, srv, srv.URL+"/admin/events?unrelated=1"); code != http.StatusOK {
		t.Errorf("GET /admin/events?unrelated=1 = %d, want 200: an unknown parameter is ignored", code)
	}
}

// TestEventsLimitDefaultsAndCaps: with no limit the list stops at
// DefaultCallsLimit, the maximum is accepted, and past it is a 400.
func TestEventsLimitDefaultsAndCaps(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)

	var batch []store.Event

	for i := range 51 {
		batch = append(batch, store.Event{UserID: user, At: base.Add(time.Duration(i) * time.Minute),
			Kind: store.EventSecretSet, Subject: fmt.Sprintf("note-%02d", i)})
	}

	recordEvents(t, st, batch)
	c, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	// The default is 50, newest first: note-50 is the newest, note-01 the
	// oldest the default keeps.
	res, err := c.Events(t.Context(), admin.EventsQuery{})

	if err != nil {
		t.Fatalf("Client.Events: %v", err)
	}

	if len(res.Events) != 50 || res.Events[0].Subject != "note-50" || res.Events[49].Subject != "note-01" {
		t.Fatalf("the default limit listed %d events, %s first and %s last, want 50, note-50, note-01",
			len(res.Events), res.Events[0].Subject, res.Events[49].Subject)
	}

	// The maximum is accepted, and lists all.
	if res, err = c.Events(t.Context(), admin.EventsQuery{Limit: 1000}); err != nil {
		t.Fatalf("Client.Events at the maximum: %v", err)
	}

	if len(res.Events) != 51 {
		t.Errorf("the maximum listed %d events, want 51", len(res.Events))
	}

	if code, _ := get(t, srv, srv.URL+"/admin/events?limit=1001"); code != http.StatusBadRequest {
		t.Errorf("GET /admin/events?limit=1001 = %d, want 400", code)
	}
}

// brokenEvents is a store whose event log can't be read.
type brokenEvents struct{ store.Store }

func (brokenEvents) ListEvents(context.Context, store.EventFilter) ([]store.Event, error) {
	return nil, errors.New("boom")
}

// TestEventsRouteFailsWith500: a store failure is a fixed 500, and the
// reason goes to the log alone.
func TestEventsRouteFailsWith500(t *testing.T) {
	st, user := newStore(t)
	c, srv := serve(t, options(t, brokenEvents{st}, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/events")

	if want := "event log unavailable; see the daemon log\n"; code != http.StatusInternalServerError || string(body) != want {
		t.Errorf("GET /admin/events = %d %q, want 500 %q", code, body, want)
	}

	if _, err := c.Events(t.Context(), admin.EventsQuery{}); statusOf(err) != http.StatusInternalServerError {
		t.Errorf("Client.Events = %v, want 500", err)
	}
}

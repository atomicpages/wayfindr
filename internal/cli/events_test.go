package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

// eventID is a sample event's id, a UUIDv7 as the store mints them, ending
// in n so the rows can be told apart.
func eventID(n int) string { return fmt.Sprintf("0199f0c5-6b2e-7000-8000-%012d", n) }

// hexHash is a 64-character lowercase hex hash that begins with prefix and
// goes on repeating it, so the characters the table shows are the prefix.
func hexHash(prefix string) string {
	return strings.Repeat(prefix, 64/len(prefix)+1)[:64]
}

// sampleEvents is every kind of event the log holds, oldest first and a
// minute apart, as GET /admin/events renders the rows: the story of one
// connector over twenty minutes. Each detail is as the daemon builds it,
// its keys in the order the daemon writes them. Tool events name their
// definition hash, and a change the one it replaced. Between them the rows
// carry a tool change that keeps its class and one that changes it, a
// client token of each of the three kinds, a credential revoked with a
// grant to name and one without, and a connector change on each side of
// its url.
func sampleEvents() []admin.Event {
	at := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	minute := func(i int) time.Time { return at.Add(time.Duration(i) * time.Minute) }

	// The definition the added tool got, and the one a change left it
	// with.
	var (
		first  = hexHash("0f9e8d7c6b5a")
		second = hexHash("a1b2c3d4e5f6")
	)

	const (
		nightly = `{"kind":"scoped","connectors":["linear","slack"],"created":"2026-11-08T09:04:11.482Z"}`
		grok    = `{"kind":"remote","connectors":["slack"],"created":"2026-11-08T09:05:11.001Z"}`
		chatgpt = `{"kind":"grant","connectors":["linear"],"created":"2026-11-08T09:12:11.5Z"}`
	)

	return []admin.Event{
		{ID: eventID(1), At: minute(0), Kind: store.EventConnectorAdded, Connector: "linear", Subject: "linear"},
		{ID: eventID(2), At: minute(1), Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"authorization_code"}`)},
		{ID: eventID(3), At: minute(2), Kind: store.EventToolAdded, Connector: "linear", Subject: "create_issue", DefinitionHash: first, Detail: json.RawMessage(`{"class":"write"}`)},
		{ID: eventID(4), At: minute(3), Kind: store.EventSecretSet, Subject: "LINEAR_API_KEY"},
		{ID: eventID(5), At: minute(4), Kind: store.EventTokenCreated, Subject: "nightly-triage", Detail: json.RawMessage(nightly)},
		{ID: eventID(6), At: minute(5), Kind: store.EventTokenCreated, Subject: "grok-bot", Detail: json.RawMessage(grok)},
		{ID: eventID(7), At: minute(6), Kind: store.EventApprovalGranted, Connector: "slack", Subject: "a3f2c9",
			Detail: json.RawMessage(`{"created":"2026-11-08T09:06:11.482113207Z","tool":"post_message","client_token":"nightly-triage@1763000000000","argument_fingerprint":"` + hexHash("b1b1b1b1b1b1") + `"}`)},
		{ID: eventID(8), At: minute(7), Kind: store.EventApprovalDenied, Connector: "slack", Subject: "b4e1d8",
			Detail: json.RawMessage(`{"created":"2026-11-08T09:07:11.482113207Z","tool":"post_message","client_token":"grok-bot@1763000000001","argument_fingerprint":"` + hexHash("c3c3c3c3c3c3") + `"}`)},
		{ID: eventID(9), At: minute(8), Kind: store.EventToolChanged, Connector: "linear", Subject: "create_issue",
			DefinitionHash: second, PreviousDefinitionHash: first,
			Detail: json.RawMessage(`{"class":"write","previous_class":"write","changed":["description","input_schema"]}`)},
		{ID: eventID(10), At: minute(9), Kind: store.EventToolChanged, Connector: "linear", Subject: "delete_issue",
			DefinitionHash: hexHash("6d6d6d6d6d6d"), PreviousDefinitionHash: hexHash("5c5c5c5c5c5c"),
			Detail: json.RawMessage(`{"class":"read","previous_class":"destructive","changed":["annotations"]}`)},
		{ID: eventID(11), At: minute(10), Kind: store.EventConnectorChanged, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"url_changed":true}`)},
		{ID: eventID(12), At: minute(11), Kind: store.EventConnectorChanged, Connector: "slack", Subject: "slack", Detail: json.RawMessage(`{"url_changed":false}`)},
		{ID: eventID(13), At: minute(12), Kind: store.EventTokenCreated, Subject: "chatgpt", Detail: json.RawMessage(chatgpt)},
		{ID: eventID(14), At: minute(13), Kind: store.EventCredentialRevoked, Connector: "github", Subject: "github", Detail: json.RawMessage(`{"grant":"jwt_bearer"}`)},
		{ID: eventID(15), At: minute(14), Kind: store.EventCredentialRevoked, Connector: "linear", Subject: "linear"},
		{ID: eventID(16), At: minute(15), Kind: store.EventSecretDeleted, Subject: "LINEAR_API_KEY"},
		{ID: eventID(17), At: minute(16), Kind: store.EventTokenRevoked, Subject: "nightly-triage", Detail: json.RawMessage(nightly)},
		{ID: eventID(18), At: minute(17), Kind: store.EventTokenRevoked, Subject: "chatgpt", Detail: json.RawMessage(chatgpt)},
		{ID: eventID(19), At: minute(18), Kind: store.EventToolRemoved, Connector: "linear", Subject: "create_issue", DefinitionHash: second, Detail: json.RawMessage(`{"class":"write"}`)},
		{ID: eventID(20), At: minute(19), Kind: store.EventConnectorRemoved, Connector: "linear", Subject: "linear"},
	}
}

// eventRetentionOn is the event log's retention as the daemon reports it,
// 90 days, the default.
const eventRetentionOn = "2160h0m0s"

// sampleLog is sampleEvents as GET /admin/events lists them: newest first,
// kept for the default retention.
func sampleLog() admin.Events {
	events := sampleEvents()
	slices.Reverse(events)

	return admin.Events{Retention: eventRetentionOn, Events: events}
}

// offLog is a log that was turned off after three events were recorded:
// they are still listed, since nothing is pruned while it is off (ADR
// 0027). The three are the last of the story.
func offLog() admin.Events {
	return admin.Events{Retention: "0s", Events: sampleLog().Events[:3]}
}

// auditStore is fakeStore with the audit trail's reads, which fakeStore
// leaves empty (ADR 0027): it holds the events of a sample as the store
// holds them, records the filter of the last listing, and holds versions
// of the definition history, by user, connector, and definition hash.
// Everything else is the embedded fake's, so calls, secrets, and syncs
// read as in every other test. The real filtering is the store's, tested
// there: ListEvents returns the events as they are, newest first as
// given, up to the filter's limit.
type auditStore struct {
	*fakeStore

	mu sync.Mutex
	// events are as the store holds them, newest first.
	events []store.Event
	// versions are the definition history, by versionKey.
	versions map[string]store.ToolVersion
	// filter is the last ListEvents filter, and listings how many ran.
	filter   store.EventFilter
	listings int
}

// ListEvents returns the fake's events as they are, up to f.Limit.
func (s *auditStore) ListEvents(_ context.Context, f store.EventFilter) ([]store.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.filter, s.listings = f, s.listings+1

	return s.events[:min(len(s.events), f.Limit)], nil
}

// GetToolVersion returns the version kept under the user's connector and
// definition hash; one the history doesn't hold is store.ErrNotFound, as
// the store answers.
func (s *auditStore) GetToolVersion(_ context.Context, userID, connector string, definitionHash []byte) (store.ToolVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	v, ok := s.versions[versionKey(userID, connector, definitionHash)]

	if !ok {
		return store.ToolVersion{}, store.ErrNotFound
	}

	return v, nil
}

// versionKey is what a version of the definition history is kept under:
// its user, connector, and definition hash.
func versionKey(userID, connector string, definitionHash []byte) string {
	return userID + "/" + connector + "/" + hex.EncodeToString(definitionHash)
}

// lastEventFilter returns the filter of the last ListEvents.
func (s *auditStore) lastEventFilter() store.EventFilter {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.filter
}

// eventListings is how many times ListEvents ran.
func (s *auditStore) eventListings() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.listings
}

// storedEvents is events, as GET /admin/events renders rows, back as the
// store holds them for the fake store: bytes for the hex the daemon
// sends, and text for the detail, kept as given. The events are the test
// daemon's user's.
func storedEvents(t *testing.T, events ...admin.Event) []store.Event {
	t.Helper()

	out := make([]store.Event, 0, len(events))

	for _, e := range events {
		fromHex := func(s string) []byte {
			t.Helper()

			b, err := hex.DecodeString(s)

			if err != nil {
				t.Fatalf("sample %s: %q is not hex: %v", e.ID, s, err)
			}

			return b
		}

		out = append(out, store.Event{
			ID: e.ID, UserID: "local", At: e.At, Kind: e.Kind, Connector: e.Connector, Subject: e.Subject,
			DefinitionHash:         fromHex(e.DefinitionHash),
			PreviousDefinitionHash: fromHex(e.PreviousDefinitionHash),
			Detail:                 string(e.Detail),
		})
	}

	return out
}

// eventsDaemon serves the admin API over st, with the event log's
// retention, and writes the test host's config and token for it.
func eventsDaemon(t *testing.T, st admin.Store, retention time.Duration) Host {
	t.Helper()

	host, root := testHost(t)

	writeStatusHost(t, root, serveAdminAPI(t, admin.Options{
		Upstreams:      &fakeUpstreams{},
		Store:          st,
		UserID:         "local",
		Config:         func() admin.ConfigState { return admin.ConfigState{} },
		EventRetention: func() time.Duration { return retention },
		Logger:         zerolog.New(zerolog.NewTestWriter(t)),
	}))

	return host
}

// logDaemon serves the admin API over a log, its rows as the store holds
// them and its retention as the daemon reports it. It returns the store,
// for what the daemon asked of it.
func logDaemon(t *testing.T, log admin.Events) (*auditStore, Host) {
	t.Helper()

	d, err := time.ParseDuration(log.Retention)

	if err != nil {
		t.Fatalf("sample retention %q: %v", log.Retention, err)
	}

	st := &auditStore{fakeStore: &fakeStore{}, events: storedEvents(t, log.Events...)}

	return st, eventsDaemon(t, st, d)
}

// TestEventsOutputMatchesGolden pins how the event log renders: the table
// with every kind in it, as JSON, an empty log, and a log that is off,
// empty and with the rows recorded before it was turned off. The
// renderers get the samples directly; TestEventsCommandPrintsTheGoldens
// runs the command against the admin API over the same rows and must
// print the same.
func TestEventsOutputMatchesGolden(t *testing.T) {
	for _, tt := range []struct {
		name   string
		write  func(io.Writer) error
		golden string
	}{
		{"table", func(w io.Writer) error { return writeEventsTable(w, sampleLog()) }, "events.golden"},
		{"json", func(w io.Writer) error { return writeJSON(w, sampleLog()) }, "events.json.golden"},
		{"empty", func(w io.Writer) error { return writeEventsTable(w, admin.Events{Retention: eventRetentionOn}) }, "events.empty.golden"},
		{"off", func(w io.Writer) error { return writeEventsTable(w, admin.Events{Retention: "0s"}) }, "events.off.golden"},
		{"off, with rows", func(w io.Writer) error { return writeEventsTable(w, offLog()) }, "events.off.rows.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer

			if err := tt.write(&stdout); err != nil {
				t.Fatal(err)
			}

			if diff := cmp.Diff(golden(t, tt.golden), stdout.String()); diff != "" {
				t.Errorf("output differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

// TestEventsCommandPrintsTheGoldens runs `events` against the admin API
// over the sample logs: what the daemon makes of a stored event, rendered,
// is the goldens.
func TestEventsCommandPrintsTheGoldens(t *testing.T) {
	for _, tt := range []struct {
		name   string
		log    admin.Events
		args   []string
		golden string
	}{
		{"events", sampleLog(), nil, "events.golden"},
		{"events --json", sampleLog(), []string{"--json"}, "events.json.golden"},
		{"an empty log", admin.Events{Retention: eventRetentionOn}, nil, "events.empty.golden"},
		{"an empty log that is off", admin.Events{Retention: "0s"}, nil, "events.off.golden"},
		{"a log that is off, with rows", offLog(), nil, "events.off.rows.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, host := logDaemon(t, tt.log)

			stdout, stderr, code := run(t, host, append([]string{"events"}, tt.args...)...)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
			}

			if diff := cmp.Diff(golden(t, tt.golden), stdout); diff != "" {
				t.Errorf("stdout differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

// assertNothingObeyed fails t when out, a command's text output, holds a
// character a terminal would act on rather than show, or one the owner
// could not see: the classes redact.Visible writes as escapes. A line
// feed is left out, since it separates the rows and lines of a table.
func assertNothingObeyed(t *testing.T, out string) {
	t.Helper()

	for _, r := range out {
		if r != '\n' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Bidi_Control,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			t.Errorf("the output holds %q, which a terminal would obey or the owner could not see:\n%s", r, out)

			return
		}
	}
}

// TestEventsTableMakesAnUpstreamsTextVisible: a subject, a connector, and
// the names inside a detail are someone else's text, which the store
// keeps unclipped, so none of it may act on the terminal. Each prints
// through redact.Visible, as the approvals table's cells do: a character
// a terminal would obey or the owner could not see is an escape, and the
// table keeps one line per event, so a name can neither forge a row nor
// hide one.
func TestEventsTableMakesAnUpstreamsTextVisible(t *testing.T) {
	at := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	log := admin.Events{Retention: eventRetentionOn, Events: []admin.Event{
		// A tool an upstream published, under a connector a config
		// named: an escape sequence that would clear the screen, a tab
		// that would split the row into one more cell, a carriage
		// return, and a line break.
		{ID: eventID(1), At: at, Kind: store.EventToolAdded, Connector: "lin\x1b[2J\r\near", Subject: "a\x1b[2J\tb",
			DefinitionHash: hexHash("0f9e8d7c6b5a"), Detail: json.RawMessage(`{"class":"write"}`)},
		// An approval's tool and token instance, and a token's
		// connectors, are names inside a detail. Inside JSON they can
		// only arrive escaped, as JSON requires; the daemon hands the
		// detail over as it stored it.
		{ID: eventID(2), At: at.Add(time.Minute), Kind: store.EventApprovalGranted, Connector: "slack", Subject: "a3f2\u202ec9",
			Detail: json.RawMessage(`{"created":"2026-11-08T09:01:00Z","tool":"post\n\u001b[31mmessage","client_token":"grok-bot\u200b@1763000000000",` +
				`"argument_fingerprint":"` + hexHash("b1b1b1b1b1b1") + `"}`)},
		{ID: eventID(3), At: at.Add(2 * time.Minute), Kind: store.EventTokenCreated, Subject: "nightly\u202Etriage",
			Detail: json.RawMessage(`{"kind":"scoped","connectors":["lin\tear","sl\u0007ack"],"created":"2026-11-08T09:02:00Z"}`)},
		// A bidi override that would reorder the row, and a run of
		// spaces that would push what follows out of view.
		{ID: eventID(4), At: at.Add(3 * time.Minute), Kind: store.EventSecretSet, Subject: "LINEAR\u202E_API_KEY      owner"},
	}}
	_, host := logDaemon(t, log)

	stdout, stderr, code := run(t, host, "events")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	// The header and one line per event: a line break in a name forges
	// no row.
	if lines := strings.Count(stdout, "\n"); lines != 1+len(log.Events) {
		t.Errorf("the table has %d lines, want the header and %d rows:\n%s", lines, len(log.Events), stdout)
	}

	assertNothingObeyed(t, stdout)

	for _, want := range []string{
		// The connector and the subject.
		`lin\u001B[2J\u000D\u000Aear`, `a\u001B[2J\u0009b`,
		// The names inside the details.
		`tool slack.post\u000A\u001B[31mmessage`, `token grok-bot\u200B@1763000000000`,
		`connectors lin\u0009ear, sl\u0007ack`,
		`a3f2\u202Ec9`, `nightly\u202Etriage`,
		`LINEAR\u202E_API_KEY  \u0020\u0020\u0020\u0020owner`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the output lacks %q:\n%s", want, stdout)
		}
	}
}

// TestEventsSendsItsFlagsAsTheQuery: each flag reaches the daemon as the
// query's filter. With none, the whole log is asked for, fifty rows of
// it, where `calls` looks back a day.
func TestEventsSendsItsFlagsAsTheQuery(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want store.EventFilter
		// since is how far back Since must be, or 0 for no bound.
		since time.Duration
	}{
		{"defaults", nil, store.EventFilter{Limit: 50}, 0},
		{"every flag", []string{"--connector", "linear", "--connector", "slack", "--kind", "tool_added", "--kind", "tool_changed",
			"--since", "2h", "--limit", "7"},
			store.EventFilter{
				Connectors: []string{"linear", "slack"}, Kinds: []store.EventKind{store.EventToolAdded, store.EventToolChanged}, Limit: 7,
			}, 2 * time.Hour},
		{"one kind", []string{"--kind", "approval_denied"}, store.EventFilter{Kinds: []store.EventKind{store.EventApprovalDenied}, Limit: 50}, 0},
		{"one connector", []string{"--connector", "slack"}, store.EventFilter{Connectors: []string{"slack"}, Limit: 50}, 0},
		{"the whole log, said", []string{"--since", "0"}, store.EventFilter{Limit: 50}, 0},
		{"days", []string{"--since", "7d"}, store.EventFilter{Limit: 50}, 7 * 24 * time.Hour},
		{"days and hours", []string{"--since=1d12h"}, store.EventFilter{Limit: 50}, 36 * time.Hour},
		{"minutes", []string{"--since", "90m"}, store.EventFilter{Limit: 50}, 90 * time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, host := logDaemon(t, sampleLog())
			var stdout, stderr bytes.Buffer
			before := time.Now()

			if code := RunWith(append([]string{"events"}, tt.args...), &stdout, &stderr, host); code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
			}

			if st.eventListings() != 1 {
				t.Errorf("ListEvents ran %d times, want once", st.eventListings())
			}

			got := st.lastEventFilter()
			gotSince := got.Since
			got.Since = time.Time{}
			want := tt.want
			want.UserID = "local"

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("filter (-want +got):\n%s", diff)
			}

			if tt.since == 0 {
				if !gotSince.IsZero() {
					t.Errorf("Since = %v, want no bound", gotSince)
				}

				return
			}

			if lo, hi := before.Add(-tt.since-time.Second), time.Now().Add(-tt.since); gotSince.Before(lo) || gotSince.After(hi) {
				t.Errorf("Since = %v, want %v before now", gotSince, tt.since)
			}
		})
	}
}

// TestEventsAcceptsEveryKind: each kind of the closed set passes --kind
// and reaches the daemon as itself.
func TestEventsAcceptsEveryKind(t *testing.T) {
	for _, kind := range store.EventKinds() {
		t.Run(string(kind), func(t *testing.T) {
			st, host := logDaemon(t, sampleLog())
			stdout, stderr, code := run(t, host, "events", "--kind", string(kind))

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
			}

			if diff := cmp.Diff([]store.EventKind{kind}, st.lastEventFilter().Kinds); diff != "" {
				t.Errorf("the daemon was asked for the kinds (-want +got):\n%s", diff)
			}

			if !strings.Contains(stdout, kindWords(kind)) {
				t.Errorf("stdout lacks the kind in words, %q:\n%s", kindWords(kind), stdout)
			}
		})
	}
}

// TestEventsRefusesAKindThatIsNotOneBeforeAskingTheDaemon: --kind is
// checked against the closed set before anything else, and the error
// names every kind. No daemon is needed to see the refusal, and a daemon
// that is there is not asked.
func TestEventsRefusesAKindThatIsNotOneBeforeAskingTheDaemon(t *testing.T) {
	const kinds = "tool_added, tool_changed, tool_removed, connector_added, connector_removed, connector_changed, " +
		"token_created, token_revoked, secret_set, secret_deleted, credential_stored, credential_revoked, " +
		"approval_granted, approval_denied"

	for _, tt := range []struct {
		name string
		args []string
		bad  string
	}{
		{"an unknown kind", []string{"--kind", "nope"}, "nope"},
		{"an unknown kind beside a real one", []string{"--kind", "tool_added", "--kind", "tool_renamed"}, "tool_renamed"},
		{"a kind in another case", []string{"--kind", "Tool_Added"}, "Tool_Added"},
		{"an empty kind", []string{"--kind="}, ""},
	} {
		t.Run(tt.name+" with no daemon", func(t *testing.T) {
			// No daemon: the flag's error must come first, or the
			// command would fail on the daemon instead.
			host, _ := testHost(t)

			stdout, stderr, code := run(t, host, append([]string{"events"}, tt.args...)...)

			if want := "Error: invalid --kind \"" + tt.bad + "\": want one of " + kinds + "\n"; code == 0 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want a failure that prints only %q", code, stdout, stderr, want)
			}
		})

		t.Run(tt.name+" with a daemon", func(t *testing.T) {
			st, host := logDaemon(t, sampleLog())
			stdout, stderr, code := run(t, host, append([]string{"events"}, tt.args...)...)

			if code == 0 || stdout != "" {
				t.Errorf("exit %d, stdout %q, stderr %q; want a failure that prints nothing", code, stdout, stderr)
			}

			if st.eventListings() != 0 {
				t.Errorf("the daemon was asked %d times despite an unknown --kind; want never", st.eventListings())
			}
		})
	}
}

// TestEventsRefusesBadFlagsBeforeAskingTheDaemon: --limit and --since are
// checked as `calls` checks them, before the daemon is asked.
func TestEventsRefusesBadFlagsBeforeAskingTheDaemon(t *testing.T) {
	// No daemon: a flag error must come first.
	host, _ := testHost(t)

	for _, args := range [][]string{
		{"--limit", "0"},
		{"--limit", "1001"},
		{"--limit", "many"},
		{"--since", "-1h"},
		{"--since", "-1d"},
		{"--since", "garbage"},
		{"--since", "7days"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			if code := RunWith(append([]string{"events"}, args...), &stdout, &stderr, host); code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}

			if !strings.Contains(stderr.String(), args[0]) {
				t.Errorf("stderr = %q, want it to name %s", stderr.String(), args[0])
			}
		})
	}
}

// TestEventsTakesNoArgument: the flags narrow the rows, and a bare word
// is not one.
func TestEventsTakesNoArgument(t *testing.T) {
	_, host := logDaemon(t, sampleLog())

	for _, args := range [][]string{{"events", "nope"}, {"events", "7d"}, {"events", "list"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, _, code := run(t, host, args...)

			if code == 0 || stdout != "" {
				t.Errorf("exit %d, stdout %q; want a usage failure that prints nothing", code, stdout)
			}
		})
	}
}

// TestEventsPrintsTheSameWhateverOrderTheDetailKeysArriveIn: a detail is
// decoded, never matched as text. Postgres keeps a JSON object's keys in
// an order of its own and spaces its tokens, so the daemon can hand the
// same event over as another text than the daemon wrote; the table
// prints the same words either way.
func TestEventsPrintsTheSameWhateverOrderTheDetailKeysArriveIn(t *testing.T) {
	written := storedEvents(t, sampleLog().Events...)
	reordered := slices.Clone(written)

	for i := range reordered {
		reordered[i].Detail = lastKeyFirst(t, written[i].Detail)
	}

	// The first change in the sample has three keys, the most a tool
	// detail has, so the two texts must differ there.
	const change = 9

	if reordered[change].Detail == written[change].Detail || !strings.HasPrefix(reordered[change].Detail, "{ ") {
		t.Fatalf("the reordered detail is no other text than the stored one: %q", reordered[change].Detail)
	}

	on := 2160 * time.Hour
	asWritten := &auditStore{fakeStore: &fakeStore{}, events: written}
	other := &auditStore{fakeStore: &fakeStore{}, events: reordered}

	stdoutWritten, stderr, code := run(t, eventsDaemon(t, asWritten, on), "events")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	stdoutReordered, stderr, code := run(t, eventsDaemon(t, other, on), "events")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	if diff := cmp.Diff(stdoutWritten, stdoutReordered); diff != "" {
		t.Errorf("the table over the reordered details differs (-as written +reordered):\n%s", diff)
	}

	if diff := cmp.Diff(golden(t, "events.golden"), stdoutReordered); diff != "" {
		t.Errorf("stdout over the reordered details differs from testdata/events.golden (-want +got):\n%s", diff)
	}
}

// lastKeyFirst is detail, a stored JSON object, as a store that keeps
// keys in an order of its own hands it back: the keys last to first, and
// a space after each comma and colon, as Postgres prints a jsonb value. A
// row with no detail keeps none.
func lastKeyFirst(t *testing.T, detail string) string {
	t.Helper()

	if detail == "" {
		return ""
	}

	var object map[string]json.RawMessage

	if err := json.Unmarshal([]byte(detail), &object); err != nil {
		t.Fatalf("sample detail %q is not a JSON object: %v", detail, err)
	}

	keys := slices.Sorted(maps.Keys(object))
	slices.Reverse(keys)

	var b strings.Builder
	b.WriteString("{ ")

	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}

		key, _ := json.Marshal(k)

		b.Write(key)
		b.WriteString(": ")
		b.Write(object[k])
	}

	b.WriteString(" }")

	return b.String()
}

// TestEventDetailWords is the DETAIL cell's decision table, tested
// directly (CODING_STANDARDS.md, Tests): eventDetail is an unexported
// pure function, an event in and its words out, and the table is the
// clearest spec of what each kind says and of what is left out when the
// row or its detail lacks it. TestEventsOutputMatchesGolden and
// TestEventsCommandPrintsTheGoldens cover it through the command.
func TestEventDetailWords(t *testing.T) {
	// A definition the history held, the one a change left, and an
	// argument fingerprint.
	var (
		was = hexHash("0f9e8d7c6b5a")
		now = hexHash("a1b2c3d4e5f6")
		fp  = hexHash("b1b1b1b1b1b1")
	)

	for _, tt := range []struct {
		name  string
		event admin.Event
		want  string
	}{
		// Tools: the class, the class a change replaced when it
		// differs, the fields that changed, and the hashes.
		{"an addition", admin.Event{Kind: store.EventToolAdded, DefinitionHash: now, Detail: json.RawMessage(`{"class":"write"}`)},
			"write; definition a1b2c3d4e5f6"},
		{"an addition with no detail", admin.Event{Kind: store.EventToolAdded, DefinitionHash: now},
			"definition a1b2c3d4e5f6"},
		{"a removal", admin.Event{Kind: store.EventToolRemoved, DefinitionHash: was, Detail: json.RawMessage(`{"class":"read"}`)},
			"read; definition 0f9e8d7c6b5a"},
		{"a change that keeps its class", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was,
			Detail: json.RawMessage(`{"class":"write","previous_class":"write","changed":["title"]}`)},
			"write; title changed; definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change of class", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was,
			Detail: json.RawMessage(`{"class":"destructive","previous_class":"read","changed":["annotations"]}`)},
			"destructive, was read; annotations changed; definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change whose replaced definition the history never held", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was,
			Detail: json.RawMessage(`{"class":"read","previous_class":"","changed":["description","input_schema"]}`)},
			"read; description and input_schema changed; definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change in every field", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was,
			Detail: json.RawMessage(`{"class":"write","previous_class":"write","changed":["title","description","input_schema","required","annotations","output_schema","other"]}`)},
			"write; title, description, input_schema, required, annotations, output_schema, and other changed; definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change that names no field", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was,
			Detail: json.RawMessage(`{"class":"write","previous_class":"write","changed":[]}`)},
			"write; definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change with no detail", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was},
			"definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a change with no previous hash", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, Detail: json.RawMessage(`{"class":"write"}`)},
			"write; definition a1b2c3d4e5f6"},
		{"a change with no new hash", admin.Event{Kind: store.EventToolChanged, PreviousDefinitionHash: was, Detail: json.RawMessage(`{"class":"write"}`)},
			"write; definition 0f9e8d7c6b5a"},
		{"a tool event with no hash and no detail", admin.Event{Kind: store.EventToolRemoved}, ""},
		{"a detail that does not decode", admin.Event{Kind: store.EventToolChanged, DefinitionHash: now, PreviousDefinitionHash: was, Detail: json.RawMessage(`{"class":1}`)},
			"definition 0f9e8d7c6b5a → a1b2c3d4e5f6"},
		{"a short hash", admin.Event{Kind: store.EventToolAdded, DefinitionHash: "abc123", Detail: json.RawMessage(`{"class":"read"}`)},
			"read; definition abc123"},

		// Connectors: whether the url changed.
		{"a connector added", admin.Event{Kind: store.EventConnectorAdded, Connector: "linear", Subject: "linear"}, ""},
		{"a connector removed", admin.Event{Kind: store.EventConnectorRemoved, Connector: "linear", Subject: "linear"}, ""},
		{"a url change", admin.Event{Kind: store.EventConnectorChanged, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"url_changed":true}`)},
			"url changed"},
		{"a change of other settings", admin.Event{Kind: store.EventConnectorChanged, Connector: "slack", Subject: "slack", Detail: json.RawMessage(`{"url_changed":false}`)},
			"url unchanged"},
		{"a connector change with no detail", admin.Event{Kind: store.EventConnectorChanged, Connector: "slack", Subject: "slack"}, ""},
		{"a connector change that does not decode", admin.Event{Kind: store.EventConnectorChanged, Connector: "slack", Subject: "slack", Detail: json.RawMessage(`{"url_changed":"yes"}`)},
			""},

		// Tokens and grants: the kind, the connectors, and when created.
		{"a scoped client token", admin.Event{Kind: store.EventTokenCreated, Subject: "nightly-triage",
			Detail: json.RawMessage(`{"kind":"scoped","connectors":["linear","slack"],"created":"2026-11-08T09:04:11.482Z"}`)},
			"scoped; connectors linear, slack; created 2026-11-08T09:04:11.482Z"},
		{"a remote client token", admin.Event{Kind: store.EventTokenRevoked, Subject: "grok-bot",
			Detail: json.RawMessage(`{"kind":"remote","connectors":["slack"],"created":"2026-11-08T09:05:11.001Z"}`)},
			"remote; connectors slack; created 2026-11-08T09:05:11.001Z"},
		{"an OAuth grant", admin.Event{Kind: store.EventTokenCreated, Subject: "chatgpt",
			Detail: json.RawMessage(`{"kind":"grant","connectors":["linear"],"created":"2026-11-08T09:12:11.5Z"}`)},
			"grant; connectors linear; created 2026-11-08T09:12:11.5Z"},
		{"a token that allows no connector", admin.Event{Kind: store.EventTokenCreated, Subject: "empty",
			Detail: json.RawMessage(`{"kind":"scoped","connectors":[],"created":"2026-11-08T09:04:11.482Z"}`)},
			"scoped; no connectors; created 2026-11-08T09:04:11.482Z"},
		{"a token whose creation was not recorded", admin.Event{Kind: store.EventTokenCreated, Subject: "nightly-triage",
			Detail: json.RawMessage(`{"kind":"scoped","connectors":["linear"]}`)},
			"scoped; connectors linear"},
		{"a token event with no detail", admin.Event{Kind: store.EventTokenRevoked, Subject: "nightly-triage"}, ""},
		{"a token event that does not decode", admin.Event{Kind: store.EventTokenRevoked, Subject: "nightly-triage", Detail: json.RawMessage(`{"kind":1}`)},
			""},

		// Secrets: never a value, and nothing else to say.
		{"a secret set", admin.Event{Kind: store.EventSecretSet, Subject: "LINEAR_API_KEY"}, ""},
		{"a secret deleted", admin.Event{Kind: store.EventSecretDeleted, Subject: "LINEAR_API_KEY"}, ""},
		{"a secret event with a detail anyway", admin.Event{Kind: store.EventSecretSet, Subject: "LINEAR_API_KEY", Detail: json.RawMessage(`{"value":"never"}`)}, ""},

		// Credentials: the grant, when the row names one.
		{"an authorization code", admin.Event{Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"authorization_code"}`)},
			"grant authorization_code"},
		{"a device code", admin.Event{Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{"grant":"device_code"}`)},
			"grant device_code"},
		{"client credentials", admin.Event{Kind: store.EventCredentialRevoked, Connector: "reports", Subject: "reports", Detail: json.RawMessage(`{"grant":"client_credentials"}`)},
			"grant client_credentials"},
		{"a JWT bearer", admin.Event{Kind: store.EventCredentialRevoked, Connector: "github", Subject: "github", Detail: json.RawMessage(`{"grant":"jwt_bearer"}`)},
			"grant jwt_bearer"},
		{"a stored credential revoked, which keeps no grant", admin.Event{Kind: store.EventCredentialRevoked, Connector: "linear", Subject: "linear"}, ""},
		{"a credential stored with no detail", admin.Event{Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear"}, ""},
		{"a credential event whose detail names no grant", admin.Event{Kind: store.EventCredentialStored, Connector: "linear", Subject: "linear", Detail: json.RawMessage(`{}`)},
			""},

		// Approvals: the tool, the token instance, and the fingerprint.
		{"an approval granted", admin.Event{Kind: store.EventApprovalGranted, Connector: "slack", Subject: "a3f2c9",
			Detail: json.RawMessage(`{"created":"2026-11-08T09:06:11.482113207Z","tool":"post_message","client_token":"nightly-triage@1763000000000","argument_fingerprint":"` + fp + `"}`)},
			"tool slack.post_message; token nightly-triage@1763000000000; argument fingerprint b1b1b1b1b1b1"},
		{"an approval denied", admin.Event{Kind: store.EventApprovalDenied, Connector: "slack", Subject: "b4e1d8",
			Detail: json.RawMessage(`{"created":"2026-11-08T09:07:11.482113207Z","tool":"post_message","client_token":"grok-bot@1763000000001","argument_fingerprint":"` + fp + `"}`)},
			"tool slack.post_message; token grok-bot@1763000000001; argument fingerprint b1b1b1b1b1b1"},
		{"an approval about the tool of no connector", admin.Event{Kind: store.EventApprovalGranted, Subject: "a3f2c9",
			Detail: json.RawMessage(`{"tool":"post_message","client_token":"nightly-triage@1763000000000","argument_fingerprint":"` + fp + `"}`)},
			"tool post_message; token nightly-triage@1763000000000; argument fingerprint b1b1b1b1b1b1"},
		{"an approval with no detail", admin.Event{Kind: store.EventApprovalDenied, Connector: "slack", Subject: "b4e1d8"}, ""},
		{"an approval that does not decode", admin.Event{Kind: store.EventApprovalDenied, Connector: "slack", Subject: "b4e1d8", Detail: json.RawMessage(`{"tool":[]}`)},
			""},

		// A kind this build does not know, from a daemon newer than it.
		{"a kind this build does not know", admin.Event{Kind: store.EventKind("tool_renamed"), Subject: "create_issue", Detail: json.RawMessage(`{"class":"write"}`)},
			""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := eventDetail(tt.event); got != tt.want {
				t.Errorf("eventDetail(%s) = %q, want %q", tt.event.Kind, got, tt.want)
			}
		})
	}
}

// TestEveryEventKindIsInItsSwitchesAndTheSample: the closed set is
// fourteen kinds, each valid and named in words by its switch, and each
// in the sample with a row, so a golden pins every branch of the detail's
// switch. A kind added to the set has its cases by the compiler's leave;
// it is added to store.EventKinds by hand, and the count here makes that a
// step nobody skips.
func TestEveryEventKindIsInItsSwitchesAndTheSample(t *testing.T) {
	kinds := store.EventKinds()

	if len(kinds) != 14 {
		t.Errorf("store.EventKinds lists %d kinds; the closed set has 14, and one added to it is added here too: %v", len(kinds), kinds)
	}

	sampled := map[store.EventKind]bool{}

	for _, e := range sampleEvents() {
		sampled[e.Kind] = true
	}

	for _, kind := range kinds {
		if !kind.Valid() {
			t.Errorf("store.EventKinds lists %q, which is not an event kind", kind)
		}

		if words := kindWords(kind); words == "" || strings.Contains(words, "_") {
			t.Errorf("kindWords(%q) = %q, want the kind in words", kind, words)
		}

		if !sampled[kind] {
			t.Errorf("no sample event is of kind %q, so no golden pins its detail", kind)
		}
	}

	for kind := range sampled {
		if !slices.Contains(kinds, kind) {
			t.Errorf("a sample event is of kind %q, which store.EventKinds does not list", kind)
		}
	}

	// A kind this build does not know still prints its name, in words,
	// and says nothing of a detail it cannot read.
	if got := kindWords(store.EventKind("tool_renamed")); got != "tool renamed" {
		t.Errorf("kindWords of an unknown kind = %q, want its name in words", got)
	}
}

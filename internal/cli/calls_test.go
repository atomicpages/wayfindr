package cli

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

func millis(n int64) *int64 { return &n }

// ptr is a pointer to n, for the byte counts.
func ptr(n int64) *int64 { return &n }

// callID is a sample call's id, a UUIDv7 as the store mints them, ending in
// n so the rows can be told apart.
func callID(n int) string { return fmt.Sprintf("0193f0c5-6b2e-7000-8000-%012d", n) }

// callSample is the rows of sampleCalls by name, so `calls show` shows the
// rows the listing renders.
type callSample struct {
	repeated, retried, profiled, granted, answer, question, refused, timedOut, unqualified, nameless, legacyOK, mismatch admin.Call
}

// sampleRows is every way a row renders: a call with three matching requests
// and a tool error the agent sent again, a class of each kind, a profile,
// a call that sent no arguments, so with a size of 0, the default and a
// scoped client token with its instance or none, both doors, a two-round
// chain, a pending approval's refusal and the call that spent it,
// ok in milliseconds and seconds, a result in bytes, KiB, and MiB or of no
// known size, no client, a refusal with a Case and error text, a failure
// with only a Kind, names the agent wrote without a connector or at all,
// and rows logged before the audit columns, which have none of them. The
// ids count up with time, as UUIDv7s do.
func sampleRows() callSample {
	at := time.Date(2026, 11, 8, 9, 14, 2, 0, time.UTC)
	fp := func(s string) string { return strings.Repeat(s, 16) }
	hash := func(s string) string { return strings.Repeat(s, 32) }
	const (
		approval        = "a3f2c9"
		approvalCreated = "2026-11-08T09:12:11.482113207Z"
	)

	return callSample{
		repeated: admin.Call{
			ID: callID(12), StartedAt: at, Client: "claude-code", TokenName: "default", TokenInstance: "default", Door: "mcp",
			Connector: "linear", Tool: "create_issue", Class: "write", DefinitionHash: hash("1a"),
			DurationMS: millis(412), Result: store.CallOK, ResultBytes: ptr(312),
			ArgsBytes: ptr(55), ArgsFP: fp("a1"), ResultFP: fp("d1"), Chain: "chain-12", Round: 1, Repeats: 3,
		},
		retried: admin.Call{
			ID: callID(11), StartedAt: at.Add(-22 * time.Second), Client: "claude-code", TokenName: "default", TokenInstance: "default", Door: "mcp",
			Connector: "linear", Tool: "search_issues", Class: "read", DefinitionHash: hash("2a"),
			DurationMS: millis(1234), Result: store.CallToolError, Error: "Unknown filter: state=opne", ResultBytes: ptr(48 * 1024),
			ArgsBytes: ptr(31), ArgsFP: fp("a2"), ResultFP: fp("d2"), Chain: "chain-11", Round: 1, Repeats: 2,
		},
		profiled: admin.Call{
			ID: callID(10), StartedAt: at.Add(-30 * time.Second), Client: "claude-code", TokenName: "default", TokenInstance: "default", Door: "mcp",
			Connector: "linear", Tool: "list_issues", Class: "read", DefinitionHash: hash("3a"), Profile: "work",
			DurationMS: millis(2310), Result: store.CallOK, ResultBytes: ptr(1_258_291),
			ArgsBytes: ptr(0), ArgsFP: fp("a3"), ResultFP: fp("d3"), Chain: "chain-10", Round: 1, Repeats: 1,
		},
		granted: admin.Call{
			ID: callID(9), StartedAt: at.Add(-82 * time.Second), Client: "claude-code", TokenName: "nightly-triage",
			TokenInstance: "nightly-triage@1763000000000", Door: "mcp",
			Connector: "slack", Tool: "post_message", Class: "destructive", DefinitionHash: hash("4a"),
			DurationMS: millis(180), Result: store.CallOK, ResultBytes: ptr(5212),
			ArgsBytes: ptr(89), ArgsFP: fp("b1"), ResultFP: fp("d4"), Chain: "chain-9", Round: 1, Repeats: 1,
			Approval: approval, ApprovalCreated: approvalCreated,
		},
		answer: admin.Call{
			ID: callID(8), StartedAt: at.Add(-92 * time.Second), Client: "wayfindr-cli", TokenName: "default", TokenInstance: "default", Door: "admin",
			Connector: "github", Tool: "create_issue", Class: "write", DefinitionHash: hash("5a"),
			DurationMS: millis(310), Result: store.CallOK, ResultBytes: ptr(40_961),
			ArgsBytes: ptr(71), ArgsFP: fp("c1"), ResultFP: fp("d5"), Chain: "chain-8", Round: 2, Repeats: 1,
		},
		question: admin.Call{
			ID: callID(7), StartedAt: at.Add(-102 * time.Second), Client: "wayfindr-cli", TokenName: "default", TokenInstance: "default", Door: "admin",
			Connector: "github", Tool: "create_issue", Class: "write", DefinitionHash: hash("5a"),
			DurationMS: millis(95), Result: store.CallInputRequired,
			ArgsBytes: ptr(71), ArgsFP: fp("c1"), Chain: "chain-8", Round: 1, Repeats: 1,
		},
		refused: admin.Call{
			ID: callID(6), StartedAt: at.Add(-111 * time.Second), Client: "claude-code", TokenName: "nightly-triage",
			TokenInstance: "nightly-triage@1763000000000", Door: "mcp",
			Connector: "slack", Tool: "post_message", Result: store.CallRejected, Kind: "approval", Case: "pending",
			Error: "Approve a3f2c9 in the console, or with wayfindr approvals approve a3f2c9.",
			Class: "destructive", DefinitionHash: hash("4a"),
			ArgsBytes: ptr(89), ArgsFP: fp("b1"), Chain: "chain-6", Round: 1,
			Approval: approval, ApprovalCreated: approvalCreated,
		},
		timedOut: admin.Call{
			ID: callID(5), StartedAt: at.Add(-19 * time.Minute), Client: "cursor", TokenName: "nightly-triage",
			TokenInstance: "nightly-triage@1763000000000", Door: "mcp",
			Connector: "slack", Tool: "post_message", Class: "destructive", DefinitionHash: hash("4a"),
			DurationMS: millis(30_000), Result: store.CallFailed, Kind: "timeout",
			ArgsBytes: ptr(120), ArgsFP: fp("b2"), Chain: "chain-5", Round: 1, Repeats: 1,
		},
		// Logged before the audit columns: none of them, and no chain.
		unqualified: admin.Call{ID: callID(4), StartedAt: at.Add(-20 * time.Minute), Tool: "create_issue", Result: store.CallRejected, Kind: "invalid_name", Case: "unqualified"},
		nameless:    admin.Call{ID: callID(3), StartedAt: at.Add(-21 * time.Minute), Result: store.CallRejected, Kind: "invalid_name", Case: "missing_name"},
		legacyOK: admin.Call{ID: callID(2), StartedAt: at.Add(-22 * time.Minute), Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			DurationMS: millis(412), Result: store.CallOK, ResultBytes: ptr(312)},
		mismatch: admin.Call{ID: callID(1), StartedAt: at.Add(-23 * time.Minute), Connector: "github", Tool: "get_file", Result: store.CallRejected,
			Kind: "invalid_arguments", Case: "schema_mismatch", Error: "The arguments do not match github.get_file's inputSchema. To fix: Fix the arguments and call again."},
	}
}

// sampleCalls is sampleRows as GET /admin/calls lists them, newest first.
func sampleCalls() admin.Calls {
	r := sampleRows()

	return admin.Calls{Retention: "720h0m0s", Calls: []admin.Call{
		r.repeated, r.retried, r.profiled, r.granted, r.answer, r.question, r.refused, r.timedOut,
		r.unqualified, r.nameless, r.legacyOK, r.mismatch,
	}}
}

// repeatedCalls is what `calls --repeats` lists of sampleCalls: the rows
// the daemon counts two or more matching requests for.
func repeatedCalls() admin.Calls {
	r := sampleRows()

	return admin.Calls{Retention: "720h0m0s", Calls: []admin.Call{r.repeated, r.retried}}
}

// shown is c as GET /admin/calls/{id} returns a call: without a count of
// matching requests, which belongs to the listing that made it.
func shown(c admin.Call) admin.Call {
	c.Repeats = 0

	return c
}

// sampleChain is `calls show` of the last round of sampleCalls' chain: the
// round, then both rounds, oldest first. The rows were never captured, so
// the detail says so, as the daemon's would. The row's hash resolves as
// missing, as it does before any version holds it.
func sampleChain() admin.CallDetail {
	r := sampleRows()

	return admin.CallDetail{Call: shown(r.answer), Capture: admin.CaptureOff, Rounds: []admin.Call{shown(r.question), shown(r.answer)},
		Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("5a", 32)}}
}

// sampleRefusal is `calls show` of the call a pending approval held: its
// chain has the one round, which was never dispatched. Its hash reads
// missing, as every recorded hash does here.
func sampleRefusal() admin.CallDetail {
	r := sampleRows()

	return admin.CallDetail{Call: r.refused, Capture: admin.CaptureOff, Rounds: []admin.Call{r.refused},
		Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("4a", 32)}}
}

// sampleLegacyCall is `calls show` of a row logged before chains: it lists
// only itself. The row has no hash, so there is no definition to resolve.
func sampleLegacyCall() admin.CallDetail {
	r := sampleRows()

	return admin.CallDetail{Call: r.legacyOK, Capture: admin.CaptureOff, Rounds: []admin.Call{r.legacyOK},
		Definition: admin.CallDefinition{State: admin.DefinitionNone}}
}

// sampleNoArguments is `calls show` of a call that sent no arguments: its
// size is 0 B, where a row logged before the size was recorded reads -.
func sampleNoArguments() admin.CallDetail {
	r := sampleRows()

	return admin.CallDetail{Call: shown(r.profiled), Capture: admin.CaptureOff, Rounds: []admin.Call{shown(r.profiled)},
		Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("3a", 32)}}
}

// The payloads of the captured samples (sampleCaptures), as the gateway
// sealed them (ADR 0026): the arguments as the agent wrote them, and a
// result as the gateway encodes it for the agent, compact, with < and >
// escaped. A whole payload is as long as its row's size says; a cut one is
// a stand-in for the prefix the cap kept, which runs to capture_max_bytes.
const (
	// capturedArguments is what the call with three matching requests sent,
	// 55 B, as a client that escapes what isn't ASCII wrote it: its keys
	// out of order, and a zero-width space inside the title.
	capturedArguments = `{"title":"Write the release\u200b notes","team":"Docs"}`

	// capturedResult is that call's result, 312 B.
	capturedResult = `{"content":[{"type":"text","text":"Created ENG-482: Write the release notes\nhttps://linear.app/atomicpages/issue/ENG-482\n\nIt sits in cycle \u003c2026-12-21 → 2027-01-03\u003e, assigned to you, with the label docs. The description carries the checklist: draft the notes, review them with @marc, and ship."}]}`

	// questionArguments is what the call that asked the client for input
	// sent, 71 B: the same arguments its answer sent.
	questionArguments = `{"owner":"atomicpages","repo":"wayfindr","title":"Show captured calls"}`

	// noArgumentsResult is the start of a result of 1.2 MiB, as far as the
	// cap kept it: cut in the middle of an id, after characters that take
	// more than one byte.
	noArgumentsResult = `{"content":[{"type":"text","text":"## Your issues\n\n- [ENG-482] Write the release notes — In Progress\n- [ENG-481] Review the résumé — Todo\n- [ENG-4`

	// cutArguments is the start of arguments of 71,204 B, as the agent wrote
	// them, across lines, as far as the cap kept it. The cap fell right
	// after a line break, so the prefix ends in one: Visible keeps it, as
	// \u000A, where VisibleArguments would trim it away before reading the
	// text as JSON, which a cut payload must never be.
	cutArguments = `{
  "repo": "atomicpages/wayfindr",
  "title": "Calls show prints captured payloads",
  "body": "# What\n\nWith capture on for a tool's class, ` + "`wayfindr calls show`" + ` prints the call's arguments and result.",
`

	// cutResult is that call's result, of 201,327 B, as far as the cap kept
	// it: cut in the middle of a word. The upstream's text holds a bidi
	// override, which only Visible can show, and characters that take more
	// than one byte.
	cutResult = `{"content":[{"type":"text","text":"Created atomicpages/wayfindr#413: Calls show prints captured payloads\n\nWith capture on for a tool’s class, ` + "`wayfindr calls show`" + ` prints what the call sent and what came back.\n\nApprove` + "\u202E" + `it? https://github.com/atomicpages/wayfindr/pull/413\n\nChanged: internal/cli/calls.go, internal/cli/calls_test.go, docs/reference/cli.md, and the gold`
)

// captureSample is `calls show` of captured calls, by name, as GET
// /admin/calls/{id} answers them.
type captureSample struct {
	captured, cut, noArguments, noResult, expired admin.CallDetail
}

// sampleCaptures is every state a capture reads as, over sampleRows' calls
// with capture on for their classes (ADR 0026), and one row of its own.
// captured kept a whole arguments and result. cut kept a prefix of each,
// where the cap fell. noArguments sent none, and its result was too big to
// keep whole. noResult asked the client for input, so no result came back,
// though its chain's answer got one: only the requested row opens. expired
// kept both until the prune cleared them, which its row still says. The
// listing carries no payload, so the one row that is in no listing is only
// here.
func sampleCaptures() captureSample {
	r := sampleRows()

	long := admin.Call{
		ID: callID(13), StartedAt: r.repeated.StartedAt.Add(10 * time.Second), Client: "claude-code", TokenName: "default", TokenInstance: "default", Door: "mcp",
		Connector: "github", Tool: "create_issue", Class: "write", DefinitionHash: strings.Repeat("6a", 32),
		DurationMS: millis(2900), Result: store.CallOK, ResultBytes: ptr(201_327),
		ArgsBytes: ptr(71_204), ArgsFP: strings.Repeat("e1", 16), ResultFP: strings.Repeat("d6", 16), Chain: "chain-13", Round: 1,
	}

	return captureSample{
		captured: admin.CallDetail{Call: shown(r.repeated), Capture: admin.CaptureOn,
			Payload: &admin.Payload{Arguments: capturedArguments, Result: capturedResult}, Rounds: []admin.Call{shown(r.repeated)},
			Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("1a", 32)}},
		cut: admin.CallDetail{Call: long, Capture: admin.CaptureOn, ArgsCut: true, ResultCut: true,
			Payload: &admin.Payload{Arguments: cutArguments, Result: cutResult}, Rounds: []admin.Call{long},
			Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("6a", 32)}},
		noArguments: admin.CallDetail{Call: shown(r.profiled), Capture: admin.CaptureOn, ResultCut: true,
			Payload: &admin.Payload{Result: noArgumentsResult}, Rounds: []admin.Call{shown(r.profiled)},
			Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("3a", 32)}},
		noResult: admin.CallDetail{Call: shown(r.question), Capture: admin.CaptureOn,
			Payload: &admin.Payload{Arguments: questionArguments}, Rounds: []admin.Call{shown(r.question), shown(r.answer)},
			Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("5a", 32)}},
		expired: admin.CallDetail{Call: shown(r.granted), Capture: admin.CaptureExpired, Rounds: []admin.Call{shown(r.granted)},
			Definition: admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: strings.Repeat("4a", 32)}},
	}
}

// The definitions of the history behind sampleDefinitions, as the catalog
// stores one: the JSON the SDK normalised, each object's keys as it keeps
// them. What `calls show` prints is neither text as it is: it decodes the
// definition and sorts the keys, as it prints a captured payload.
const (
	// createIssueCurrent is the definition linear.create_issue had when
	// the call with three matching requests ran, and still has.
	createIssueCurrent = `{"name":"create_issue","title":"Create an issue","description":"Create a new issue in a team.\nChoose the team by its key.","inputSchema":{"type":"object","properties":{"team":{"type":"string","description":"The team's key."},"title":{"type":"string","description":"The issue's title."}},"required":["team","title"]}}`

	// createIssueRetired is the definition github.create_issue had when
	// both rounds of the chain ran, until a later sync stored another.
	createIssueRetired = `{"name":"create_issue","title":"Create an issue","inputSchema":{"type":"object","properties":{"repo":{"description":"The repository"}},"required":["repo"]}}`
)

// hexBytes is s, a sample's hash in hex, as the bytes the store holds it.
func hexBytes(t *testing.T, s string) []byte {
	t.Helper()

	b, err := hex.DecodeString(s)

	if err != nil {
		t.Fatalf("sample hash %q is not hex: %v", s, err)
	}

	return b
}

// definitionSample is `calls show` of a call under each state its
// definition reads as (ADR 0027), by name, with the versions of the
// history the first two resolve to. current is the captured call with
// three matching requests, under the definition the catalog still holds,
// so its lines come before Capture and its payloads. retired is the last
// round of the chain, under a definition a later sync replaced, so the
// call still reads against the one it ran under. missing is a call that
// sent no arguments, whose hash the history never held, as none did
// before any version held one. A row logged before hashes has no
// definition to resolve at all, and is sampleLegacyCall.
type definitionSample struct {
	current, retired, missing      admin.CallDetail
	currentVersion, retiredVersion store.ToolVersion
}

func sampleDefinitions(t *testing.T) definitionSample {
	t.Helper()

	seen := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	synced := time.Date(2026, 11, 8, 9, 20, 0, 0, time.UTC)
	retiredAt := time.Date(2026, 11, 8, 9, 40, 0, 0, time.UTC)

	current := sampleCaptures().captured
	current.Definition = admin.CallDefinition{
		State: admin.DefinitionAvailable, Class: "write", Name: "create_issue",
		FirstSeen: seen, LastSeen: synced, Text: createIssueCurrent,
	}

	retired := sampleChain()
	retired.Definition = admin.CallDefinition{
		State: admin.DefinitionAvailable, Class: "write", Name: "create_issue",
		FirstSeen: seen, LastSeen: synced, RetiredAt: &retiredAt, Text: createIssueRetired,
	}

	return definitionSample{
		current: current, retired: retired, missing: sampleNoArguments(),
		currentVersion: store.ToolVersion{
			UserID: "local", Connector: "linear", Name: "create_issue", Class: store.ToolWrite,
			DefinitionHash: hexBytes(t, current.DefinitionHash), Definition: json.RawMessage(createIssueCurrent),
			FirstSeen: seen, LastSeen: synced,
		},
		retiredVersion: store.ToolVersion{
			UserID: "local", Connector: "github", Name: "create_issue", Class: store.ToolWrite,
			DefinitionHash: hexBytes(t, retired.DefinitionHash), Definition: json.RawMessage(createIssueRetired),
			FirstSeen: seen, LastSeen: synced, RetiredAt: &retiredAt,
		},
	}
}

// golden reads one of the calls goldens.
func golden(t *testing.T, name string) string {
	t.Helper()

	want, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: a golden's file name, written at each call

	if err != nil {
		t.Fatal(err)
	}

	return string(want)
}

// TestCallsOutputMatchesGolden pins how the call log renders: the table,
// as --repeats lists it, as JSON, and in `calls show`, of a call that was
// never captured and of one captured in each state, complete, cut, absent,
// and expired, each as text and as JSON. The renderers get the samples
// directly; TestCallsCommandsPrintTheGoldens runs the commands against the
// admin API over the same rows and must print the same.
func TestCallsOutputMatchesGolden(t *testing.T) {
	c := sampleCaptures()
	d := sampleDefinitions(t)

	for _, tt := range []struct {
		name   string
		write  func(io.Writer) error
		golden string
	}{
		{"table", func(w io.Writer) error { return writeCallsTable(w, sampleCalls()) }, "calls.golden"},
		{"repeats", func(w io.Writer) error { return writeCallsTable(w, repeatedCalls()) }, "calls.repeats.golden"},
		{"json", func(w io.Writer) error { return writeCallsJSON(w, sampleCalls()) }, "calls.json.golden"},
		{"show", func(w io.Writer) error { return writeCallDetail(w, sampleChain()) }, "calls.show.golden"},
		{"show a refusal", func(w io.Writer) error { return writeCallDetail(w, sampleRefusal()) }, "calls.show.refusal.golden"},
		{"show a legacy row", func(w io.Writer) error { return writeCallDetail(w, sampleLegacyCall()) }, "calls.show.legacy.golden"},
		{"show a call that sent no arguments", func(w io.Writer) error { return writeCallDetail(w, sampleNoArguments()) }, "calls.show.no-arguments.golden"},
		{"show json", func(w io.Writer) error { return writeJSON(w, sampleChain()) }, "calls.show.json.golden"},
		{"show the definition the call ran under", func(w io.Writer) error { return writeCallDetail(w, d.current) }, "calls.show.definition.golden"},
		{"show the definition the call ran under as json", func(w io.Writer) error { return writeJSON(w, d.current) }, "calls.show.definition.json.golden"},
		{"show a retired definition", func(w io.Writer) error { return writeCallDetail(w, d.retired) }, "calls.show.definition-retired.golden"},
		{"show a definition no longer stored", func(w io.Writer) error { return writeCallDetail(w, d.missing) }, "calls.show.definition-missing.golden"},
		{"show a captured call", func(w io.Writer) error { return writeCallDetail(w, c.captured) }, "calls.show.captured.golden"},
		{"show a captured call as json", func(w io.Writer) error { return writeJSON(w, c.captured) }, "calls.show.captured.json.golden"},
		{"show a cut payload", func(w io.Writer) error { return writeCallDetail(w, c.cut) }, "calls.show.cut.golden"},
		{"show a cut payload as json", func(w io.Writer) error { return writeJSON(w, c.cut) }, "calls.show.cut.json.golden"},
		{"show a captured call that sent no arguments", func(w io.Writer) error { return writeCallDetail(w, c.noArguments) }, "calls.show.no-arguments-captured.golden"},
		{"show a captured call that sent no arguments as json", func(w io.Writer) error { return writeJSON(w, c.noArguments) }, "calls.show.no-arguments-captured.json.golden"},
		{"show a captured call that got no result", func(w io.Writer) error { return writeCallDetail(w, c.noResult) }, "calls.show.no-result.golden"},
		{"show a captured call that got no result as json", func(w io.Writer) error { return writeJSON(w, c.noResult) }, "calls.show.no-result.json.golden"},
		{"show an expired capture", func(w io.Writer) error { return writeCallDetail(w, c.expired) }, "calls.show.expired.golden"},
		{"show an expired capture as json", func(w io.Writer) error { return writeJSON(w, c.expired) }, "calls.show.expired.json.golden"},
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

// callsDaemon serves the admin API over st, with the call log's retention,
// and writes the test host's config and token for it. Each with changes the
// options first, to wire the opener of captured payloads, say.
func callsDaemon(t *testing.T, st admin.Store, retention time.Duration, with ...func(*admin.Options)) Host {
	t.Helper()

	host, root := testHost(t)
	opts := admin.Options{
		Upstreams:     &fakeUpstreams{},
		Store:         st,
		UserID:        "local",
		Config:        func() admin.ConfigState { return admin.ConfigState{} },
		CallRetention: func() time.Duration { return retention },
		Logger:        zerolog.New(zerolog.NewTestWriter(t)),
	}

	for _, w := range with {
		w(&opts)
	}

	writeStatusHost(t, root, serveAdminAPI(t, opts))

	return host
}

// fakeOpener is the daemon's opener of sealed payloads
// (admin.Options.OpenPayloads) over the captured samples, by call id. For a
// row it holds it returns the plaintext the gateway sealed, nil for a
// payload the call stored none of, as the gateway's opener does. Any other
// row is an error, which the admin API answers 500: a test that has a
// payload opened it gave none fails.
type fakeOpener map[string]admin.Payload

func (f fakeOpener) open(c store.Call) ([]byte, []byte, error) {
	p, ok := f[c.ID]

	if !ok {
		return nil, nil, fmt.Errorf("call %s holds no sample payload", c.ID)
	}

	return []byte(p.Arguments), []byte(p.Result), nil
}

// stored is rows as the store holds them for the fake store, which the
// admin API reads back into admin.Calls: bytes for the hex the daemon
// sends, and a duration for the milliseconds. The calls are the test
// daemon's user's.
func stored(t *testing.T, rows ...admin.Call) []store.Call {
	t.Helper()

	out := make([]store.Call, 0, len(rows))

	for _, c := range rows {
		fromHex := func(s string) []byte {
			t.Helper()

			b, err := hex.DecodeString(s)

			if err != nil {
				t.Fatalf("sample %s: %q is not hex: %v", c.ID, s, err)
			}

			return b
		}

		s := store.Call{
			ID: c.ID, UserID: "local", Client: c.Client, TokenName: c.TokenName, Connector: c.Connector, Tool: c.Tool,
			StartedAt: c.StartedAt, Result: c.Result, ResultBytes: c.ResultBytes, ArgsBytes: c.ArgsBytes,
			ErrorKind: c.Kind, ErrorCase: c.Case, ErrorText: c.Error,
			Class: c.Class, Profile: c.Profile, TokenInstance: c.TokenInstance, Door: c.Door,
			Chain: c.Chain, Approval: c.Approval, ApprovalCreated: c.ApprovalCreated, Repeats: c.Repeats,
			DefinitionHash: fromHex(c.DefinitionHash), ArgsFP: fromHex(c.ArgsFP), ResultFP: fromHex(c.ResultFP),
		}

		if c.DurationMS != nil {
			d := time.Duration(*c.DurationMS) * time.Millisecond
			s.Duration = &d
		}

		if c.Round != 0 {
			r := c.Round
			s.Round = &r
		}

		out = append(out, s)
	}

	return out
}

// storedDetail is d, a call's detail as GET /admin/calls/{id} answers it,
// as the store holds it for the fake store, which the admin API reads back
// into the detail: the rounds of d's chain, newest first as a listing
// returns them, the call's own row carrying the capture d reports. Captured
// outlives the payloads, and the cut flags are the row's, so both are as d
// says; the sealed payloads are opaque stand-ins, since only their presence
// is read here, and the opener has the plaintext. As the gateway seals
// them, a captured call always keeps its arguments, empty when it sent
// none, and a result only when one came back.
func storedDetail(t *testing.T, d admin.CallDetail) []store.Call {
	t.Helper()

	newest := make([]admin.Call, 0, len(d.Rounds))

	for i := len(d.Rounds) - 1; i >= 0; i-- {
		newest = append(newest, d.Rounds[i])
	}

	rows := stored(t, newest...)

	for i, c := range rows {
		if c.ID != d.ID {
			continue
		}

		rows[i].Captured = d.Capture == admin.CaptureOn || d.Capture == admin.CaptureExpired
		rows[i].ArgsCut, rows[i].ResultCut = d.ArgsCut, d.ResultCut

		if d.Capture == admin.CaptureOn {
			rows[i].ArgsSealed = []byte("args")

			if d.Payload != nil && d.Payload.Result != "" {
				rows[i].ResultSealed = []byte("result")
			}
		}
	}

	return rows
}

// capturedDaemon serves the admin API over d, a captured call's detail: the
// row as the store holds it, with the other rounds of its chain, and the
// opener that unseals its payloads.
func capturedDaemon(t *testing.T, d admin.CallDetail) Host {
	t.Helper()

	open := fakeOpener{}

	if d.Payload != nil {
		open[d.ID] = *d.Payload
	}

	return callsDaemon(t, &fakeStore{calls: storedDetail(t, d)}, 720*time.Hour, func(o *admin.Options) { o.OpenPayloads = open.open })
}

// sampleDaemon serves the admin API over rows, as the store holds them,
// with the sample's retention.
func sampleDaemon(t *testing.T, rows ...admin.Call) Host {
	t.Helper()

	return callsDaemon(t, &fakeStore{calls: stored(t, rows...)}, 720*time.Hour)
}

// definitionDaemon serves the admin API over d, a call's detail whose row
// names a definition the history may hold: the row as the store holds it,
// with the other rounds of its chain; v, the version under the row's hash,
// when the history holds one; and, when d carries payloads, the opener
// that unseals them.
func definitionDaemon(t *testing.T, d admin.CallDetail, v *store.ToolVersion) Host {
	t.Helper()

	st := &auditStore{fakeStore: &fakeStore{calls: storedDetail(t, d)}}

	if v != nil {
		st.versions = map[string]store.ToolVersion{versionKey(v.UserID, v.Connector, v.DefinitionHash): *v}
	}

	var with []func(*admin.Options)

	if d.Payload != nil {
		open := fakeOpener{d.ID: *d.Payload}
		with = append(with, func(o *admin.Options) { o.OpenPayloads = open.open })
	}

	return callsDaemon(t, st, 720*time.Hour, with...)
}

// TestCallsShowPrintsTheDefinitionTheCallRanUnder runs `calls show`
// against the admin API over a store with a definition history: what the
// daemon resolves from a stored version, rendered, is the goldens, for a
// version that is still current, one that a later sync retired, and a
// hash the history never held.
func TestCallsShowPrintsTheDefinitionTheCallRanUnder(t *testing.T) {
	d := sampleDefinitions(t)

	for _, tt := range []struct {
		name    string
		detail  admin.CallDetail
		version *store.ToolVersion
		args    []string
		golden  string
	}{
		{"a current definition", d.current, &d.currentVersion, nil, "calls.show.definition.golden"},
		{"a current definition as json", d.current, &d.currentVersion, []string{"--json"}, "calls.show.definition.json.golden"},
		{"a retired definition", d.retired, &d.retiredVersion, nil, "calls.show.definition-retired.golden"},
		{"a definition no longer stored", d.missing, nil, nil, "calls.show.definition-missing.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := definitionDaemon(t, tt.detail, tt.version)

			stdout, stderr, code := run(t, host, slices.Concat([]string{"calls", "show"}, tt.args, []string{tt.detail.ID})...)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
			}

			if diff := cmp.Diff(golden(t, tt.golden), stdout); diff != "" {
				t.Errorf("stdout differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

// TestCallsShowMakesADefinitionsNameVisible: the name of the definition
// a call ran under is an upstream's text, which the history keeps exactly
// as it was published, unclipped, where the call log clips the name the
// agent wrote. `calls show` prints it through redact.Visible, as the
// events table does its cells: a character a terminal would obey or the
// owner could not see is an escape, and a line break in the name adds no
// line.
func TestCallsShowMakesADefinitionsNameVisible(t *testing.T) {
	d := sampleDefinitions(t)
	version := d.currentVersion
	version.Name = "create\x1b[2J\n_issue"

	stdout, stderr, code := run(t, definitionDaemon(t, d.current, &version), "calls", "show", d.current.ID)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	// A line per field, as many as the sample's ordinary name gives.
	if lines, want := strings.Count(stdout, "\n"), strings.Count(golden(t, "calls.show.definition.golden"), "\n"); lines != want {
		t.Errorf("the output has %d lines, want %d:\n%s", lines, want, stdout)
	}

	if !strings.Contains(stdout, "Definition name:        create\\u001B[2J\\u000A_issue\n") {
		t.Errorf("the output lacks the name made visible:\n%s", stdout)
	}

	assertNothingObeyed(t, stdout)
}

// TestCallDefinitionLines is the definition lines' decision table, tested
// directly (CODING_STANDARDS.md, Tests): definitionFields is an unexported
// pure function, a definition in and its lines out, and the table is the
// clearest spec of what each state prints and of what a dash stands in
// for when a field was not recorded. The goldens cover it through the
// command.
func TestCallDefinitionLines(t *testing.T) {
	seen := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	retiredAt := time.Date(2026, 11, 8, 9, 40, 0, 0, time.UTC)
	const hash = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"

	for _, tt := range []struct {
		name string
		def  admin.CallDefinition
		want []string
	}{
		{"a current version",
			admin.CallDefinition{State: admin.DefinitionAvailable, Class: "write", Name: "create_issue", FirstSeen: seen, LastSeen: seen,
				Text: `{"name":"create_issue","title":"Create an issue"}`},
			[]string{"Definition class: write", "Definition name: create_issue", "Definition first seen: 2026-11-01T08:00:00Z",
				"Definition last seen: 2026-11-01T08:00:00Z", `Definition: {"name":"create_issue","title":"Create an issue"}`}},
		{"a retired version",
			admin.CallDefinition{State: admin.DefinitionAvailable, Class: "write", Name: "create_issue", FirstSeen: seen, LastSeen: seen, RetiredAt: &retiredAt,
				Text: `{"name":"create_issue"}`},
			[]string{"Definition class: write", "Definition name: create_issue", "Definition first seen: 2026-11-01T08:00:00Z",
				"Definition last seen: 2026-11-01T08:00:00Z", "Definition retired at: 2026-11-08T09:40:00Z", `Definition: {"name":"create_issue"}`}},
		{"a definition printed as a captured payload is: decoded, keys sorted, and made visible",
			admin.CallDefinition{State: admin.DefinitionAvailable, Text: `{"title":"Re\u200bad me","inputSchema":{"type":"object","properties":{"z":{"type":"string"},"a":{"type":"string"}}},"name":"x"}`},
			[]string{"Definition class: -", "Definition name: -", "Definition first seen: -", "Definition last seen: -",
				`Definition: {"inputSchema":{"properties":{"a":{"type":"string"},"z":{"type":"string"}},"type":"object"},"name":"x","title":"Re\u200Bad me"}`}},
		{"a version with no text",
			admin.CallDefinition{State: admin.DefinitionAvailable, Class: "read", Name: "list_issues"},
			[]string{"Definition class: read", "Definition name: list_issues", "Definition first seen: -", "Definition last seen: -", "Definition: -"}},
		// The name is an upstream's text, kept unclipped: it prints
		// through redact.Visible.
		{"a name with characters a terminal would obey",
			admin.CallDefinition{State: admin.DefinitionAvailable, Class: "write", Name: "create\x1b[2J\n_issue", Text: `{"name":"create_issue"}`},
			[]string{"Definition class: write", `Definition name: create\u001B[2J\u000A_issue`, "Definition first seen: -",
				"Definition last seen: -", `Definition: {"name":"create_issue"}`}},
		{"text that is not JSON",
			admin.CallDefinition{State: admin.DefinitionAvailable, Text: `{"name":`},
			[]string{"Definition class: -", "Definition name: -", "Definition first seen: -", "Definition last seen: -", "Definition: {\"name\":"}},
		{"a hash no version holds",
			admin.CallDefinition{State: admin.DefinitionMissing, DefinitionHash: hash},
			[]string{"Definition: The version this call ran under is no longer stored: it was replaced before definitions were kept. Its definition hash is " + hash + "."}},
		{"a hash no version holds, and none named",
			admin.CallDefinition{State: admin.DefinitionMissing},
			[]string{"Definition: The version this call ran under is no longer stored: it was replaced before definitions were kept."}},
		{"no hash to resolve",
			admin.CallDefinition{State: admin.DefinitionNone},
			[]string{"Definition: No definition is kept for this call: it was logged before definitions were kept, or it resolved no tool."}},
		{"a state this build does not know",
			admin.CallDefinition{State: "elsewhere", Text: `{"name":"create_issue"}`},
			[]string{"Definition: -"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := make([]string, 0, 6)

			for _, f := range definitionFields(tt.def) {
				got = append(got, f.label+": "+f.value)
			}

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("definitionFields (-want +got):\n%s", diff)
			}
		})
	}
}

// TestCallsCommandsPrintTheGoldens runs the commands against the admin API
// over the sample rows: what the daemon makes of a stored call, rendered,
// is the goldens. A captured sample's daemon opens its payloads, as the
// daemon's does for the owner.
func TestCallsCommandsPrintTheGoldens(t *testing.T) {
	r := sampleRows()
	c := sampleCaptures()

	for _, tt := range []struct {
		name string
		rows []admin.Call
		// capture is the captured sample the daemon serves, instead of rows.
		capture *admin.CallDetail
		args    []string
		golden  string
	}{
		{"calls", sampleCalls().Calls, nil, nil, "calls.golden"},
		{"calls --repeats", repeatedCalls().Calls, nil, []string{"--repeats"}, "calls.repeats.golden"},
		{"calls --json", sampleCalls().Calls, nil, []string{"--json"}, "calls.json.golden"},
		{"calls show", []admin.Call{r.answer, r.question}, nil, []string{"show", r.answer.ID}, "calls.show.golden"},
		{"calls show --json", []admin.Call{r.answer, r.question}, nil, []string{"show", "--json", r.answer.ID}, "calls.show.json.golden"},
		{"calls show a refusal", []admin.Call{r.refused}, nil, []string{"show", r.refused.ID}, "calls.show.refusal.golden"},
		{"calls show a legacy row", []admin.Call{r.legacyOK}, nil, []string{"show", r.legacyOK.ID}, "calls.show.legacy.golden"},
		{"calls show a call that sent no arguments", []admin.Call{r.profiled}, nil, []string{"show", r.profiled.ID}, "calls.show.no-arguments.golden"},
		{"calls show a captured call", nil, &c.captured, []string{"show", r.repeated.ID}, "calls.show.captured.golden"},
		{"calls show a captured call --json", nil, &c.captured, []string{"show", "--json", r.repeated.ID}, "calls.show.captured.json.golden"},
		{"calls show a cut payload", nil, &c.cut, []string{"show", c.cut.ID}, "calls.show.cut.golden"},
		{"calls show a cut payload --json", nil, &c.cut, []string{"show", "--json", c.cut.ID}, "calls.show.cut.json.golden"},
		{"calls show a captured call that sent no arguments", nil, &c.noArguments, []string{"show", r.profiled.ID}, "calls.show.no-arguments-captured.golden"},
		{"calls show a captured call that sent no arguments --json", nil, &c.noArguments, []string{"show", "--json", r.profiled.ID}, "calls.show.no-arguments-captured.json.golden"},
		{"calls show a captured call that got no result", nil, &c.noResult, []string{"show", r.question.ID}, "calls.show.no-result.golden"},
		{"calls show a captured call that got no result --json", nil, &c.noResult, []string{"show", "--json", r.question.ID}, "calls.show.no-result.json.golden"},
		{"calls show an expired capture", nil, &c.expired, []string{"show", r.granted.ID}, "calls.show.expired.golden"},
		{"calls show an expired capture --json", nil, &c.expired, []string{"show", "--json", r.granted.ID}, "calls.show.expired.json.golden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := sampleDaemon(t, tt.rows...)

			if tt.capture != nil {
				host = capturedDaemon(t, *tt.capture)
			}

			stdout, stderr, code := run(t, host, append([]string{"calls"}, tt.args...)...)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
			}

			if diff := cmp.Diff(golden(t, tt.golden), stdout); diff != "" {
				t.Errorf("stdout differs from testdata/%s (-want +got):\n%s", tt.golden, diff)
			}
		})
	}
}

// TestCallsShowPrintsAPayloadOnlyWhileTheCaptureIsOn: the arguments and
// the result follow the Capture line in the on state alone. A detail that
// carries a payload with another state, which the admin API never sends,
// prints nothing of it, and an expired one says why it shows none: a
// payload is printed only when the daemon says it is kept.
func TestCallsShowPrintsAPayloadOnlyWhileTheCaptureIsOn(t *testing.T) {
	// What the captured sample's payloads put on the terminal: their two
	// lines as they decode, keys sorted, the content block's included. The
	// fields' Result lines don't match the second: it starts with the JSON.
	const (
		argumentsLine = "Arguments:             {\"team\":\"Docs\",\"title\":\"Write the release\\u200B notes\"}\n"
		resultStart   = "Result:                {\"content\":[{\"text\":\"Created ENG-482: Write the release notes\\n"
	)

	for _, tt := range []struct {
		name, state string
		want        []string
	}{
		{"on", admin.CaptureOn, []string{"Capture:               on\n", argumentsLine, resultStart}},
		{"expired", admin.CaptureExpired, []string{
			"Capture:               expired\n",
			"                       The arguments and result were captured and have since been deleted, after [calls] capture_retention.\n",
		}},
		{"off", admin.CaptureOff, []string{"Capture:               off\n\nRounds, oldest first:\n"}},
		{"no state", "", []string{"Capture:               -\n\nRounds, oldest first:\n"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := sampleCaptures().captured
			d.Capture = tt.state

			var stdout bytes.Buffer

			if err := writeCallDetail(&stdout, d); err != nil {
				t.Fatal(err)
			}

			got := stdout.String()

			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("output lacks %q:\n%s", want, got)
				}
			}

			if tt.state == admin.CaptureOn {
				return
			}

			for _, printed := range []string{"\nArguments:", "Write the release"} {
				if strings.Contains(got, printed) {
					t.Errorf("output prints %q though the capture is %q:\n%s", printed, tt.state, got)
				}
			}
		})
	}
}

// TestCallsShowPrintsACutPayloadAsText: a payload cut at the cap is a
// prefix that may be invalid JSON, so it is never handed to anything that
// parses: it prints as it was kept, through redact.Visible, under a label
// that says it was cut. A prefix that happens to be valid JSON, with its
// keys as sent, prints the same way: not decoded, so a lone surrogate
// written as an escape stays one, and not re-sorted.
func TestCallsShowPrintsACutPayloadAsText(t *testing.T) {
	// The cut sample's row, with payloads that are valid JSON with their
	// keys out of order and a lone surrogate written as an escape.
	d := sampleCaptures().cut
	d.Payload = &admin.Payload{
		Arguments: `{"z":1,"a":"\ud800"}`,
		Result:    `{"content":[],"z":1,"a":"\ud800"}`,
	}

	stdout, stderr, code := run(t, capturedDaemon(t, d), "calls", "show", d.ID)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	for _, want := range []string{
		`Arguments (cut at the cap; the rest was not kept):  {"z":1,"a":"\ud800"}`,
		`Result (cut at the cap; the rest was not kept):  {"content":[],"z":1,"a":"\ud800"}`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}

	// Decoded, the prefix would come back with its keys sorted, and the
	// lone surrogate read as the replacement character.
	for _, bad := range []string{`{"a":`, "\ufffd", `\ufffd`, `\uFFFD`} {
		if strings.Contains(stdout, bad) {
			t.Errorf("the cut payload was decoded: the output holds %q:\n%s", bad, stdout)
		}
	}
}

func TestCallsSendsItsFlagsAsTheQuery(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want store.CallFilter
		// since is how far back Since must be, or 0 for no bound.
		since time.Duration
	}{
		{"defaults", nil, store.CallFilter{Limit: 50}, 24 * time.Hour},
		{"every flag", []string{"--connector", "linear", "--connector", "slack", "--token", "nightly-triage", "--token", "default",
			"--tool", "linear.create_issue", "--tool", "slack.post_message", "--class", "write", "--class", "destructive",
			"--chain", "chain-8", "--repeats", "--since", "2h", "--errors", "--limit", "7"},
			store.CallFilter{
				Connectors: []string{"linear", "slack"}, Tokens: []string{"nightly-triage", "default"},
				Tools: []string{"linear.create_issue", "slack.post_message"}, Classes: []string{"write", "destructive"},
				Chain: "chain-8", ErrorsOnly: true, Repeats: true, Limit: 7,
			}, 2 * time.Hour},
		{"a read tool's calls", []string{"--tool", "linear.search_issues", "--class", "read"},
			store.CallFilter{Tools: []string{"linear.search_issues"}, Classes: []string{"read"}, Limit: 50}, 24 * time.Hour},
		{"one client token", []string{"--token", "nightly-triage"}, store.CallFilter{Tokens: []string{"nightly-triage"}, Limit: 50}, 24 * time.Hour},
		{"one chain", []string{"--chain", "chain-8"}, store.CallFilter{Chain: "chain-8", Limit: 50}, 24 * time.Hour},
		{"repeats", []string{"--repeats"}, store.CallFilter{Repeats: true, Limit: 50}, 24 * time.Hour},
		{"whole log", []string{"--since", "0"}, store.CallFilter{Limit: 50}, 0},
		{"days", []string{"--since", "7d"}, store.CallFilter{Limit: 50}, 7 * 24 * time.Hour},
		{"days and hours", []string{"--since=1d12h"}, store.CallFilter{Limit: 50}, 36 * time.Hour},
		{"minutes", []string{"--since", "90m"}, store.CallFilter{Limit: 50}, 90 * time.Minute},
	}

	// `calls` and `calls list` are the same listing, flags and all.
	for _, spelling := range [][]string{{"calls"}, {"calls", "list"}, {"calls", "ls"}} {
		for _, tt := range tests {
			t.Run(strings.Join(spelling, " ")+" "+tt.name, func(t *testing.T) {
				st := &fakeStore{}
				host := callsDaemon(t, st, time.Hour)
				var stdout, stderr bytes.Buffer
				before := time.Now()

				if code := RunWith(append(slices.Clone(spelling), tt.args...), &stdout, &stderr, host); code != 0 {
					t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
				}

				got := st.lastFilter()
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
}

func TestCallsPrintsTheTableAndJSON(t *testing.T) {
	at := time.Date(2026, 11, 8, 9, 14, 2, 0, time.UTC)
	ms := 412 * time.Millisecond
	st := &fakeStore{calls: []store.Call{{ID: callID(1), Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
		StartedAt: at, Duration: &ms, Result: store.CallOK, ResultBytes: ptr(312)}}}
	host := callsDaemon(t, st, 720*time.Hour)
	var stdout, stderr bytes.Buffer

	if code := RunWith([]string{"calls"}, &stdout, &stderr, host); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}

	want := "ID                                    TIME                  CLIENT       TOKEN    TOOL                 CLASS  DURATION  RESULT  SIZE\n" +
		"0193f0c5-6b2e-7000-8000-000000000001  2026-11-08T09:14:02Z  claude-code  default  linear.create_issue  -      412ms     ok      312 B\n"

	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}

	stdout.Reset()

	if code := RunWith([]string{"calls", "--json"}, &stdout, &stderr, host); code != 0 {
		t.Fatalf("--json: exit code = %d, want 0; stderr: %s", code, stderr.String())
	}

	var got admin.Calls

	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not a Calls: %v\n%s", err, stdout.String())
	}

	if got.Retention != "720h0m0s" || len(got.Calls) != 1 || got.Calls[0].Tool != "create_issue" || got.Calls[0].TokenName != "default" ||
		got.Calls[0].ResultBytes == nil || *got.Calls[0].ResultBytes != 312 {
		t.Errorf("--json = %+v, want the retention and the one call, with its token and its size", got)
	}
}

func TestCallsSaysWhenTheLogIsOff(t *testing.T) {
	host := callsDaemon(t, &fakeStore{}, 0)
	var stdout, stderr bytes.Buffer

	if code := RunWith([]string{"calls"}, &stdout, &stderr, host); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}

	want := "No calls match.\n\nThe call log is off: [calls] retention is 0s, so no calls are recorded.\n"

	if diff := cmp.Diff(want, stdout.String()); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}
}

// TestCallsPrintsTheDaemonsRefusal: the daemon checks --tool and --class,
// and its 400 is the command's error, as for any refused request.
func TestCallsPrintsTheDaemonsRefusal(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--tool", "create_issue"}, "tool must be a qualified name, <connector>.<tool>"},
		{[]string{"--tool", "linear.create_issue", "--tool", "nope"}, "tool must be a qualified name, <connector>.<tool>"},
		{[]string{"--class", "nope"}, "class must be read, write, or destructive"},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			stdout, stderr, code := run(t, sampleDaemon(t), append([]string{"calls"}, tt.args...)...)

			if code == 0 || stdout != "" || stderr != "Error: "+tt.want+"\n" {
				t.Errorf("exit %d, stdout %q, stderr %q; want a failure that prints only the daemon's %q", code, stdout, stderr, tt.want)
			}
		})
	}
}

func TestCallsRefusesBadFlagsBeforeAskingTheDaemon(t *testing.T) {
	// No daemon: a flag error must come first.
	host, _ := testHost(t)

	for _, args := range [][]string{
		{"--limit", "0"},
		{"--limit", "1001"},
		{"--since", "-1h"},
		{"--since", "-1d"},
		{"--since", "garbage"},
		{"--since", "7days"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			if code := RunWith(append([]string{"calls"}, args...), &stdout, &stderr, host); code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}

			if !strings.Contains(stderr.String(), args[0]) {
				t.Errorf("stderr = %q, want it to name %s", stderr.String(), args[0])
			}
		})
	}
}

// TestCallsShowOfAnUnknownIDIsTheDaemonsSentence: an id the call log
// doesn't hold is the daemon's 404 message and a failure, as `approvals
// approve` reports one.
func TestCallsShowOfAnUnknownIDIsTheDaemonsSentence(t *testing.T) {
	host := sampleDaemon(t, sampleRows().answer)
	stdout, stderr, code := run(t, host, "calls", "show", "zzzz")

	if want := `Error: no call "zzzz" in the call log: it was pruned, or never existed` + "\n"; code == 0 || stdout != "" || stderr != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want a failure that prints only %q", code, stdout, stderr, want)
	}
}

// TestCallsTakesNoWordItHasNoSubcommandFor: `calls` lists only with no
// argument, `show` takes exactly one id and no flag of the listing's, and
// `list` takes no argument either.
func TestCallsTakesNoWordItHasNoSubcommandFor(t *testing.T) {
	host := sampleDaemon(t, sampleRows().answer)

	for _, args := range [][]string{
		{"calls", "nope"},
		{"calls", "7d"},
		{"calls", "list", "nope"},
		{"calls", "show"},
		{"calls", "show", "a", "b"},
		{"calls", "show", "--since", "7d", sampleRows().answer.ID},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, _, code := run(t, host, args...)

			if code == 0 || stdout != "" {
				t.Errorf("exit %d, stdout %q; want a usage failure that prints nothing", code, stdout)
			}
		})
	}
}

// parseLookback is the --since grammar, a decision table tested directly
// (CODING_STANDARDS.md, Tests); TestCallsSendsItsFlagsAsTheQuery and
// TestCallsRefusesBadFlagsBeforeAskingTheDaemon cover it through the
// command.
func TestParseLookback(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want time.Duration
	}{
		{"0", 0},
		{"90m", 90 * time.Minute},
		{"36h", 36 * time.Hour},
		{"1h30m", 90 * time.Minute},
		{"+2h", 2 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"0d", 0},
		{"1d12h", 36 * time.Hour},
		{"2d30m15s", 48*time.Hour + 30*time.Minute + 15*time.Second},
		{"-1h", -time.Hour},
		{"-1d", -24 * time.Hour},
		{"-1d12h", -36 * time.Hour},
	} {
		got, err := parseLookback(tt.in)

		if err != nil || got != tt.want {
			t.Errorf("parseLookback(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}

	for _, in := range []string{
		"", "-", "d", "7", "garbage", "7days", "1.5d", "12h1d", "1d-2h", "1d+2h", "d12h", "+-1d", "--1h",
		"999999999999d", "106751d23h59m59s",
	} {
		if got, err := parseLookback(in); err == nil {
			t.Errorf("parseLookback(%q) = %v, want an error", in, got)
		}
	}
}

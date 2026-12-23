package storetest

import (
	"bytes"
	"context"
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

func ms(n int64) *time.Duration {
	d := time.Duration(n) * time.Millisecond

	return &d
}

// hash32 is a 32-byte definition hash, and fp16 a 16-byte fingerprint: what
// the store holds of each, opaque bytes it never checks or computes. Each
// repeats tag, so a diff that loses or mixes up one says whose it was.
func hash32(tag byte) []byte { return bytes.Repeat([]byte{tag}, 32) }

func fp16(tag byte) []byte { return bytes.Repeat([]byte{tag}, 16) }

// sealed is a stand-in for a sealed payload: opaque bytes, as the gateway
// hands the store what its Sealer made, which the store never opens. 32
// bytes, and never fewer than 29: sealing adds a version byte, a nonce, and
// a tag, so a sealed value is never empty, and the SQLite driver reads a
// zero-length BLOB back as nil, so an empty stand-in could not be told from
// NULL through the Store interface. tag repeats, so a diff that loses or
// mixes up a payload says whose it was.
func sealed(tag byte) []byte { return bytes.Repeat([]byte{tag}, 32) }

// newID is a call ID as the gateway mints one to seal a payload against: a
// UUIDv7, in canonical form.
func newID(t *testing.T) string {
	t.Helper()

	id, err := uuid.NewV7()

	if err != nil {
		t.Fatalf("new call ID: %v", err)
	}

	return id.String()
}

// callsAt returns the fixture calls of user: one per result, a second apart
// from base, oldest first. Client and TokenName vary independently, each
// empty in some calls. ResultBytes is set in four, one of them 0, and nil
// in the rest, so the round trip tells 0 from NULL.
//
// The audit columns vary the same way, so each is proven set and empty:
// calls[0] was logged before them and has none; calls[8] resolved no
// catalog entry, so it has no class or definition hash, and no arguments
// (ArgsBytes 0, against the NULL of calls[0]). ResultFP is set only where a
// result came back, and Approval and ApprovalCreated only on the pending
// refusal (calls[4]) and the call that spent its approval (calls[5]), which
// share them. calls[6] and calls[7] are the two rounds of one chain,
// through the admin door; calls[1], calls[6] and calls[7] name a profile;
// calls[2], calls[4] and calls[5] carry a scoped token's instance.
//
// No two of them are matching requests (repeatsAt is the fixture for
// those), so the most any counts is 1: calls[2], calls[5], calls[6] and
// calls[7], the dispatched ones with every grouping key. calls[3] was
// dispatched too, but with no token instance known, so it counts 0.
func callsAt(user string, base time.Time) []store.Call {
	const (
		instance = "nightly-triage@1763000000000" // the scoped token's instance
		approval = "a3f2c9"
		created  = "2026-12-19T09:41:07.123456789Z"
	)

	return []store.Call{
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: base, Duration: ms(412), Result: store.CallOK, ResultBytes: ptr(int64(1_258_291))},
		{UserID: user, TokenName: "default", Connector: "github", Tool: "get_file",
			StartedAt: base.Add(time.Second), Result: store.CallRejected,
			ErrorKind: "invalid_arguments", ErrorCase: "schema_mismatch",
			Class: "read", DefinitionHash: hash32('1'), Profile: "work", TokenInstance: "default", Door: "mcp",
			ArgsBytes: ptr(int64(214)), ArgsFP: fp16('a'), Chain: "chain-1", Round: ptr(1),
			ErrorText: "The arguments do not match github.get_file's inputSchema. To fix: Fix the arguments and call again."},
		{UserID: user, Client: "cursor", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message",
			StartedAt: base.Add(2 * time.Second), Duration: ms(30_000), Result: store.CallFailed, ErrorKind: "timeout",
			Class: "destructive", DefinitionHash: hash32('2'), TokenInstance: instance, Door: "mcp",
			ArgsBytes: ptr(int64(89)), ArgsFP: fp16('b'), Chain: "chain-2", Round: ptr(1)},
		// The token is unknown, so its instance is too.
		{UserID: user, Client: "cursor", Connector: "linear", Tool: "search_issues",
			StartedAt: base.Add(3 * time.Second), Duration: ms(230), Result: store.CallToolError,
			ErrorText: "Unknown filter: state=opne", ResultBytes: ptr(int64(0)),
			Class: "read", DefinitionHash: hash32('3'), Door: "mcp",
			ArgsBytes: ptr(int64(12)), ArgsFP: fp16('c'), ResultFP: fp16('C'), Chain: "chain-3", Round: ptr(1)},
		// Held by the approval gate: never dispatched, so no duration, and
		// refused with its entry.
		{UserID: user, Client: "claude-code", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message",
			StartedAt: base.Add(4 * time.Second), Result: store.CallRejected, ErrorKind: "approval", ErrorCase: "pending",
			Class: "destructive", DefinitionHash: hash32('2'), TokenInstance: instance, Door: "mcp",
			ArgsBytes: ptr(int64(89)), ArgsFP: fp16('d'), Chain: "chain-4", Round: ptr(1),
			Approval: approval, ApprovalCreated: created,
			ErrorText: "Approve a3f2c9 in the console, or with wayfindr approvals approve a3f2c9."},
		// The next call with the same arguments, which spent the approval.
		{UserID: user, Client: "claude-code", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message",
			StartedAt: base.Add(5 * time.Second), Duration: ms(180), Result: store.CallOK, ResultBytes: ptr(int64(5_212)),
			Class: "destructive", DefinitionHash: hash32('2'), TokenInstance: instance, Door: "mcp",
			ArgsBytes: ptr(int64(89)), ArgsFP: fp16('d'), ResultFP: fp16('E'), Chain: "chain-5", Round: ptr(1),
			Approval: approval, ApprovalCreated: created},
		// Two rounds of one call through the admin door, as `wayfindr call`
		// takes the round trip: the question, then the answer.
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: base.Add(6 * time.Second), Duration: ms(95), Result: store.CallInputRequired,
			Class: "write", DefinitionHash: hash32('6'), Profile: "work", TokenInstance: "default", Door: "admin",
			ArgsBytes: ptr(int64(55)), ArgsFP: fp16('f'), Chain: "chain-6", Round: ptr(1)},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: base.Add(7 * time.Second), Duration: ms(310), Result: store.CallOK, ResultBytes: ptr(int64(40_961)),
			Class: "write", DefinitionHash: hash32('6'), Profile: "work", TokenInstance: "default", Door: "admin",
			ArgsBytes: ptr(int64(71)), ArgsFP: fp16('g'), ResultFP: fp16('G'), Chain: "chain-6", Round: ptr(2)},
		{UserID: user, Client: "cursor", TokenName: "default", Connector: "linear", Tool: "export_issues",
			StartedAt: base.Add(8 * time.Second), Result: store.CallRejected, ErrorKind: "unknown_tool", ErrorCase: "not_in_catalog",
			TokenInstance: "default", Door: "mcp", ArgsBytes: ptr(int64(0)), ArgsFP: fp16('h'), Chain: "chain-8", Round: ptr(1)},
	}
}

func ptr[T any](v T) *T { return &v }

func recordCalls(t *testing.T, s store.Store, calls []store.Call) {
	t.Helper()

	for _, c := range calls {
		if err := s.RecordCall(context.Background(), c); err != nil {
			t.Fatalf("RecordCall(%s.%s): %v", c.Connector, c.Tool, err)
		}
	}
}

func listCalls(t *testing.T, s store.Store, f store.CallFilter) []store.Call {
	t.Helper()
	got, err := s.ListCalls(context.Background(), f)

	if err != nil {
		t.Fatalf("ListCalls(%+v): %v", f, err)
	}

	return got
}

// getCall returns the user's call with id as GetCall reads it: every
// column, the sealed payloads included.
func getCall(t *testing.T, s store.Store, user, id string) store.Call {
	t.Helper()

	c, err := s.GetCall(context.Background(), user, id)

	if err != nil {
		t.Fatalf("GetCall(%s): %v", id, err)
	}

	return c
}

// ignoreID compares calls without their store-generated IDs.
func ignoreID() cmp.Option { return cmpopts.IgnoreFields(store.Call{}, "ID") }

// ignoreIDAndRepeats compares calls without what ListCalls computes rather
// than reads, the ID and the count of matching requests, which
// testListCallsCountsMatchingRequests covers on its own.
func ignoreIDAndRepeats() cmp.Option {
	return cmpopts.IgnoreFields(store.Call{}, "ID", "Repeats")
}

func reversed(calls []store.Call) []store.Call {
	out := make([]store.Call, 0, len(calls))

	for i := len(calls) - 1; i >= 0; i-- {
		out = append(out, calls[i])
	}

	return out
}

func testRecordCallRoundTripsNewestFirstWithUUIDv7IDs(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	calls := callsAt(user, time.UnixMilli(1_762_000_000_000))
	recordCalls(t, s, calls)

	got := listCalls(t, s, store.CallFilter{UserID: user, Limit: 10})

	if diff := cmp.Diff(reversed(calls), got, ignoreIDAndRepeats()); diff != "" {
		t.Fatalf("ListCalls (-want +got):\n%s", diff)
	}

	seen := map[string]bool{}

	for _, c := range got {
		id, err := uuid.Parse(c.ID)

		if err != nil || id.Version() != 7 {
			t.Errorf("ID %q is not a UUIDv7 (err %v)", c.ID, err)
		}

		if seen[c.ID] {
			t.Errorf("ID %q repeats", c.ID)
		}

		seen[c.ID] = true
	}
}

func testRecordCallKeepsMillisecondsOfStartedAt(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	at := time.UnixMilli(1_762_000_000_123).Add(456 * time.Microsecond)
	recordCalls(t, s, []store.Call{{UserID: user, Connector: "linear", Tool: "x", StartedAt: at, Result: store.CallOK}})

	got := listCalls(t, s, store.CallFilter{UserID: user, Limit: 1})

	if len(got) != 1 || !got[0].StartedAt.Equal(time.UnixMilli(1_762_000_000_123)) {
		t.Fatalf("StartedAt = %v, want %v", got, time.UnixMilli(1_762_000_000_123))
	}
}

// testRecordCallStoresAnEmptyHashOrFingerprintAsNull: a definition hash or
// fingerprint that is empty rather than nil is stored as NULL on both
// drivers, so the call reads back exactly like one that set none. It is
// never stored as an empty value: the length CHECKs refuse one
// (testRecordCallRefusesAHashOrFingerprintOfTheWrongLength), so the rule is
// what lets such a call be recorded at all, on either driver.
func testRecordCallStoresAnEmptyHashOrFingerprintAsNull(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)

	none := store.Call{UserID: user, Connector: "linear", Tool: "create_issue",
		StartedAt: base, Result: store.CallOK}

	empty := none
	empty.Tool, empty.StartedAt = "search_issues", base.Add(time.Second)
	empty.DefinitionHash, empty.ArgsFP, empty.ResultFP = []byte{}, []byte{}, []byte{}

	recordCalls(t, s, []store.Call{none, empty})

	// The listing is newest first, and the empty one reads back as none.
	asNone := empty
	asNone.DefinitionHash, asNone.ArgsFP, asNone.ResultFP = nil, nil, nil

	if diff := cmp.Diff([]store.Call{asNone, none}, listCalls(t, s, store.CallFilter{UserID: user, Limit: 10}), ignoreIDAndRepeats()); diff != "" {
		t.Errorf("ListCalls (-want +got):\n%s", diff)
	}
}

// testRecordCallRefusesAHashOrFingerprintOfTheWrongLength: a definition
// hash that is not 32 bytes, or an argument or result fingerprint that is
// not 16, is refused on both drivers, by the CHECKs on the three columns
// (design §5), and the refusal leaves no row. Each case is otherwise a
// whole call, so the refusal is its wrong value's, and each length is
// tried on both sides of the line, so the CHECK is an equality and not a
// bound.
func testRecordCallRefusesAHashOrFingerprintOfTheWrongLength(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)
	whole := store.Call{UserID: user, Connector: "linear", Tool: "create_issue",
		StartedAt: base, Duration: ms(95), Result: store.CallOK,
		Class: "write", DefinitionHash: hash32('1'), ArgsFP: fp16('a'), ResultFP: fp16('A')}
	recordCalls(t, s, []store.Call{whole})

	tests := []struct {
		name string
		set  func(c *store.Call)
	}{
		{"a 31-byte definition hash", func(c *store.Call) { c.DefinitionHash = bytes.Repeat([]byte{'1'}, 31) }},
		{"a 33-byte definition hash", func(c *store.Call) { c.DefinitionHash = bytes.Repeat([]byte{'1'}, 33) }},
		{"a 15-byte argument fingerprint", func(c *store.Call) { c.ArgsFP = bytes.Repeat([]byte{'a'}, 15) }},
		{"a 17-byte argument fingerprint", func(c *store.Call) { c.ArgsFP = bytes.Repeat([]byte{'a'}, 17) }},
		{"a 15-byte result fingerprint", func(c *store.Call) { c.ResultFP = bytes.Repeat([]byte{'A'}, 15) }},
		{"a 17-byte result fingerprint", func(c *store.Call) { c.ResultFP = bytes.Repeat([]byte{'A'}, 17) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := whole
			c.StartedAt = base.Add(time.Second)
			tt.set(&c)

			if err := s.RecordCall(ctx, c); err == nil {
				t.Errorf("RecordCall: err = nil, want an error")
			}

			// The log still holds only the whole call.
			if diff := cmp.Diff([]store.Call{whole}, listCalls(t, s, store.CallFilter{UserID: user, Limit: 10}), ignoreIDAndRepeats()); diff != "" {
				t.Errorf("ListCalls after the refusal (-want +got):\n%s", diff)
			}
		})
	}
}

func testListCallsFilters(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)
	calls := callsAt(user, base)
	recordCalls(t, s, calls)
	// Another user's calls are never listed.
	recordCalls(t, s, callsAt(unknownUser(t), base))

	tests := []struct {
		name   string
		filter store.CallFilter
		want   []store.Call
	}{
		{"since is inclusive", store.CallFilter{Since: base.Add(2 * time.Second), Limit: 10},
			[]store.Call{calls[8], calls[7], calls[6], calls[5], calls[4], calls[3], calls[2]}},
		{"errors only", store.CallFilter{ErrorsOnly: true, Limit: 10},
			[]store.Call{calls[8], calls[6], calls[4], calls[3], calls[2], calls[1]}},
		{"one connector", store.CallFilter{Connectors: []string{"linear"}, Limit: 10},
			[]store.Call{calls[8], calls[3], calls[0]}},
		{"two connectors", store.CallFilter{Connectors: []string{"github", "slack"}, Limit: 10},
			[]store.Call{calls[7], calls[6], calls[5], calls[4], calls[2], calls[1]}},
		{"one token", store.CallFilter{Tokens: []string{"nightly-triage"}, Limit: 10},
			[]store.Call{calls[5], calls[4], calls[2]}},
		{"two tokens", store.CallFilter{Tokens: []string{"nightly-triage", "default"}, Limit: 10},
			[]store.Call{calls[8], calls[7], calls[6], calls[5], calls[4], calls[2], calls[1], calls[0]}},
		{"a call with no token known matches no token", store.CallFilter{Tokens: []string{""}, Limit: 10}, nil},
		{"one tool by its qualified name", store.CallFilter{Tools: []string{"linear.search_issues"}, Limit: 10},
			[]store.Call{calls[3]}},
		{"two tools by their qualified names", store.CallFilter{Tools: []string{"slack.post_message", "linear.search_issues"}, Limit: 10},
			[]store.Call{calls[5], calls[4], calls[3], calls[2]}},
		{"a tool name without its connector matches nothing", store.CallFilter{Tools: []string{"search_issues"}, Limit: 10}, nil},
		{"one class", store.CallFilter{Classes: []string{"write"}, Limit: 10},
			[]store.Call{calls[7], calls[6]}},
		{"two classes", store.CallFilter{Classes: []string{"read", "destructive"}, Limit: 10},
			[]store.Call{calls[5], calls[4], calls[3], calls[2], calls[1]}},
		{"one chain", store.CallFilter{Chain: "chain-6", Limit: 10},
			[]store.Call{calls[7], calls[6]}},
		{"the chain of one round", store.CallFilter{Chain: "chain-4", Limit: 10},
			[]store.Call{calls[4]}},
		{"no chain", store.CallFilter{Chain: "chain-0", Limit: 10}, nil},
		{"limit keeps the newest", store.CallFilter{Limit: 2},
			[]store.Call{calls[8], calls[7]}},
		{"filters combine", store.CallFilter{Connectors: []string{"linear"}, ErrorsOnly: true, Limit: 10},
			[]store.Call{calls[8], calls[3]}},
		{"the audit filters combine with the others",
			store.CallFilter{Connectors: []string{"github"}, Tokens: []string{"default"}, Classes: []string{"read"}, ErrorsOnly: true, Limit: 10},
			[]store.Call{calls[1]}},
		{"nothing matches", store.CallFilter{Connectors: []string{"gmail"}, Limit: 10}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.filter
			f.UserID = user

			if diff := cmp.Diff(tt.want, listCalls(t, s, f), ignoreIDAndRepeats(), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("ListCalls (-want +got):\n%s", diff)
			}
		})
	}
}

func testListCallsRejectsNonPositiveLimit(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)

	for _, limit := range []int{0, -1} {
		if _, err := s.ListCalls(context.Background(), store.CallFilter{UserID: user, Limit: limit}); err == nil {
			t.Errorf("ListCalls(limit %d): err = nil, want an error", limit)
		}
	}
}

func testPruneCallsDeletesOnlyTheUsersOlderCalls(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	other := unknownUser(t)
	base := time.UnixMilli(1_762_000_000_000)
	calls := callsAt(user, base)
	recordCalls(t, s, calls)
	recordCalls(t, s, callsAt(other, base))

	// before is exclusive: the call at base+2s stays.
	n, err := s.PruneCalls(ctx, user, base.Add(2*time.Second))

	if err != nil {
		t.Fatalf("PruneCalls: %v", err)
	}

	if n != 2 {
		t.Errorf("PruneCalls deleted %d, want 2", n)
	}

	if diff := cmp.Diff([]store.Call{calls[8], calls[7], calls[6], calls[5], calls[4], calls[3], calls[2]},
		listCalls(t, s, store.CallFilter{UserID: user, Limit: 10}), ignoreIDAndRepeats()); diff != "" {
		t.Errorf("user's calls after prune (-want +got):\n%s", diff)
	}

	if got := listCalls(t, s, store.CallFilter{UserID: other, Limit: 10}); len(got) != 9 {
		t.Errorf("other user's calls after prune = %d, want 9", len(got))
	}
}

// repeatsAt returns the fixture calls of user for ListCalls's counts of
// matching requests (GLOSSARY: Matching requests), a second apart from
// base, oldest first. Each row's Repeats is the count an unfiltered listing
// must give it. RecordCall doesn't store it, so the fixture doubles as the
// expectation.
//
// Apart from calls[0] and calls[1], every call comes through the mcp door
// with the scoped token nightly's instance, and is dispatched and ok unless
// said otherwise.
//
//   - calls[0] and calls[1] count 0: logged before the audit columns, so
//     they have no key to group by, though they are the same tool and both
//     dispatched.
//   - calls[2] and calls[3] count 2: two matching dispatches, one tool, one
//     token instance, one argument fingerprint, and two chains. calls[3]
//     took 0 ms, which is still a dispatch.
//   - calls[4] counts 0: calls[2] sent again, but with no token instance
//     known, so it is in no group and adds to none.
//   - calls[5] counts 1: the same tool with other arguments.
//   - calls[6], calls[7] and calls[8] count 1 each: three rounds of one
//     chain, which counts once.
//   - calls[9] counts 0: held by the approval gate, so never dispatched.
//     calls[10] counts 1: the next call with those arguments, run on the
//     grant.
//   - calls[11] counts 1: calls[2] again, but with the token created again
//     under the revoked one's name, which is another instance.
//   - calls[12] and calls[13] count 2: two matching dispatches of which the
//     first failed, so only the errors filter parts them.
func repeatsAt(user string, base time.Time) []store.Call {
	const (
		nightly      = "nightly@1763000000000"
		nightlyAgain = "nightly@1764000000000"
		approval     = "a3f2c9"
		created      = "2026-12-19T09:41:07.123456789Z"
	)

	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Second) }

	// post is a call of slack.post_message with the nightly token's
	// instance and every grouping key. A nil d was never dispatched.
	post := func(i int, chain string, fp byte, d *time.Duration, result store.CallResult, repeats int) store.Call {
		c := store.Call{UserID: user, TokenName: "nightly", Connector: "slack", Tool: "post_message",
			Class: "destructive", Door: "mcp", TokenInstance: nightly, ArgsBytes: ptr(int64(89)), Round: ptr(1)}
		c.StartedAt, c.Chain, c.ArgsFP, c.Duration, c.Result, c.Repeats = at(i), chain, fp16(fp), d, result, repeats

		return c
	}

	round := func(i, n int, result store.CallResult) store.Call {
		return store.Call{UserID: user, Client: "claude-code", TokenName: "nightly", Connector: "github", Tool: "create_issue",
			StartedAt: at(i), Duration: ms(95), Result: result,
			Class: "write", Door: "mcp", TokenInstance: nightly, ArgsBytes: ptr(int64(55)), ArgsFP: fp16('f'), Chain: "chain-d",
			Round: &n, Repeats: 1}
	}

	// Held by the approval gate: never dispatched, and refused with its entry.
	held := post(9, "chain-e", 'g', nil, store.CallRejected, 0)
	held.Client, held.ErrorKind, held.ErrorCase = "claude-code", "approval", "pending"
	held.Approval, held.ApprovalCreated = approval, created
	held.ErrorText = "Approve a3f2c9 in the console, or with wayfindr approvals approve a3f2c9."

	// The next call with the same arguments, which spent the approval.
	granted := post(10, "chain-f", 'g', ms(180), store.CallOK, 1)
	granted.Client, granted.Approval, granted.ApprovalCreated = "claude-code", approval, created
	granted.ResultBytes = ptr(int64(5_212))

	noInstance := post(4, "chain-j", 'd', ms(140), store.CallOK, 0)
	noInstance.TokenInstance = ""

	reborn := post(11, "chain-g", 'd', ms(160), store.CallOK, 1)
	reborn.TokenInstance = nightlyAgain

	return []store.Call{
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: at(0), Duration: ms(412), Result: store.CallOK},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: at(1), Duration: ms(398), Result: store.CallOK},
		post(2, "chain-a", 'd', ms(120), store.CallOK, 2),
		post(3, "chain-b", 'd', ms(0), store.CallOK, 2),
		noInstance,
		post(5, "chain-c", 'e', ms(150), store.CallOK, 1),
		// Three rounds of one call that asked for input twice.
		round(6, 1, store.CallInputRequired),
		round(7, 2, store.CallInputRequired),
		round(8, 3, store.CallOK),
		held,
		granted,
		reborn,
		// Two matching dispatches, the first of which failed.
		{UserID: user, Client: "cursor", TokenName: "nightly", Connector: "linear", Tool: "create_issue",
			StartedAt: at(12), Duration: ms(30_000), Result: store.CallFailed, ErrorKind: "timeout",
			Class: "write", Door: "mcp", TokenInstance: nightly, ArgsBytes: ptr(int64(64)), ArgsFP: fp16('k'), Chain: "chain-h",
			Round: ptr(1), Repeats: 2},
		{UserID: user, Client: "cursor", TokenName: "nightly", Connector: "linear", Tool: "create_issue",
			StartedAt: at(13), Duration: ms(200), Result: store.CallOK,
			Class: "write", Door: "mcp", TokenInstance: nightly, ArgsBytes: ptr(int64(64)), ArgsFP: fp16('k'), Chain: "chain-i",
			Round: ptr(1), Repeats: 2},
	}
}

// listed is calls at the indexes, oldest first, as ListCalls lists them:
// newest first, each with the count its fixture gives it.
func listed(calls []store.Call, indexes ...int) []store.Call {
	out := make([]store.Call, 0, len(indexes))

	for _, i := range indexes {
		out = append(out, calls[i])
	}

	return reversed(out)
}

// testListCallsCountsMatchingRequests pins how ListCalls counts matching
// requests: distinct dispatched chains per user, token instance, connector,
// tool, and argument fingerprint. repeatsAt's rows and counts are the
// expectations. Another user's very same calls are in the log throughout,
// so a count that ignored the user would read double.
func testListCallsCountsMatchingRequests(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)
	calls := repeatsAt(user, base)
	recordCalls(t, s, calls)
	other := unknownUser(t)
	otherCalls := repeatsAt(other, base)
	recordCalls(t, s, otherCalls)

	if diff := cmp.Diff(reversed(calls), listCalls(t, s, store.CallFilter{UserID: user, Limit: 100}), ignoreID()); diff != "" {
		t.Fatalf("ListCalls (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff(reversed(otherCalls), listCalls(t, s, store.CallFilter{UserID: other, Limit: 100}), ignoreID()); diff != "" {
		t.Errorf("another user's ListCalls (-want +got):\n%s", diff)
	}

	// Only rows that count two or more pass: no refusal, no row without a
	// key, and nothing counted once.
	want := []store.Call{calls[13], calls[12], calls[3], calls[2]}

	if diff := cmp.Diff(want, listCalls(t, s, store.CallFilter{UserID: user, Repeats: true, Limit: 100}), ignoreID()); diff != "" {
		t.Errorf("ListCalls with repeats (-want +got):\n%s", diff)
	}
}

// testListCallsCountsAfterTheFiltersAndBeforeTheLimit: the other filters
// apply before the counts, so a filter that leaves one of two matching
// dispatches out leaves the other at 1, and the limit applies after them,
// so a listed row carries the count of the whole listing.
func testListCallsCountsAfterTheFiltersAndBeforeTheLimit(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)
	calls := repeatsAt(user, base)
	recordCalls(t, s, calls)

	// Since the third second: calls[3] is listed without calls[2], so it
	// counts 1.
	since := listed(calls, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
	since[len(since)-1].Repeats = 1

	// calls[12] is listed without calls[13], so it counts 1.
	failed := listed(calls, 6, 7, 9, 12)
	failed[0].Repeats = 1

	tests := []struct {
		name   string
		filter store.CallFilter
		want   []store.Call
	}{
		{"limit keeps the whole listing's count", store.CallFilter{Limit: 1}, listed(calls, 13)},
		{"repeats, then the limit", store.CallFilter{Repeats: true, Limit: 2}, listed(calls, 12, 13)},
		{"since", store.CallFilter{Since: base.Add(3 * time.Second), Limit: 100}, since},
		{"since, with repeats", store.CallFilter{Since: base.Add(3 * time.Second), Repeats: true, Limit: 100}, listed(calls, 12, 13)},
		{"errors only", store.CallFilter{ErrorsOnly: true, Limit: 100}, failed},
		{"errors only, with repeats", store.CallFilter{ErrorsOnly: true, Repeats: true, Limit: 100}, nil},
		{"chain", store.CallFilter{Chain: "chain-d", Limit: 100}, listed(calls, 6, 7, 8)},
		{"tool", store.CallFilter{Tools: []string{"linear.create_issue"}, Limit: 100}, listed(calls, 0, 1, 12, 13)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.filter
			f.UserID = user

			if diff := cmp.Diff(tt.want, listCalls(t, s, f), ignoreID(), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("ListCalls (-want +got):\n%s", diff)
			}
		})
	}
}

// testGetCallReturnsTheUsersCallByID: GetCall returns a recorded call with
// every column ListCalls returns, by its id and under any spelling of it,
// and ErrNotFound for the id of another user's call, for an id no call has,
// and for an id no call can have, so that none can be told from another.
func testGetCallReturnsTheUsersCallByID(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)
	calls := callsAt(user, base)
	recordCalls(t, s, calls)
	other := unknownUser(t)
	recordCalls(t, s, callsAt(other, base))

	// The listing is newest first, and the only way to learn each call's id.
	listed := listCalls(t, s, store.CallFilter{UserID: user, Limit: 10})

	if len(listed) != len(calls) {
		t.Fatalf("ListCalls listed %d calls, want %d", len(listed), len(calls))
	}

	for i, c := range listed {
		got, err := s.GetCall(ctx, user, c.ID)

		if err != nil {
			t.Fatalf("GetCall(%s): %v", c.ID, err)
		}

		want := calls[len(calls)-1-i]
		want.ID = c.ID

		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("GetCall(%s) (-want +got):\n%s", c.ID, diff)
		}
	}

	// The same call, under another spelling of its id.
	upper := strings.ToUpper(listed[0].ID)

	if _, err := s.GetCall(ctx, user, upper); err != nil {
		t.Errorf("GetCall(%s): %v, want the call", upper, err)
	}

	// Another user's call is not found, by the id its own listing gives.
	for _, c := range listCalls(t, s, store.CallFilter{UserID: other, Limit: 10}) {
		if got, err := s.GetCall(ctx, user, c.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("GetCall(another user's call %s) = %+v, %v; want ErrNotFound", c.ID, got, err)
		}
	}

	// An id no call has, an id no call can have, and no id at all.
	for _, id := range []string{unknownUser(t), "not-a-uuid", ""} {
		if got, err := s.GetCall(ctx, user, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("GetCall(%q) = %+v, %v; want ErrNotFound", id, got, err)
		}
	}
}

// capturedAt returns the fixture calls of user with captured payloads, a
// second apart from base, oldest first. Each carries the ID the gateway
// minted to seal against, and payloads that are stand-ins with a tag of
// their own, so a diff names the one that was lost or mixed up.
//
// calls[0] has both payloads, both cut at the cap. calls[1] keeps the
// arguments only, not cut, as a refusal after the lookup or an
// input_required call does: arguments to keep, and no result that came
// back. calls[2] keeps a result only, cut: no call of the gateway's makes
// one, but the store keeps a row as it finds it, and so must its prune.
// calls[3] was logged before capture: no payload, and not captured.
// calls[4], the newest, has both payloads, the arguments cut.
func capturedAt(t *testing.T, user string, base time.Time) []store.Call {
	t.Helper()

	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Second) }

	return []store.Call{
		{ID: newID(t), UserID: user, Client: "claude-code", TokenName: "default", TokenInstance: "default",
			Connector: "linear", Tool: "create_issue", StartedAt: at(0), Duration: ms(95), Result: store.CallOK,
			Class: "write", Door: "mcp",
			ArgsSealed: sealed('a'), ResultSealed: sealed('A'), ArgsCut: true, ResultCut: true, Captured: true},
		{ID: newID(t), UserID: user, Client: "claude-code", TokenName: "default", TokenInstance: "default",
			Connector: "linear", Tool: "create_issue", StartedAt: at(1), Result: store.CallRejected,
			ErrorKind: "invalid_arguments", ErrorCase: "schema_mismatch", Class: "write", Door: "mcp",
			ArgsSealed: sealed('b'), Captured: true},
		{ID: newID(t), UserID: user, Client: "cursor", TokenName: "default", TokenInstance: "default",
			Connector: "linear", Tool: "list_issues", StartedAt: at(2), Duration: ms(40), Result: store.CallOK,
			Class: "read", Door: "mcp",
			ResultSealed: sealed('C'), ResultCut: true, Captured: true},
		{ID: newID(t), UserID: user, Client: "cursor", TokenName: "default", TokenInstance: "default",
			Connector: "linear", Tool: "get_issue", StartedAt: at(3), Duration: ms(12), Result: store.CallOK,
			Class: "read", Door: "mcp"},
		{ID: newID(t), UserID: user, Client: "claude-code", TokenName: "default", TokenInstance: "default",
			Connector: "linear", Tool: "update_issue", StartedAt: at(4), Duration: ms(210), Result: store.CallOK,
			Class: "write", Door: "mcp",
			ArgsSealed: sealed('e'), ResultSealed: sealed('E'), ArgsCut: true, Captured: true},
	}
}

// testRecordCallKeepsASuppliedID: the gateway mints a call's ID when it
// seals a payload bound to the row, before the call is queued, so
// RecordCall stores a supplied ID instead of minting one. It is stored in
// the canonical spelling of its UUID, as Postgres stores a uuid, so the row
// is found by GetCall under any spelling of it. An ID no call can have is
// refused on both drivers, as a wrong-length fingerprint is, and leaves no
// row: GetCall parses an ID as a UUID, so it could never find a row stored
// under anything else.
func testRecordCallKeepsASuppliedID(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	call := store.Call{ID: newID(t), UserID: user, Connector: "linear", Tool: "create_issue",
		StartedAt: time.UnixMilli(1_762_000_000_000), Duration: ms(95), Result: store.CallOK, Class: "write", Door: "mcp"}

	// The same ID, spelled as a client might spell it back.
	supplied := call
	supplied.ID = strings.ToUpper(call.ID)
	recordCalls(t, s, []store.Call{supplied})

	// Stored as minted, and found under either spelling.
	for _, id := range []string{call.ID, supplied.ID} {
		if diff := cmp.Diff(call, getCall(t, s, user, id)); diff != "" {
			t.Errorf("GetCall(%s) (-want +got):\n%s", id, diff)
		}
	}

	bad := call
	bad.ID, bad.StartedAt = "not-a-uuid", call.StartedAt.Add(time.Second)

	if err := s.RecordCall(ctx, bad); err == nil {
		t.Errorf("RecordCall(ID %q): err = nil, want an error", bad.ID)
	}

	// The log still holds only the one call, under its canonical ID.
	if diff := cmp.Diff([]store.Call{call}, listCalls(t, s, store.CallFilter{UserID: user, Limit: 10})); diff != "" {
		t.Errorf("ListCalls after the refusal (-want +got):\n%s", diff)
	}
}

// testRecordCallKeepsAnUncapturedRowAsItWas: a row with no payload fields,
// as one logged before capture, round-trips as it was recorded: not
// captured, neither payload cut, and no payload, through GetCall as through
// ListCalls.
func testRecordCallKeepsAnUncapturedRowAsItWas(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)

	legacy := store.Call{ID: newID(t), UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
		StartedAt: time.UnixMilli(1_762_000_000_000), Duration: ms(412), Result: store.CallOK}
	recordCalls(t, s, []store.Call{legacy})

	if diff := cmp.Diff(legacy, getCall(t, s, user, legacy.ID)); diff != "" {
		t.Errorf("GetCall (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]store.Call{legacy}, listCalls(t, s, store.CallFilter{UserID: user, Limit: 1})); diff != "" {
		t.Errorf("ListCalls (-want +got):\n%s", diff)
	}
}

// testGetCallReturnsSealedPayloadsThatListCallsLeavesOut: GetCall returns
// each sealed payload byte for byte, with the cut flags and captured as
// they were set; it is the one read that returns a payload. ListCalls
// returns the same rows with both payloads nil and the flags as they are.
func testGetCallReturnsSealedPayloadsThatListCallsLeavesOut(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	calls := capturedAt(t, user, time.UnixMilli(1_762_000_000_000))
	recordCalls(t, s, calls)

	for _, c := range calls {
		if diff := cmp.Diff(c, getCall(t, s, user, c.ID)); diff != "" {
			t.Errorf("GetCall(%s) (-want +got):\n%s", c.ID, diff)
		}
	}

	// The listing is newest first, and carries no payload.
	want := reversed(calls)

	for i := range want {
		want[i].ArgsSealed, want[i].ResultSealed = nil, nil
	}

	if diff := cmp.Diff(want, listCalls(t, s, store.CallFilter{UserID: user, Limit: 10})); diff != "" {
		t.Errorf("ListCalls (-want +got):\n%s", diff)
	}
}

// testGetCallTellsSealedEmptyArgumentsFromNone: a captured call that sent
// no arguments has a sealed empty value, not NULL: sealing always adds a
// version byte, a nonce, and a tag, so a sealed value is never zero bytes
// long. It round-trips as that value, so a reader tells a call that had no
// arguments from one whose payload is gone. After the prune the column is
// NULL, with captured still set.
func testGetCallTellsSealedEmptyArgumentsFromNone(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	base := time.UnixMilli(1_762_000_000_000)

	// The least a sealed value can be: a version byte, a nonce, and a tag.
	noArguments := bytes.Repeat([]byte{0x7f}, 29)

	call := store.Call{ID: newID(t), UserID: user, Connector: "linear", Tool: "list_issues",
		StartedAt: base, Duration: ms(30), Result: store.CallOK, Class: "read", Door: "mcp",
		ArgsSealed: noArguments, Captured: true}
	recordCalls(t, s, []store.Call{call})

	if diff := cmp.Diff(call, getCall(t, s, user, call.ID)); diff != "" {
		t.Fatalf("GetCall (-want +got):\n%s", diff)
	}

	n, err := s.PruneCallPayloads(ctx, user, base.Add(time.Second))

	if err != nil {
		t.Fatalf("PruneCallPayloads: %v", err)
	}

	if n != 1 {
		t.Errorf("PruneCallPayloads changed %d rows, want 1", n)
	}

	// Gone, which is NULL and not what no arguments stored; still captured.
	want := call
	want.ArgsSealed = nil

	if diff := cmp.Diff(want, getCall(t, s, user, call.ID)); diff != "" {
		t.Errorf("GetCall after the prune (-want +got):\n%s", diff)
	}
}

// testPruneCallPayloadsClearsOnlyTheUsersOlderPayloads: the prune clears
// both payloads of the user's calls that started before the cutoff, and
// nothing else. It keeps captured and the cut flags, so a pruned row still
// says it was captured, and cut. It counts only the rows it changed: a row
// in range that holds no payload is not counted, and a second prune over
// the same rows reports 0. A newer call keeps its payloads, and so does
// every call of another user.
func testPruneCallPayloadsClearsOnlyTheUsersOlderPayloads(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	other := unknownUser(t)
	base := time.UnixMilli(1_762_000_000_000)
	calls := capturedAt(t, user, base)
	recordCalls(t, s, calls)
	otherCalls := capturedAt(t, other, base)
	recordCalls(t, s, otherCalls)

	// before is exclusive: calls[4], at base+4s, stays. calls[0] to
	// calls[3] are in range, and calls[3] holds no payload.
	before := base.Add(4 * time.Second)

	n, err := s.PruneCallPayloads(ctx, user, before)

	if err != nil {
		t.Fatalf("PruneCallPayloads: %v", err)
	}

	if n != 3 {
		t.Errorf("PruneCallPayloads changed %d rows, want 3", n)
	}

	// Both payloads gone from the three, and nothing else changed.
	want := slices.Clone(calls)

	for _, i := range []int{0, 1, 2} {
		want[i].ArgsSealed, want[i].ResultSealed = nil, nil
	}

	for _, c := range want {
		if diff := cmp.Diff(c, getCall(t, s, user, c.ID)); diff != "" {
			t.Errorf("GetCall(%s) after the prune (-want +got):\n%s", c.ID, diff)
		}
	}

	// The listing agrees: captured and the cut flags as they were. It
	// carries no payload, as never, not even calls[4]'s, which the prune
	// left in the row.
	wantListed := reversed(want)

	for i := range wantListed {
		wantListed[i].ArgsSealed, wantListed[i].ResultSealed = nil, nil
	}

	if diff := cmp.Diff(wantListed, listCalls(t, s, store.CallFilter{UserID: user, Limit: 10})); diff != "" {
		t.Errorf("ListCalls after the prune (-want +got):\n%s", diff)
	}

	// Another user's calls are untouched, payloads and all.
	for _, c := range otherCalls {
		if diff := cmp.Diff(c, getCall(t, s, other, c.ID)); diff != "" {
			t.Errorf("another user's GetCall(%s) after the prune (-want +got):\n%s", c.ID, diff)
		}
	}

	// A second prune over the same rows changes none.
	if n, err := s.PruneCallPayloads(ctx, user, before); err != nil {
		t.Fatalf("second PruneCallPayloads: %v", err)
	} else if n != 0 {
		t.Errorf("second PruneCallPayloads changed %d rows, want 0", n)
	}
}

package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
)

func durationMS(n int64) *time.Duration {
	d := time.Duration(n) * time.Millisecond

	return &d
}

func size(n int64) *int64 { return &n }

func round(n int) *int { return &n }

// recordFixtureCalls stores three legacy calls a minute apart, from base
// on, oldest first: an ok call, a rejected one, and a failed one. Each has
// none of the audit fields, so the wire shows which of them stay absent. It
// returns them with the ids the store minted.
func recordFixtureCalls(t *testing.T, st store.Store, user string, base time.Time) []store.Call {
	t.Helper()

	return recordWithIDs(t, st, []store.Call{
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: base, Duration: durationMS(412), Result: store.CallOK, ResultBytes: size(312)},
		{UserID: user, Connector: "github", Tool: "get_file", StartedAt: base.Add(time.Minute),
			Result: store.CallRejected, ErrorKind: "invalid_arguments", ErrorCase: "schema_mismatch"},
		{UserID: user, Client: "cursor", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message", StartedAt: base.Add(2 * time.Minute),
			Duration: durationMS(30_000), Result: store.CallFailed, ErrorKind: "timeout"},
	})
}

// auditCalls are the calls the audit fields are tested with, a minute apart
// from base on, oldest first:
//
//   - calls[0] was logged before the audit columns: an ok call with a
//     duration and a result size, and nothing else.
//   - calls[1] and calls[2] are two matching requests (GLOSSARY: Matching
//     requests) of slack.post_message with the nightly-triage token: the
//     first run on an approval grant through /mcp, the second through the
//     admin door, which took 0 ms and ended tool_error. The second has
//     every field the first has but a profile, a result fingerprint, and
//     the approval.
//   - calls[3] was held by the approval gate, so it was never dispatched
//     and has no duration: it was refused with its entry. calls[4] is the
//     same call, run on that grant.
//   - calls[5], calls[6] and calls[7] are three rounds of one call through
//     the admin door, the first two asking the client for input.
//   - calls[8] sent no arguments: its size is 0, which the wire keeps, and
//     it has a fingerprint as any call has.
//
// So a listing counts calls[1] and calls[2] at 2, calls[4] to calls[8] at
// 1, and the rest at 0.
func auditCalls(user string, base time.Time) []store.Call {
	const instance = "nightly-triage@1763000000000"

	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	definition := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
	fp := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

	return []store.Call{
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "create_issue",
			StartedAt: at(0), Duration: durationMS(412), Result: store.CallOK, ResultBytes: size(312)},
		{UserID: user, Client: "claude-code", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message",
			StartedAt: at(1), Duration: durationMS(180), Result: store.CallOK, ResultBytes: size(5_212),
			Class: "destructive", DefinitionHash: definition(0x22), Profile: "work", TokenInstance: instance, Door: "mcp",
			ArgsBytes: size(89), ArgsFP: fp(0xdd), ResultFP: fp(0xee), Chain: "chain-1", Round: round(1),
			Approval: "a3f2c9", ApprovalCreated: "2026-12-19T09:41:07.123456789Z"},
		{UserID: user, Client: "wayfindr-cli", TokenName: "nightly-triage", Connector: "slack", Tool: "post_message",
			StartedAt: at(2), Duration: durationMS(0), Result: store.CallToolError,
			ErrorText: "channel not found", ResultBytes: size(118),
			Class: "destructive", DefinitionHash: definition(0x22), TokenInstance: instance, Door: "admin",
			ArgsBytes: size(89), ArgsFP: fp(0xdd), Chain: "chain-2", Round: round(1)},
		{UserID: user, Client: "claude-code", TokenName: "nightly-triage", Connector: "github", Tool: "create_issue",
			StartedAt: at(3), Result: store.CallRejected, ErrorKind: "approval", ErrorCase: "pending",
			ErrorText: "Approve b7c1e0 in the console, or with wayfindr approvals approve b7c1e0.",
			Class:     "write", DefinitionHash: definition(0x33), TokenInstance: instance, Door: "mcp",
			ArgsBytes: size(55), ArgsFP: fp(0xcc), Chain: "chain-3", Round: round(1),
			Approval: "b7c1e0", ApprovalCreated: "2026-12-19T10:02:03.000000001Z"},
		{UserID: user, Client: "claude-code", TokenName: "nightly-triage", Connector: "github", Tool: "create_issue",
			StartedAt: at(4), Duration: durationMS(310), Result: store.CallOK, ResultBytes: size(40_961),
			Class: "write", DefinitionHash: definition(0x33), TokenInstance: instance, Door: "mcp",
			ArgsBytes: size(55), ArgsFP: fp(0xcc), ResultFP: fp(0xff), Chain: "chain-4", Round: round(1),
			Approval: "b7c1e0", ApprovalCreated: "2026-12-19T10:02:03.000000001Z"},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(5), Duration: durationMS(95), Result: store.CallInputRequired,
			Class: "write", DefinitionHash: definition(0x33), TokenInstance: "default", Door: "admin",
			ArgsBytes: size(71), ArgsFP: fp(0x0b), Chain: "chain-5", Round: round(1)},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(6), Duration: durationMS(120), Result: store.CallInputRequired,
			Class: "write", DefinitionHash: definition(0x33), TokenInstance: "default", Door: "admin",
			ArgsBytes: size(71), ArgsFP: fp(0x0b), Chain: "chain-5", Round: round(2)},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(7), Duration: durationMS(310), Result: store.CallOK, ResultBytes: size(40_961),
			Class: "write", DefinitionHash: definition(0x33), TokenInstance: "default", Door: "admin",
			ArgsBytes: size(71), ArgsFP: fp(0x0b), ResultFP: fp(0xff), Chain: "chain-5", Round: round(3)},
		{UserID: user, Client: "cursor", TokenName: "default", Connector: "linear", Tool: "list_issues",
			StartedAt: at(8), Duration: durationMS(38), Result: store.CallOK, ResultBytes: size(2_048),
			Class: "read", DefinitionHash: definition(0x44), TokenInstance: "default", Door: "mcp",
			ArgsBytes: size(0), ArgsFP: fp(0x11), ResultFP: fp(0x22), Chain: "chain-6", Round: round(1)},
	}
}

// recordWithIDs stores calls and returns them with the id the store minted
// for each, still oldest first.
func recordWithIDs(t *testing.T, st store.Store, calls []store.Call) []store.Call {
	t.Helper()

	for _, c := range calls {
		if err := st.RecordCall(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}

	listed, err := st.ListCalls(t.Context(), store.CallFilter{UserID: calls[0].UserID, Limit: len(calls)})

	if err != nil {
		t.Fatal(err)
	}

	if len(listed) != len(calls) {
		t.Fatalf("ListCalls listed %d calls, want %d", len(listed), len(calls))
	}

	// The listing is newest first.
	for i := range calls {
		calls[i].ID = listed[len(listed)-1-i].ID
	}

	return calls
}

// numbers maps each call's id to its place in its fixture, counted from 1
// at the oldest.
func numbers(calls []store.Call) map[string]int {
	m := make(map[string]int, len(calls))

	for i, c := range calls {
		m[c.ID] = i + 1
	}

	return m
}

// places are the listed calls' places in their fixture, newest first.
func places(t *testing.T, ids map[string]int, calls []admin.Call) []int {
	t.Helper()

	out := make([]int, 0, len(calls))

	for _, c := range calls {
		n, ok := ids[c.ID]

		if !ok {
			t.Fatalf("admin API listed call %q, which the fixture never recorded", c.ID)
		}

		out = append(out, n)
	}

	return out
}

// standIn is the id a golden shows in place of the one the store minted at
// random for the n-th call of a fixture, counted from its oldest: a UUID
// like the real ones, but pinned.
func standIn(n int) string {
	return fmt.Sprintf("0193f0c5-6b2e-7000-8000-%012x", n)
}

// withStandIns is a response body indented as the goldens are, with each
// of calls' ids replaced by its stand-in: the store mints ids at random, so
// a golden pins every byte but them.
func withStandIns(t *testing.T, body []byte, calls []store.Call) string {
	t.Helper()

	var indented bytes.Buffer

	if err := json.Indent(&indented, body, "", "  "); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, body)
	}

	got := indented.String()

	for i, c := range calls {
		got = strings.ReplaceAll(got, strconv.Quote(c.ID), strconv.Quote(standIn(i+1)))
	}

	return got
}

func golden(t *testing.T, name string) string {
	t.Helper()

	want, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: a golden's file name, written at each call

	if err != nil {
		t.Fatal(err)
	}

	return string(want)
}

func get(t *testing.T, srv interface{ Client() *http.Client }, url string) (int, []byte) {
	t.Helper()
	code, _, body := getWithHeaders(t, srv, url)

	return code, body
}

func getWithHeaders(t *testing.T, srv interface{ Client() *http.Client }, url string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)

	if err != nil {
		t.Fatal(err)
	}

	resp, err := srv.Client().Do(req)

	if err != nil {
		t.Fatal(err)
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, resp.Header, body
}

func TestCallsListsTheCallLogNewestFirst(t *testing.T) {
	st, user := newStore(t)
	// A zone other than UTC: the response normalises every time to UTC.
	base := time.Date(2026, 11, 8, 11, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	calls := recordFixtureCalls(t, st, user, base)
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.CallRetention = func() time.Duration { return 720 * time.Hour }
	c, srv := serve(t, opts)

	// The JSON shape is a public contract (`wayfindr calls --json`), so the
	// wire is pinned byte for byte. The ids are the store's: each is a
	// UUIDv7, and the golden shows a stand-in in its place.
	code, body := get(t, srv, srv.URL+"/admin/calls")

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls = %d, want 200; body: %s", code, body)
	}

	for _, call := range calls {
		if id, err := uuid.Parse(call.ID); err != nil || id.Version() != 7 {
			t.Errorf("listed id %q is not a UUIDv7 (err %v)", call.ID, err)
		}
	}

	if diff := cmp.Diff(golden(t, "calls.json"), withStandIns(t, body, calls)); diff != "" {
		t.Errorf("response differs from testdata/calls.json (-want +got):\n%s", diff)
	}

	// The client reads the same contract back.
	var want admin.Calls

	if err := json.Unmarshal([]byte(golden(t, "calls.json")), &want); err != nil {
		t.Fatal(err)
	}

	got, err := c.Calls(t.Context(), admin.CallsQuery{})

	if err != nil {
		t.Fatalf("Client.Calls: %v", err)
	}

	for i := range got.Calls {
		got.Calls[i].ID = standIn(len(calls) - i)
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Client.Calls (-want +got):\n%s", diff)
	}
}

// TestCallsListsTheAuditFields pins the wire for every field a call gained
// (ADR 0014, amended): each present on a call that has it, absent on one
// that has none, with the count of matching requests on the two that match,
// and a size of 0 kept, as a call that sent no arguments has.
func TestCallsListsTheAuditFields(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	c, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls")

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls = %d, want 200; body: %s", code, body)
	}

	if diff := cmp.Diff(golden(t, "calls_audit.json"), withStandIns(t, body, calls)); diff != "" {
		t.Errorf("response differs from testdata/calls_audit.json (-want +got):\n%s", diff)
	}

	// The client reads the size back as the daemon sent it: a number on
	// every call logged since the size was recorded, 0 on the one that sent
	// no arguments, and none on the legacy row.
	res, err := c.Calls(t.Context(), admin.CallsQuery{})

	if err != nil {
		t.Fatalf("Client.Calls: %v", err)
	}

	ids := numbers(calls)
	sizes := map[int]string{}

	for _, call := range res.Calls {
		sizes[ids[call.ID]] = sizeOrNone(call.ArgsBytes)
	}

	want := map[int]string{1: "none", 2: "89", 3: "89", 4: "55", 5: "55", 6: "71", 7: "71", 8: "71", 9: "0"}

	if diff := cmp.Diff(want, sizes); diff != "" {
		t.Errorf("args_bytes, by place in the fixture (-want +got):\n%s", diff)
	}
}

// sizeOrNone words a size as the client read it: the number, or none.
func sizeOrNone(n *int64) string {
	if n == nil {
		return "none"
	}

	return strconv.Itoa(int(*n))
}

func TestCallsClientSendsEveryFilter(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	recordFixtureCalls(t, st, user, base)
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	tests := []struct {
		name  string
		query admin.CallsQuery
		want  []string // tools, newest first
	}{
		{"all", admin.CallsQuery{}, []string{"post_message", "get_file", "create_issue"}},
		{"since", admin.CallsQuery{Since: base.Add(time.Minute)}, []string{"post_message", "get_file"}},
		{"errors only", admin.CallsQuery{ErrorsOnly: true}, []string{"post_message", "get_file"}},
		{"connectors", admin.CallsQuery{Connectors: []string{"linear", "slack"}}, []string{"post_message", "create_issue"}},
		{"limit", admin.CallsQuery{Limit: 1}, []string{"post_message"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := c.Calls(t.Context(), tt.query)

			if err != nil {
				t.Fatalf("Client.Calls: %v", err)
			}

			var got []string

			for _, call := range res.Calls {
				got = append(got, call.Tool)
			}

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("tools (-want +got):\n%s", diff)
			}
		})
	}
}

// TestCallsClientSendsTheAuditFilters: the client sends each audit filter,
// and the wire applies it. The places are those of auditCalls, newest
// first; the count of matching requests is the filter's and the row's.
func TestCallsClientSendsTheAuditFilters(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	ids := numbers(calls)
	c, _ := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	tests := []struct {
		name  string
		query admin.CallsQuery
		want  []int
	}{
		{"one token", admin.CallsQuery{Tokens: []string{"nightly-triage"}}, []int{5, 4, 3, 2}},
		{"two tokens", admin.CallsQuery{Tokens: []string{"nightly-triage", "default"}}, []int{9, 8, 7, 6, 5, 4, 3, 2, 1}},
		{"one tool", admin.CallsQuery{Tools: []string{"slack.post_message"}}, []int{3, 2}},
		{"two tools", admin.CallsQuery{Tools: []string{"slack.post_message", "linear.create_issue"}}, []int{3, 2, 1}},
		{"a tool name with more than one dot", admin.CallsQuery{Tools: []string{"github.create.issue"}}, nil},
		{"one class", admin.CallsQuery{Classes: []string{"destructive"}}, []int{3, 2}},
		{"two classes", admin.CallsQuery{Classes: []string{"read", "destructive"}}, []int{9, 3, 2}},
		{"chain", admin.CallsQuery{Chain: "chain-5"}, []int{8, 7, 6}},
		{"repeats", admin.CallsQuery{Repeats: true}, []int{3, 2}},
		{"repeats with another filter", admin.CallsQuery{Repeats: true, Classes: []string{"write"}}, nil},
		{"repeats off", admin.CallsQuery{Repeats: false}, []int{9, 8, 7, 6, 5, 4, 3, 2, 1}},
		{"with the older filters", admin.CallsQuery{Tokens: []string{"nightly-triage"}, Tools: []string{"github.create_issue"},
			Chain: "chain-4", Repeats: true}, nil},
		{"limit", admin.CallsQuery{Tokens: []string{"nightly-triage"}, Limit: 2}, []int{5, 4}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := c.Calls(t.Context(), tt.query)

			if err != nil {
				t.Fatalf("Client.Calls: %v", err)
			}

			if diff := cmp.Diff(tt.want, places(t, ids, res.Calls), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("calls, by their place in the fixture (-want +got):\n%s", diff)
			}
		})
	}

	// The count is the listing's: the two matching requests read 2, the
	// calls dispatched once read 1, and a refusal or a legacy row reads 0.
	res, err := c.Calls(t.Context(), admin.CallsQuery{})

	if err != nil {
		t.Fatalf("Client.Calls: %v", err)
	}

	counts := map[int]int{}

	for _, call := range res.Calls {
		counts[ids[call.ID]] = call.Repeats
	}

	if diff := cmp.Diff(map[int]int{1: 0, 2: 2, 3: 2, 4: 0, 5: 1, 6: 1, 7: 1, 8: 1, 9: 1}, counts); diff != "" {
		t.Errorf("repeats, by place in the fixture (-want +got):\n%s", diff)
	}
}

func TestCallsReportsTheLogOffWithAnEmptyArray(t *testing.T) {
	st, user := newStore(t)
	// No CallRetention: the call log is off.
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))
	code, body := get(t, srv, srv.URL+"/admin/calls")

	if want := `{"retention":"0s","calls":[]}`; code != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Errorf("GET /admin/calls = %d %s, want 200 %s", code, body, want)
	}
}

func TestCallsRefusesAMalformedQuery(t *testing.T) {
	st, user := newStore(t)
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	for _, query := range []string{
		"since=yesterday",
		"errors=maybe",
		"limit=0",
		"limit=1001",
		"limit=ten",
		"tool=post_message",
		"tool=",
		"class=readwrite",
		"class=@read",
		"class=",
		"repeats=maybe",
		"repeats=2",
	} {
		t.Run(query, func(t *testing.T) {
			if code, body := get(t, srv, srv.URL+"/admin/calls?"+query); code != http.StatusBadRequest {
				t.Errorf("GET /admin/calls?%s = %d %s, want 400", query, code, body)
			}
		})
	}
}

// TestCallDetailShowsTheChainOldestFirst follows an id from the list to the
// detail of its call: the call's fields at the top level, as the list
// renders them, and its rounds, oldest first, the call among them and no
// count on any of them.
func TestCallDetailShowsTheChainOldestFirst(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	ids := numbers(calls)
	c, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	// The list leads to the middle round of the three.
	list, err := c.Calls(t.Context(), admin.CallsQuery{Chain: "chain-5"})

	if err != nil {
		t.Fatalf("Client.Calls: %v", err)
	}

	if diff := cmp.Diff([]int{8, 7, 6}, places(t, ids, list.Calls)); diff != "" {
		t.Fatalf("the chain's calls, newest first (-want +got):\n%s", diff)
	}

	id := list.Calls[1].ID

	code, body := get(t, srv, srv.URL+"/admin/calls/"+id)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	if diff := cmp.Diff(golden(t, "call_detail.json"), withStandIns(t, body, calls)); diff != "" {
		t.Errorf("response differs from testdata/call_detail.json (-want +got):\n%s", diff)
	}

	// The client reads the same contract back.
	var want admin.CallDetail

	if err := json.Unmarshal([]byte(golden(t, "call_detail.json")), &want); err != nil {
		t.Fatal(err)
	}

	got, err := c.CallDetail(t.Context(), id)

	if err != nil {
		t.Fatalf("Client.CallDetail: %v", err)
	}

	if got.ID != id || len(got.Rounds) != 3 {
		t.Fatalf("Client.CallDetail = id %q with %d rounds, want the listed id with 3", got.ID, len(got.Rounds))
	}

	got.ID, got.Rounds[0].ID, got.Rounds[1].ID, got.Rounds[2].ID = standIn(7), standIn(6), standIn(7), standIn(8)

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Client.CallDetail (-want +got):\n%s", diff)
	}
}

// TestCallDetailOfALegacyCallListsItAlone: a call logged before the audit
// columns has none of their fields and no chain, so its detail lists just
// itself.
func TestCallDetailOfALegacyCallListsItAlone(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	id := strconv.Quote(standIn(1))
	want := `{
  "id": ` + id + `,
  "started_at": "2026-11-08T09:00:00Z",
  "client": "claude-code",
  "token_name": "default",
  "connector": "linear",
  "tool": "create_issue",
  "duration_ms": 412,
  "result": "ok",
  "result_bytes": 312,
  "capture": "off",
  "rounds": [
    {
      "id": ` + id + `,
      "started_at": "2026-11-08T09:00:00Z",
      "client": "claude-code",
      "token_name": "default",
      "connector": "linear",
      "tool": "create_issue",
      "duration_ms": 412,
      "result": "ok",
      "result_bytes": 312
    }
  ],
  "definition": {
    "state": "none"
  }
}
`

	if diff := cmp.Diff(want, withStandIns(t, body, calls)); diff != "" {
		t.Errorf("response (-want +got):\n%s", diff)
	}
}

// TestCallDetailIs404ForACallTheUserDoesNotHave: an id no call has and the
// id of another user's call get the same 404, so one can't be told from the
// other, and so does an id no call can have. The client maps each to
// ErrNoCall, keeping the daemon's message.
func TestCallDetailIs404ForACallTheUserDoesNotHave(t *testing.T) {
	st, user := newStore(t)
	recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	// Another user's call: the log holds one per user.
	another := recordWithIDs(t, st, auditCalls(uuid.NewString(), time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))[0]
	c, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	for name, id := range map[string]string{
		"an id no call has":      uuid.NewString(),
		"another user's":         another.ID,
		"an id no call can have": "not-a-uuid",
	} {
		t.Run(name, func(t *testing.T) {
			code, body := get(t, srv, srv.URL+"/admin/calls/"+id)

			want := fmt.Sprintf("no call %.64q in the call log: it was pruned, or never existed\n", id)

			if code != http.StatusNotFound || string(body) != want {
				t.Errorf("GET /admin/calls/{id} = %d %q, want 404 %q", code, body, want)
			}

			got, err := c.CallDetail(t.Context(), id)

			if !errors.Is(err, admin.ErrNoCall) {
				t.Fatalf("Client.CallDetail = %+v, %v; want an error errors.Is sees as ErrNoCall", got, err)
			}

			if ae := (*admin.APIError)(nil); !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
				t.Errorf("Client.CallDetail's error is no *APIError with status 404: %v", err)
			}

			// The daemon's sentence is the error's: the sentinel adds no
			// words of its own.
			if err.Error() != strings.TrimSpace(want) {
				t.Errorf("Client.CallDetail's error says %q, want the daemon's %q", err, strings.TrimSpace(want))
			}
		})
	}
}

// brokenCalls is a store whose call log can't be read.
type brokenCalls struct{ store.Store }

func (brokenCalls) ListCalls(context.Context, store.CallFilter) ([]store.Call, error) {
	return nil, errors.New("boom")
}

func (brokenCalls) GetCall(context.Context, string, string) (store.Call, error) {
	return store.Call{}, errors.New("boom")
}

// unlistableCalls is a store whose listings fail; one call still reads.
type unlistableCalls struct{ store.Store }

func (unlistableCalls) ListCalls(context.Context, store.CallFilter) ([]store.Call, error) {
	return nil, errors.New("boom")
}

// TestCallRoutesFailWith500: a store failure is a fixed 500, on the list
// and on the detail alike, and the reason goes to the log alone.
func TestCallRoutesFailWith500(t *testing.T) {
	st, user := newStore(t)
	c, srv := serve(t, options(t, brokenCalls{st}, user, &fakeUpstreams{}, admin.ConfigState{}))

	for _, path := range []string{"/admin/calls", "/admin/calls/" + uuid.NewString()} {
		code, body := get(t, srv, srv.URL+path)

		if want := "call log unavailable; see the daemon log\n"; code != http.StatusInternalServerError || string(body) != want {
			t.Errorf("GET %s = %d %q, want 500 %q", path, code, body, want)
		}
	}

	if _, err := c.Calls(t.Context(), admin.CallsQuery{}); statusOf(err) != http.StatusInternalServerError {
		t.Errorf("Client.Calls = %v, want 500", err)
	}

	if _, err := c.CallDetail(t.Context(), uuid.NewString()); statusOf(err) != http.StatusInternalServerError || errors.Is(err, admin.ErrNoCall) {
		t.Errorf("Client.CallDetail = %v, want 500 and not ErrNoCall", err)
	}
}

// TestCallDetailNeedsTheRoundsToList: a detail whose chain can't be listed
// is a 500 rather than half a chain. A call with no chain lists nothing, so
// it needs no listing.
func TestCallDetailNeedsTheRoundsToList(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, auditCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	_, srv := serve(t, options(t, unlistableCalls{st}, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[6].ID)

	if want := "call log unavailable; see the daemon log\n"; code != http.StatusInternalServerError || string(body) != want {
		t.Errorf("GET /admin/calls/{id} of a chained call = %d %q, want 500 %q", code, body, want)
	}

	if code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[0].ID); code != http.StatusOK {
		t.Errorf("GET /admin/calls/{id} of a legacy call = %d %q, want 200", code, body)
	}
}

// lockedBuffer is a bytes.Buffer safe for concurrent writes, for a route's
// log, as the gateway's tests keep theirs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.String()
}

// fakeOpener stands in for the daemon's payload opener (ADR 0026): it
// answers with fixed plaintexts whatever sealed bytes a row holds, or with
// its error, and records the id of each call it was handed, since the
// detail route must open the requested row and no other.
type fakeOpener struct {
	mu    sync.Mutex
	ids   []string
	args  string
	res   string
	fails error
}

func (f *fakeOpener) open(c store.Call) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, c.ID)

	if f.fails != nil {
		return nil, nil, f.fails
	}

	return []byte(f.args), []byte(f.res), nil
}

// opened is the ids open was called with, in order.
func (f *fakeOpener) opened() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.ids)
}

// sealed is a row's sealed payload bytes as the store holds them: opaque,
// and never empty, so a captured call that stored none reads as a nil.
func sealed(b byte) []byte { return bytes.Repeat([]byte{b}, 48) }

// capturedCalls are, a minute apart from base on, oldest first, the rows
// capture keeps (ADR 0026):
//
//   - captured[0] was never captured, as every row of auditCalls was.
//   - captured[1] keeps both payloads, whole.
//   - captured[2] keeps both, cut at capture_max_bytes: a prefix each.
//   - captured[3] was refused before it ran, so it kept its arguments alone.
//   - captured[4] sent no arguments, so it kept a result alone.
//   - captured[5] and captured[6] were captured, then pruned: Captured
//     outlives the payloads, and the cut flag outlives the pruning.
//
// None of the plaintext is in the rows: the fake opener holds it.
func capturedCalls(user string, base time.Time) []store.Call {
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	definition := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
	fp := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

	return []store.Call{
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "list_issues",
			StartedAt: at(0), Duration: durationMS(38), Result: store.CallOK, ResultBytes: size(2_048)},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(1), Duration: durationMS(310), Result: store.CallOK, ResultBytes: size(40_961),
			Class: "write", DefinitionHash: definition(0x33), Door: "mcp",
			ArgsBytes: size(55), ArgsFP: fp(0xcc), ResultFP: fp(0xff), Chain: "chain-1", Round: round(1),
			Captured: true, ArgsSealed: sealed(0xa1), ResultSealed: sealed(0xb2)},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "slack", Tool: "post_message",
			StartedAt: at(2), Duration: durationMS(180), Result: store.CallOK, ResultBytes: size(65_537),
			Class: "destructive", DefinitionHash: definition(0x22), Door: "mcp",
			ArgsBytes: size(65_000), ArgsFP: fp(0xdd), ResultFP: fp(0xee), Chain: "chain-2", Round: round(1),
			Captured: true, ArgsCut: true, ResultCut: true, ArgsSealed: sealed(0xc3), ResultSealed: sealed(0xd4)},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(3), Result: store.CallRejected, ErrorKind: "approval", ErrorCase: "expired",
			ErrorText: "No one approved b7c1e0 in time.",
			Class:     "write", DefinitionHash: definition(0x33), Door: "mcp",
			ArgsBytes: size(55), ArgsFP: fp(0xcc), Chain: "chain-3", Round: round(1),
			Captured: true, ArgsSealed: sealed(0xe5)},
		{UserID: user, Client: "cursor", TokenName: "default", Connector: "linear", Tool: "list_issues",
			StartedAt: at(4), Duration: durationMS(41), Result: store.CallOK, ResultBytes: size(2_048),
			Class: "read", DefinitionHash: definition(0x44), Door: "mcp",
			ArgsBytes: size(0), ArgsFP: fp(0x11), ResultFP: fp(0x22), Chain: "chain-4", Round: round(1),
			Captured: true, ResultSealed: sealed(0xf6)},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "list_issues",
			StartedAt: at(5), Duration: durationMS(38), Result: store.CallOK, ResultBytes: size(2_048),
			Class: "read", DefinitionHash: definition(0x44), Door: "mcp",
			ArgsBytes: size(17), ArgsFP: fp(0x33), ResultFP: fp(0x44), Chain: "chain-5", Round: round(1),
			Captured: true, ArgsCut: true},
		{UserID: user, Client: "claude-code", TokenName: "default", Connector: "linear", Tool: "list_issues",
			StartedAt: at(6), Duration: durationMS(38), Result: store.CallOK, ResultBytes: size(2_048),
			Class: "read", DefinitionHash: definition(0x44), Door: "mcp",
			ArgsBytes: size(17), ArgsFP: fp(0x33), ResultFP: fp(0x44), Chain: "chain-6", Round: round(1),
			Captured: true, ResultCut: true},
	}
}

// capturedChain is the three captured rounds of one chain (GLOSSARY:
// Chain), a minute apart from base on, oldest first, the middle one asking
// the client for input: a detail of any of them must open that one row
// alone.
func capturedChain(user string, base time.Time) []store.Call {
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }

	calls := []store.Call{
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(0), Duration: durationMS(95), Result: store.CallInputRequired,
			Class: "write", DefinitionHash: bytes.Repeat([]byte{0x33}, 32), Door: "admin",
			ArgsBytes: size(71), ArgsFP: bytes.Repeat([]byte{0x0b}, 16), Chain: "chain-9", Round: round(1),
			Captured: true, ArgsSealed: sealed(0x11)},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(1), Duration: durationMS(120), Result: store.CallInputRequired,
			Class: "write", DefinitionHash: bytes.Repeat([]byte{0x33}, 32), Door: "admin",
			ArgsBytes: size(71), ArgsFP: bytes.Repeat([]byte{0x0b}, 16), Chain: "chain-9", Round: round(2),
			Captured: true, ArgsSealed: sealed(0x12)},
		{UserID: user, Client: "wayfindr-cli", TokenName: "default", Connector: "github", Tool: "create_issue",
			StartedAt: at(2), Duration: durationMS(310), Result: store.CallOK, ResultBytes: size(40_961),
			Class: "write", DefinitionHash: bytes.Repeat([]byte{0x33}, 32), Door: "admin",
			ArgsBytes: size(71), ArgsFP: bytes.Repeat([]byte{0x0b}, 16), ResultFP: bytes.Repeat([]byte{0xff}, 16),
			Chain: "chain-9", Round: round(3), Captured: true, ArgsSealed: sealed(0x13), ResultSealed: sealed(0x14)},
	}

	return calls
}

// rowKeys decodes one row of a response body as the wire carries it.
func rowKeys(t *testing.T, row json.RawMessage) map[string]any {
	t.Helper()

	var m map[string]any

	if err := json.Unmarshal(row, &m); err != nil {
		t.Fatalf("row is not a JSON object: %v; row: %s", err, row)
	}

	return m
}

// withoutPayloadKeys fails the test if a row carries capture or a payload
// (ADR 0026): those belong to the requested row alone.
func withoutPayloadKeys(t *testing.T, what string, row map[string]any) {
	t.Helper()

	for _, key := range []string{"capture", "args_cut", "result_cut", "payload"} {
		if _, ok := row[key]; ok {
			t.Errorf("%s carries %q, which stays metadata-only (ADR 0026)", what, key)
		}
	}
}

// wantsCapture asserts the capture state of a detail body: capture, the
// cut flags it must and must not carry, and the payload.
func wantsCapture(t *testing.T, body []byte, capture string, cut map[string]bool, want *admin.Payload) {
	t.Helper()

	var got map[string]any

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, body)
	}

	if got["capture"] != capture {
		t.Errorf("capture = %v, want %q", got["capture"], capture)
	}

	for _, key := range []string{"args_cut", "result_cut"} {
		_, present := got[key]

		if present != cut[key] {
			t.Errorf("%s present = %v, want %v", key, present, cut[key])
		}

		if present && got[key] != true {
			t.Errorf("%s = %v, want true", key, got[key])
		}
	}

	payload, hasPayload := got["payload"].(map[string]any)

	if hasPayload != (want != nil) {
		t.Fatalf("payload present = %v, want %v; body: %s", hasPayload, want != nil, body)
	}

	if want == nil {
		return
	}

	wantMap := map[string]any{}

	if want.Arguments != "" {
		wantMap["arguments"] = want.Arguments
	}

	if want.Result != "" {
		wantMap["result"] = want.Result
	}

	if diff := cmp.Diff(wantMap, payload); diff != "" {
		t.Errorf("payload (-want +got):\n%s", diff)
	}
}

// payloadUnavailable is the fixed body of the 500 a payload that cannot be
// opened gets, newline included, as http.Error writes it.
const payloadUnavailable = "call payloads unavailable; see the daemon log\n"

// TestCallDetailReadsTheCaptureStates: a row capture never selected reads
// off, a pruned one reads expired with the opener left alone, and a kept
// one reads on with its payloads as strings, the row's other fields, the
// result outcome included, as they ever were.
func TestCallDetailReadsTheCaptureStates(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	calls := recordWithIDs(t, st, capturedCalls(user, base))
	open := &fakeOpener{args: `{"issue":"Write the release notes"}`, res: `{"ok":true}`}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	_, srv := serve(t, opts)

	tests := []struct {
		name    string
		call    store.Call
		capture string
		cut     map[string]bool
		want    *admin.Payload
	}{
		{"never captured", calls[0], "off", map[string]bool{"args_cut": false, "result_cut": false}, nil},
		{"captured", calls[1], "on", map[string]bool{"args_cut": false, "result_cut": false},
			&admin.Payload{Arguments: `{"issue":"Write the release notes"}`, Result: `{"ok":true}`}},
		{"pruned", calls[6], "expired", map[string]bool{"args_cut": false, "result_cut": true}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := get(t, srv, srv.URL+"/admin/calls/"+tt.call.ID)

			if code != http.StatusOK {
				t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
			}

			wantsCapture(t, body, tt.capture, tt.cut, tt.want)

			// The row's own fields are as the list renders them, outcome
			// included.
			var got admin.CallDetail

			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("response does not decode: %v", err)
			}

			if got.ID != tt.call.ID || got.Result != tt.call.Result || got.Error != tt.call.ErrorText {
				t.Errorf("detail = id %s result %s error %q, want the row's", got.ID, got.Result, got.Error)
			}
		})
	}

	// The opener saw the one row that kept a payload: the off and expired
	// rows were left alone.
	if diff := cmp.Diff([]string{calls[1].ID}, open.opened()); diff != "" {
		t.Errorf("the opener was called (-want +got):\n%s", diff)
	}
}

// TestCallDetailShowsTheCutFlags: a row cut at capture_max_bytes says so on
// both flags, and a whole one carries neither.
func TestCallDetailShowsTheCutFlags(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	calls := recordWithIDs(t, st, capturedCalls(user, base))
	open := &fakeOpener{args: `{"message":"hi"}`, res: `{"ok":true}`}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	_, srv := serve(t, opts)

	for _, tt := range []struct {
		name string
		call store.Call
		cut  map[string]bool
	}{
		{"both cut", calls[2], map[string]bool{"args_cut": true, "result_cut": true}},
		{"neither cut", calls[1], map[string]bool{"args_cut": false, "result_cut": false}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, body := get(t, srv, srv.URL+"/admin/calls/"+tt.call.ID)

			if code != http.StatusOK {
				t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
			}

			wantsCapture(t, body, "on", tt.cut, &admin.Payload{Arguments: `{"message":"hi"}`, Result: `{"ok":true}`})
		})
	}
}

// TestCallDetailLeavesOutWhatTheCallStoredNone: a payload field names what
// the call stored, so a call that sent no arguments leaves arguments out,
// and one that got no result back, as a refusal, leaves result out. The
// payload is there either way: the row kept the other one.
func TestCallDetailLeavesOutWhatTheCallStoredNone(t *testing.T) {
	tests := []struct {
		name string
		call int
		args string
		res  string
		want *admin.Payload
	}{
		{"no arguments", 4, "", `{"issues":[]}`, &admin.Payload{Result: `{"issues":[]}`}},
		{"no result", 3, `{"issue":"ship it"}`, "", &admin.Payload{Arguments: `{"issue":"ship it"}`}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, user := newStore(t)
			calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
			open := &fakeOpener{args: tt.args, res: tt.res}
			opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
			opts.OpenPayloads = open.open
			_, srv := serve(t, opts)

			code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[tt.call].ID)

			if code != http.StatusOK {
				t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
			}

			wantsCapture(t, body, "on", map[string]bool{"args_cut": false, "result_cut": false}, tt.want)
		})
	}
}

// TestCallDetailOpensOnlyTheRequestedRow: a chain of three captured rounds
// opens one payload, the requested row's, and every other row of the
// detail, as every row of the listing, carries no capture and no payload.
func TestCallDetailOpensOnlyTheRequestedRow(t *testing.T) {
	st, user := newStore(t)
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	recordWithIDs(t, st, capturedChain(user, base))
	open := &fakeOpener{args: `{"issue":"ship it"}`, res: `{"ok":true}`}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	c, srv := serve(t, opts)

	// The middle round, reached through the list as the console reaches it.
	list, err := c.Calls(t.Context(), admin.CallsQuery{Chain: "chain-9"})

	if err != nil {
		t.Fatalf("Client.Calls: %v", err)
	}

	id := list.Calls[1].ID

	code, body := get(t, srv, srv.URL+"/admin/calls/"+id)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	wantsCapture(t, body, "on", map[string]bool{"args_cut": false, "result_cut": false},
		&admin.Payload{Arguments: `{"issue":"ship it"}`, Result: `{"ok":true}`})

	var got struct {
		Rounds []json.RawMessage `json:"rounds"`
	}

	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	if len(got.Rounds) != 3 {
		t.Fatalf("detail lists %d rounds, want 3", len(got.Rounds))
	}

	for i, round := range got.Rounds {
		withoutPayloadKeys(t, fmt.Sprintf("round %d", i+1), rowKeys(t, round))
	}

	// The opener saw the requested row alone: not the rounds, not the rows
	// the listing read to find it.
	if diff := cmp.Diff([]string{id}, open.opened()); diff != "" {
		t.Errorf("the opener was called (-want +got):\n%s", diff)
	}

	// The listing stays metadata-only, captured rows included.
	code, body = get(t, srv, srv.URL+"/admin/calls")

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls = %d, want 200", code)
	}

	var listed struct {
		Calls []json.RawMessage `json:"calls"`
	}

	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("response does not decode: %v", err)
	}

	for i, row := range listed.Calls {
		withoutPayloadKeys(t, fmt.Sprintf("listed call %d", i+1), rowKeys(t, row))
	}
}

// TestCallDetailKeepsACutPayloadAString: a cut prefix is rarely valid JSON,
// so the wire carries it as a string, and the response still decodes whole.
func TestCallDetailKeepsACutPayloadAString(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	// A result cut mid-string, as capture_max_bytes cuts one: not JSON.
	cut := `{"content":[{"type":"text","text":"The build log ends he`
	open := &fakeOpener{args: `{"message":"hi"}`, res: cut}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	_, srv := serve(t, opts)

	code, headers, body := getWithHeaders(t, srv, srv.URL+"/admin/calls/"+calls[2].ID)

	if code != http.StatusOK {
		t.Fatalf("GET /admin/calls/{id} = %d, want 200; body: %s", code, body)
	}

	if got := headers.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	if !json.Valid(body) {
		t.Errorf("the response is not JSON, though the cut payload went out as a string: %s", body)
	}

	wantsCapture(t, body, "on", map[string]bool{"args_cut": true, "result_cut": true},
		&admin.Payload{Arguments: `{"message":"hi"}`, Result: cut})
}

// logLines decodes each line of a zerolog JSON log into its fields, so a
// test can check exactly what a line carries, and that it carries nothing
// else.
func logLines(t *testing.T, logged string) []map[string]any {
	t.Helper()

	var lines []map[string]any

	for line := range strings.Lines(logged) {
		var fields map[string]any

		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("a log line is not a JSON object: %v; line: %s", err, line)
		}

		lines = append(lines, fields)
	}

	return lines
}

// TestCallDetailAnswers500WhenAPayloadFailsToOpen: a blob that fails to
// open, as one swapped into another row does (ADR 0026), is a fixed 500
// with nothing of the payload or the error in it. The daemon log gets the
// call's id, the fixed message, and why the open failed, and nothing else:
// the reason this package picked from the closed set, wherever a
// *PayloadOpenError sits in the error's chain, and open_failed for an
// error of any other kind, or one whose Reason is not one of the set.
// Never the error's text, which could quote what the agent sent.
//
// Each expected reason is a string literal, the word ADR 0026 puts in the
// daemon log, not the constant under test: the log's words are the
// contract, and a build that renames them must fail here.
func TestCallDetailAnswers500WhenAPayloadFailsToOpen(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	const secret, cause = `"secret-argument"`, "blob from another row"

	tests := []struct {
		name   string
		fails  error
		reason string
	}{
		{"a typed error", &admin.PayloadOpenError{Reason: admin.PayloadOpenTampered, Err: errors.New(cause)}, "tampered"},
		{"a typed error, wrapped", fmt.Errorf("open: %w", &admin.PayloadOpenError{Reason: admin.PayloadOpenUnknownFormat, Err: errors.New(cause)}), "unknown_format"},
		{"a typed error that names no reason", &admin.PayloadOpenError{Err: errors.New(cause)}, "open_failed"},
		{"an untyped error", errors.New(cause), "open_failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			open := &fakeOpener{args: `{"arguments":` + secret + `}`, res: `{"ok":true}`, fails: tt.fails}
			logs := &lockedBuffer{}
			opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
			opts.OpenPayloads = open.open
			opts.Logger = zerolog.New(logs)
			c, srv := serve(t, opts)

			code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID)

			if code != http.StatusInternalServerError || string(body) != payloadUnavailable {
				t.Errorf("GET /admin/calls/{id} = %d %q, want 500 %q", code, body, payloadUnavailable)
			}

			if strings.Contains(string(body), secret) || strings.Contains(string(body), cause) {
				t.Errorf("the 500 leaks the payload or the error: %s", body)
			}

			// The client reads the same 500.
			if _, err := c.CallDetail(t.Context(), calls[1].ID); statusOf(err) != http.StatusInternalServerError {
				t.Errorf("Client.CallDetail = %v, want 500", err)
			}

			// One line per request, and each carries the call's id, the
			// reason, and the fixed message alone: there is no field the
			// error's text could be in.
			line := map[string]any{
				"level":   "error",
				"call_id": calls[1].ID,
				"reason":  tt.reason,
				"message": "open call payloads failed",
			}

			if diff := cmp.Diff([]map[string]any{line, line}, logLines(t, logs.String())); diff != "" {
				t.Errorf("the daemon log, one line for each of the two requests (-want +got):\n%s", diff)
			}

			// Said plainly too, for the two things that must never be
			// there.
			for _, needle := range []string{secret, cause} {
				if strings.Contains(logs.String(), needle) {
					t.Errorf("the daemon log leaks %q: %s", needle, logs.String())
				}
			}
		})
	}
}

// TestCallDetailLogsOpenFailedWhenAnOpenerWritesItsOwnReason: a
// *PayloadOpenError's Reason is a string the opener fills, so the log
// carries it only when it is one of the closed set's exact words. The
// reviewer's probe: a Reason that starts with a member of the set and goes
// on to quote the payload logs as open_failed, and neither the Reason nor
// the cause's text reaches the log or the client.
func TestCallDetailLogsOpenFailedWhenAnOpenerWritesItsOwnReason(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	// The probe's Reason, what an opener could write: a member of the set,
	// then the payload it is quoting. (Named for what it leaks, not for the
	// payload word inside it.)
	const reason = `tampered: blob reads "secret-argument"`
	typed := &admin.PayloadOpenError{Reason: admin.PayloadOpenReason(reason), Err: errors.New("x")}
	open := &fakeOpener{args: `{"arguments":"secret-argument"}`, res: `{"ok":true}`, fails: typed}
	logs := &lockedBuffer{}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	opts.Logger = zerolog.New(logs)
	c, srv := serve(t, opts)

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID)

	if code != http.StatusInternalServerError || string(body) != payloadUnavailable {
		t.Errorf("GET /admin/calls/{id} = %d %q, want 500 %q", code, body, payloadUnavailable)
	}

	if strings.Contains(string(body), reason) {
		t.Errorf("the 500 leaks the opener's Reason: %s", body)
	}

	// The client reads the same 500.
	if _, err := c.CallDetail(t.Context(), calls[1].ID); statusOf(err) != http.StatusInternalServerError {
		t.Errorf("Client.CallDetail = %v, want 500", err)
	}

	// Both requests log the reason the set allows, and nothing of the
	// opener's: not its Reason, not its cause's text.
	line := map[string]any{
		"level":   "error",
		"call_id": calls[1].ID,
		"reason":  "open_failed",
		"message": "open call payloads failed",
	}

	if diff := cmp.Diff([]map[string]any{line, line}, logLines(t, logs.String())); diff != "" {
		t.Errorf("the daemon log, one line for each of the two requests (-want +got):\n%s", diff)
	}

	for _, needle := range []string{reason, typed.Error()} {
		if strings.Contains(logs.String(), needle) {
			t.Errorf("the daemon log leaks %q: %s", needle, logs.String())
		}
	}
}

// TestCallDetailAnswers500WhenTheOpenerReturnsATypedNil: a nil
// *PayloadOpenError in an error is an error still, one that names no
// reason, so the detail answers the fixed 500 without panicking, and the
// log's reason is open_failed.
func TestCallDetailAnswers500WhenTheOpenerReturnsATypedNil(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	// The typed nil itself: an opener that reports no error through a nil
	// *PayloadOpenError hands the route exactly this.
	var typedNil *admin.PayloadOpenError
	open := &fakeOpener{args: `{"arguments":"hi"}`, res: `{"ok":true}`, fails: typedNil}
	logs := &lockedBuffer{}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	opts.Logger = zerolog.New(logs)
	_, srv := serve(t, opts)

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID)

	if code != http.StatusInternalServerError || string(body) != payloadUnavailable {
		t.Errorf("GET /admin/calls/{id} = %d %q, want 500 %q", code, body, payloadUnavailable)
	}

	line := map[string]any{
		"level":   "error",
		"call_id": calls[1].ID,
		"reason":  "open_failed",
		"message": "open call payloads failed",
	}

	if diff := cmp.Diff([]map[string]any{line}, logLines(t, logs.String())); diff != "" {
		t.Errorf("the daemon log (-want +got):\n%s", diff)
	}
}

// TestPayloadOpenErrorUnwrapsItsCause: a caller reaches the cause through
// a *PayloadOpenError, so it can tell a blob that failed to authenticate
// from one of a format this build can't open, and reads the reason off the
// error itself, wrapped or not.
func TestPayloadOpenErrorUnwrapsItsCause(t *testing.T) {
	cause := errors.New("blob from another row")
	err := fmt.Errorf("open: %w", &admin.PayloadOpenError{Reason: admin.PayloadOpenTampered, Err: cause})

	poe := (*admin.PayloadOpenError)(nil)

	if !errors.As(err, &poe) || poe.Reason != admin.PayloadOpenTampered || !errors.Is(err, cause) {
		t.Errorf("errors.As found %+v, errors.Is(err, cause) = %v; want the typed error, its reason, and its cause", poe, errors.Is(err, cause))
	}
}

// TestPayloadOpenErrorWithoutACauseHasText: a *PayloadOpenError whose Err
// is nil still has technical text, the reason alone, and does not panic
// when a caller reads it.
func TestPayloadOpenErrorWithoutACauseHasText(t *testing.T) {
	err := &admin.PayloadOpenError{Reason: admin.PayloadOpenUnknownFormat}

	if got, want := err.Error(), "open call payloads: unknown_format"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// TestCallDetailAnswers500WithoutAnOpener: a daemon wired before capture
// has no opener to give, so a captured row still answers the fixed 500
// rather than half a payload.
func TestCallDetailAnswers500WithoutAnOpener(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	_, srv := serve(t, options(t, st, user, &fakeUpstreams{}, admin.ConfigState{}))

	code, body := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID)

	if code != http.StatusInternalServerError || string(body) != payloadUnavailable {
		t.Errorf("GET /admin/calls/{id} = %d %q, want 500 %q", code, body, payloadUnavailable)
	}
}

// TestCallDetailAuthorizesAsBefore: the admin API checks no bearer, as it
// never has — httpd's guards do — so the detail answers alike with no
// token and with a scoped one, payloads included.
func TestCallDetailAuthorizesAsBefore(t *testing.T) {
	st, user := newStore(t)
	calls := recordWithIDs(t, st, capturedCalls(user, time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)))
	open := &fakeOpener{args: `{"issue":"ship it"}`, res: `{"ok":true}`}
	opts := options(t, st, user, &fakeUpstreams{}, admin.ConfigState{})
	opts.OpenPayloads = open.open
	_, srv := serve(t, opts)

	// A scoped client token, as /mcp would send one (httpd refuses it for
	// /admin; admin itself never looks).
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/admin/calls/"+calls[1].ID, nil)

	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer wf_s_nightly-triage")
	resp, err := srv.Client().Do(req)

	if err != nil {
		t.Fatal(err)
	}

	scoped, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with a scoped token = %d, want 200; body: %s", resp.StatusCode, scoped)
	}

	code, bare := get(t, srv, srv.URL+"/admin/calls/"+calls[1].ID)

	if code != http.StatusOK || !bytes.Equal(scoped, bare) {
		t.Errorf("bare = %d %q, scoped = %q, want the same 200", code, bare, scoped)
	}

	wantsCapture(t, bare, "on", map[string]bool{"args_cut": false, "result_cut": false},
		&admin.Payload{Arguments: `{"issue":"ship it"}`, Result: `{"ok":true}`})
}

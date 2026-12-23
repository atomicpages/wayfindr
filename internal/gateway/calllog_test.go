package gateway_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// recorder is a gateway.Calls that keeps what it is given.
type recorder struct {
	mu    sync.Mutex
	calls []store.Call
}

func (r *recorder) Record(c store.Call) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, c)
}

// take returns the calls recorded so far and forgets them.
func (r *recorder) take() []store.Call {
	r.mu.Lock()
	defer r.mu.Unlock()

	calls := r.calls
	r.calls = nil

	return calls
}

// TestCallToolRecordsEveryCallOnceWithItsOutcome covers each way call_tool
// ends (docs/internal/plans/call-log.md): the upstream was called (ok,
// tool_error, failed, all with a duration), or the gateway refused first
// (rejected, no duration).
func TestCallToolRecordsEveryCallOnceWithItsOutcome(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{
			"linear": {fakeupstream.WithTools(createIssue()), fakeupstream.WithFailingTool(), fakeupstream.WithSampling()},
		},
		gateway: gateway.Options{Calls: rec},
	})

	tests := []struct {
		name         string
		args         map[string]any
		want         store.Call
		upstreamCall bool
	}{
		{"ok", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}},
			store.Call{Connector: "linear", Tool: "create_issue", Result: store.CallOK}, true},
		{"tool error", map[string]any{"name": "linear." + fakeupstream.ToolFail},
			store.Call{Connector: "linear", Tool: fakeupstream.ToolFail, Result: store.CallToolError, ErrorText: "tool failed"}, true},
		{"upstream failure", map[string]any{"name": "linear." + fakeupstream.ToolSample},
			store.Call{Connector: "linear", Tool: fakeupstream.ToolSample, Result: store.CallFailed,
				ErrorKind: "interactive_input", ErrorCase: "sampling"}, true},
		{"missing name", map[string]any{},
			store.Call{Result: store.CallRejected, ErrorKind: "invalid_name", ErrorCase: "missing_name"}, false},
		{"unqualified name", map[string]any{"name": "create_issue"},
			store.Call{Tool: "create_issue", Result: store.CallRejected, ErrorKind: "invalid_name", ErrorCase: "unqualified"}, false},
		{"no such connector", map[string]any{"name": "gmail.send"},
			store.Call{Connector: "gmail", Tool: "send", Result: store.CallRejected, ErrorKind: "unknown_tool", ErrorCase: "no_connector"}, false},
		{"no such tool", map[string]any{"name": "linear.nope"},
			store.Call{Connector: "linear", Tool: "nope", Result: store.CallRejected, ErrorKind: "unknown_tool", ErrorCase: "not_in_catalog"}, false},
		{"schema mismatch", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{}},
			store.Call{Connector: "linear", Tool: "create_issue", Result: store.CallRejected,
				ErrorKind: "invalid_arguments", ErrorCase: "schema_mismatch"}, false},
	}

	for _, version := range fakeupstream.Versions() {
		t.Run(version, func(t *testing.T) {
			cs := connect(t, e.url, version)
			// The client names itself per request from 2026-07-28 on; earlier,
			// a stateless server never sees its initialize.
			client := ""

			if version >= fakeupstream.V20260728 {
				client = "test-client"
			}

			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					rec.take()
					before := time.Now()
					call(t, cs, "call_tool", tt.args)
					got := rec.take()

					if len(got) != 1 {
						t.Fatalf("recorded %d calls, want 1: %+v", len(got), got)
					}

					want := tt.want
					want.Client = client
					want.TokenName = clienttoken.DefaultName
					// The server's reading of who called, whatever the
					// client calls itself.
					want.TokenInstance, want.Door = clienttoken.DefaultName, gateway.DoorMCP
					// The gateway's own messages are pinned by its error tests;
					// here only whether a call that did not end ok kept one.
					// What the call resolved to is TestCallToolRecordsWhatTheCallResolvedTo's.
					opts := cmp.Options{
						cmpopts.IgnoreFields(store.Call{}, "UserID", "StartedAt", "Duration", "ResultBytes"),
						ignoreResolved(),
					}

					if want.Result != store.CallOK && want.Result != store.CallToolError {
						opts = append(opts, cmpopts.IgnoreFields(store.Call{}, "ErrorText"))

						if got[0].ErrorText == "" {
							t.Error("ErrorText is empty, want the message the agent got back")
						}
					}

					if diff := cmp.Diff(want, got[0], opts); diff != "" {
						t.Errorf("recorded call (-want +got):\n%s", diff)
					}

					if got[0].UserID == "" {
						t.Error("UserID is empty")
					}

					if got[0].StartedAt.Before(before.Add(-time.Second)) || got[0].StartedAt.After(time.Now()) {
						t.Errorf("StartedAt %v is not during the call", got[0].StartedAt)
					}

					// Each request is the first round of a chain of its own
					// (TestCallToolRoundsOfOneCallShareAChain).
					if got[0].Chain == "" || got[0].Round == nil || *got[0].Round != 1 {
						t.Errorf("Chain %q, Round %s, want a chain of its own at round 1", got[0].Chain, roundOf(got[0]))
					}

					// A result came back exactly when the upstream was called
					// and did not ask for input; its size is pinned by
					// TestCallToolRecordsTheSizeOfTheResult.
					if (got[0].ResultBytes != nil) != (tt.upstreamCall && want.Result != store.CallFailed) {
						t.Errorf("ResultBytes = %v, want it set only for a result that came back", got[0].ResultBytes)
					}

					if (got[0].Duration != nil) != tt.upstreamCall {
						t.Errorf("Duration = %v, want set only when the upstream was called (%v)", got[0].Duration, tt.upstreamCall)
					}
				})
			}
		})
	}
}

// TestCallToolRecordsTheSizeOfTheResult: the call log keeps the length of
// the result's JSON encoding, content and structuredContent included, for
// a result that came back (an isError one too), and nothing for a refusal
// or a failure.
func TestCallToolRecordsTheSizeOfTheResult(t *testing.T) {
	const (
		plain      = `{"content":[{"type":"text","text":"ok"}]}`
		structured = `{"content":[{"type":"text","text":"ok"}],"structuredContent":{"n":1}}`
		toolError  = `{"content":[{"type":"text","text":"no"}],"isError":true}`
	)

	big := strings.Repeat("x", 100_000)
	bigJSON := `{"content":[{"type":"text","text":"` + big + `"}]}`
	text := func(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }
	size := func(s string) *int64 { n := int64(len(s)); return &n }

	tests := []struct {
		name string
		up   *stubUpstreams
		args map[string]any
		want *int64
	}{
		{"text", &stubUpstreams{res: &mcp.CallToolResult{Content: text("ok")}}, nil, size(plain)},
		{"structured content", &stubUpstreams{res: &mcp.CallToolResult{Content: text("ok"), StructuredContent: map[string]any{"n": 1}}}, nil, size(structured)},
		{"tool error", &stubUpstreams{res: &mcp.CallToolResult{Content: text("no"), IsError: true}}, nil, size(toolError)},
		{"large", &stubUpstreams{res: &mcp.CallToolResult{Content: text(big)}}, nil, size(bigJSON)},
		{"upstream failure", &stubUpstreams{err: errors.New("boom")}, nil, nil},
		{"refusal", &stubUpstreams{res: &mcp.CallToolResult{Content: text("ok")}}, map[string]any{"name": "linear.delete_issue"}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			tt.up.statuses = []upstream.ConnectorStatus{{Connector: "linear", State: upstream.StateReady}}
			g := gateway.New(gateway.Options{
				Upstreams: tt.up,
				Catalog:   &stubCatalog{tool: linearTool(t, createIssue())},
				Calls:     rec,
				Logger:    zerolog.Nop(),
				Sealer:    testSealer(t),
			})
			srv := httptest.NewServer(authed(g))
			t.Cleanup(srv.Close)
			cs := connect(t, srv.URL, fakeupstream.V20250618)

			args := tt.args

			if args == nil {
				args = map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}
			}

			call(t, cs, "call_tool", args)
			got := rec.take()

			if len(got) != 1 {
				t.Fatalf("recorded %d calls, want 1", len(got))
			}

			if diff := cmp.Diff(tt.want, got[0].ResultBytes); diff != "" {
				t.Errorf("ResultBytes (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCallToolClipsLongNamesInTheCallLog(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{Calls: rec},
	})
	cs := connect(t, e.url, fakeupstream.V20251125)
	// 300 two-byte runes: a cut at byte 256 lands on a rune boundary only
	// by luck, so the clipped name must still be valid UTF-8.
	long := "x" + strings.Repeat("é", 300)
	call(t, cs, "call_tool", map[string]any{"name": "linear." + long})
	got := rec.take()

	if len(got) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(got))
	}

	if tool := got[0].Tool; len(tool) > 256 || !utf8.ValidString(tool) || !strings.HasPrefix(long, tool) {
		t.Errorf("Tool is %d bytes (valid UTF-8 %v), want a valid prefix of the name of at most 256 bytes",
			len(tool), utf8.ValidString(tool))
	}

	// NUL, which Postgres refuses, and an escape sequence and a bidi
	// override, which a terminal printing `wayfindr calls` would obey, are
	// replaced.
	call(t, cs, "call_tool", map[string]any{"name": "linear.a\x00b\x1b[2Jc\td\u202ee"})

	if got := rec.take(); len(got) != 1 || got[0].Tool != "a\uFFFDb\uFFFD[2Jc\uFFFDd\uFFFDe" {
		t.Errorf("recorded %+v, want one call whose Tool has its control characters replaced", got)
	}
}

// TestCallToolKeepsCleanErrorTextInTheCallLog: a tool error's text is kept
// on one line, printable, with URL query strings masked, and clipped to 500
// bytes on a rune boundary.
func TestCallToolKeepsCleanErrorTextInTheCallLog(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithFailingTool()}},
		gateway: gateway.Options{Calls: rec},
	})
	cs := connect(t, e.url, fakeupstream.V20251125)

	fail := func(message string) string {
		t.Helper()
		call(t, cs, "call_tool", map[string]any{"name": "linear." + fakeupstream.ToolFail,
			"arguments": map[string]any{"message": message}})
		got := rec.take()

		if len(got) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(got))
		}

		return got[0].ErrorText
	}

	got := fail("Bad filter.\n\n  See https://api.example.com/docs?token=s3cret for \x1b[2Jhelp.")
	want := "Bad filter. See https://api.example.com/docs?REDACTED for \uFFFD[2Jhelp."

	if got != want {
		t.Errorf("ErrorText = %q, want %q", got, want)
	}

	long := strings.Repeat("é", 300)

	if got := fail(long); len(got) > 500 || !utf8.ValidString(got) || !strings.HasPrefix(long, got) || len(got) < 498 {
		t.Errorf("ErrorText is %d bytes (valid UTF-8 %v), want a valid prefix of the text of at most 500 bytes",
			len(got), utf8.ValidString(got))
	}
}

// TestOnSearchedFiresOncePerSearchTools: the daemon counts search_tools
// calls for the usage report (ADR 0020) through OnSearched. Every
// search_tools call counts, one the gateway refuses included; call_tool
// never does.
func TestOnSearchedFiresOncePerSearchTools(t *testing.T) {
	var searches atomic.Int64
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{OnSearched: func(gateway.SearchOutcome) { searches.Add(1) }},
	})
	cs := connect(t, e.url, fakeupstream.Versions()[0])

	search(t, cs, map[string]any{"query": "issue"})
	call(t, cs, "search_tools", map[string]any{"size": -1})
	call(t, cs, "call_tool", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}})

	if got := searches.Load(); got != 2 {
		t.Errorf("OnSearched fired %d times, want 2", got)
	}
}

// TestCallServesAnyDoorAsCallToolDoes: Call, the entry point of the
// other doors, given the options call_tool would build, returns what
// call_tool returns and records the same call-log row, but for the client
// and token names it was given.
func TestCallServesAnyDoorAsCallToolDoes(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{
			"linear": {fakeupstream.WithTools(createIssue()), fakeupstream.WithFailingTool()},
		},
		gateway: gateway.Options{Calls: rec},
	})
	cs := connect(t, e.url, fakeupstream.V20260728)
	opts := gateway.CallOptions{
		Client:     clienttoken.Client{Name: "admin"},
		ClientName: "wayfindr-cli",
		Narrow:     func() (config.Narrowing, error) { return config.Narrowing{}, nil },
		Asker:      gateway.Asker{ProtocolVersion: fakeupstream.V20260728},
	}

	tests := []struct {
		name string
		args map[string]any
	}{
		{"ok", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}},
		{"tool error", map[string]any{"name": "linear." + fakeupstream.ToolFail}},
		{"rejected", map[string]any{"name": "linear.nope"}},
		{"invalid arguments", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec.take()
			viaMCP := call(t, cs, "call_tool", tt.args)
			fromMCP := rec.take()

			name, _ := tt.args["name"].(string)
			var args json.RawMessage

			if a, ok := tt.args["arguments"]; ok {
				args, _ = json.Marshal(a)
			}

			viaCore := e.gateway.Call(t.Context(), gateway.CallRequest{Name: name, Args: args}, opts).Result
			fromCore := rec.take()

			if diff := cmp.Diff(asJSON(t, viaMCP), asJSON(t, viaCore)); diff != "" {
				t.Errorf("result (-call_tool +Call):\n%s", diff)
			}

			if len(fromMCP) != 1 || len(fromCore) != 1 {
				t.Fatalf("recorded %d calls through call_tool and %d through Call, want 1 each", len(fromMCP), len(fromCore))
			}

			if got := fromCore[0]; got.Client != "wayfindr-cli" || got.TokenName != "admin" {
				t.Errorf("Call recorded client %q, token %q, want wayfindr-cli, admin", got.Client, got.TokenName)
			}

			if (fromMCP[0].Duration != nil) != (fromCore[0].Duration != nil) {
				t.Errorf("Duration set through call_tool %v, through Call %v, want the same", fromMCP[0].Duration != nil, fromCore[0].Duration != nil)
			}

			if fromMCP[0].Door != gateway.DoorMCP || fromCore[0].Door != gateway.DoorAdmin {
				t.Errorf("Door through call_tool %q, through Call %q, want mcp, admin", fromMCP[0].Door, fromCore[0].Door)
			}

			// Chain and the id are each request's own; the rest of both
			// rows is alike.
			ignore := cmpopts.IgnoreFields(store.Call{}, "ID", "Client", "TokenName", "TokenInstance", "Door", "StartedAt", "Duration", "Chain")

			if diff := cmp.Diff(fromMCP[0], fromCore[0], ignore); diff != "" {
				t.Errorf("call log row (-call_tool +Call):\n%s", diff)
			}
		})
	}
}

// asJSON is what res says, as JSON, so a result that crossed the wire
// compares with one that didn't. The _meta and resultType the SDK adds on
// the wire are left out.
func asJSON(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	b, err := json.Marshal(struct {
		Content           []mcp.Content
		StructuredContent any
		IsError           bool
	}{res.Content, res.StructuredContent, res.IsError})

	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}

	return string(b)
}

// TestCallRefusesACallWithoutNarrow: Narrow is required, and a door
// that leaves it out is refused as a request with no Client is, never
// served unnarrowed.
func TestCallRefusesACallWithoutNarrow(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{Calls: rec},
	})
	res := e.gateway.Call(t.Context(),
		gateway.CallRequest{Name: "linear.create_issue", Args: json.RawMessage(`{"title":"x"}`)},
		gateway.CallOptions{Client: clienttoken.Default()}).Result

	if !res.IsError {
		t.Errorf("result %+v, want an error", res)
	}

	if got := rec.take(); len(got) != 1 || got[0].ErrorKind != "internal" || got[0].ErrorCase != "no_client" {
		t.Errorf("call log %+v, want one internal/no_client call", got)
	}
}

// ignoreResolved leaves out the call-log columns that say what a call
// resolved to (ADR 0014, amended), other than the door and the token
// instance, which a test names as literals, and the row's id, minted per
// row. The TestCallToolRecords… and TestCallLog… tests below pin them.
func ignoreResolved() cmp.Option {
	return cmpopts.IgnoreFields(store.Call{}, "ID", "Class", "DefinitionHash", "Profile", "ArgsBytes", "ArgsFP", "ResultFP", "Chain", "Round",
		"Approval", "ApprovalCreated")
}

// connectNamed is connect with the client calling itself name.
func connectNamed(t *testing.T, url, version, name string) *mcp.ClientSession {
	t.Helper()

	c := mcp.NewClient(&mcp.Implementation{Name: name, Version: "v0"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1},
		&mcp.ClientSessionOptions{ProtocolVersion: version})

	if err != nil {
		t.Fatalf("Connect at %s: %v", version, err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	return cs
}

// asClient is authed with every bearer token resolving to client,
// whatever its value: a scoped client token with a creation time, which
// authed's "<name>:<connectors>" tokens can't carry.
func asClient(h http.Handler, client clienttoken.Client) http.Handler {
	return withBearer(h, func(context.Context, string, *http.Request) (*auth.TokenInfo, error) {
		return client.TokenInfo(), nil
	})
}

// catalogHash is linear.tool's definition as e's catalog holds it, hashed
// by store.DefinitionHash: the hash a call-log row is specified to carry.
func catalogHash(t *testing.T, e env, tool string) []byte {
	t.Helper()

	entry, err := e.options.Catalog.GetTool(t.Context(), e.options.UserID, "linear", tool)

	if err != nil {
		t.Fatalf("GetTool %s: %v", tool, err)
	}

	return store.DefinitionHash(entry.Definition)
}

// TestCallToolRecordsWhatTheCallResolvedTo: beside how a call ended, its
// row says what it resolved to. Who called is the server's reading: the
// client token's instance and the door. The catalog entry is named by its
// class and its definition hash from the moment it was found, however the
// call ended after that; a call that resolved none names neither. The
// arguments are measured as sent, 0 for none, and fingerprinted whether or
// not the call got to read them. A result that came back is fingerprinted
// as it is measured, an isError one too; a refusal, a failure, and a
// question are not.
func TestCallToolRecordsWhatTheCallResolvedTo(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{
			"linear": {fakeupstream.WithTools(createIssue(), searchIssues()), fakeupstream.WithFailingTool(),
				fakeupstream.WithSampling(), fakeupstream.WithElicitation()},
		},
		gateway: gateway.Options{Calls: rec},
	})
	cs := connectWith(t, e.url, fakeupstream.V20260728, answering(true))

	tests := []struct {
		name string
		args map[string]any
		// tool is the upstream tool the call resolved to; "" when none was.
		tool, class string
		// sent is whether the request carried arguments, and result whether
		// one came back.
		sent, result bool
	}{
		{"ok", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}},
			"create_issue", "write", true, true},
		{"no arguments", map[string]any{"name": "linear.search_issues"}, "search_issues", "read", false, true},
		{"tool error", map[string]any{"name": "linear." + fakeupstream.ToolFail, "arguments": map[string]any{"message": "no"}},
			fakeupstream.ToolFail, "destructive", true, true},
		{"upstream failure", map[string]any{"name": "linear." + fakeupstream.ToolSample}, fakeupstream.ToolSample, "destructive", false, false},
		{"input required", map[string]any{"name": "linear." + fakeupstream.ToolElicit}, fakeupstream.ToolElicit, "destructive", false, false},
		{"schema mismatch", map[string]any{"name": "linear.create_issue", "arguments": map[string]any{}}, "create_issue", "write", true, false},
		{"not in catalog", map[string]any{"name": "linear.nope"}, "", "", false, false},
		{"no such connector", map[string]any{"name": "gmail.send"}, "", "", false, false},
		{"missing name", map[string]any{}, "", "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec.take()
			call(t, cs, "call_tool", tt.args)
			got := rec.take()

			if len(got) != 1 {
				t.Fatalf("recorded %d calls, want 1: %+v", len(got), got)
			}

			row := got[0]

			// The server's reading of who called: the default token over
			// /mcp, naming no profile.
			if row.TokenInstance != clienttoken.DefaultName || row.Door != gateway.DoorMCP || row.Profile != "" {
				t.Errorf("token instance %q, door %q, profile %q, want default, mcp, and none", row.TokenInstance, row.Door, row.Profile)
			}

			if row.Class != tt.class {
				t.Errorf("Class = %q, want %q", row.Class, tt.class)
			}

			switch {
			case tt.tool == "":
				if row.DefinitionHash != nil {
					t.Errorf("DefinitionHash = %x, want none: no entry was resolved", row.DefinitionHash)
				}
			case !bytes.Equal(row.DefinitionHash, catalogHash(t, e, tt.tool)):
				t.Errorf("DefinitionHash = %x, want store.DefinitionHash of %s as the catalog holds it", row.DefinitionHash, tt.tool)
			}

			if row.ArgsBytes == nil || row.ArgsFP == nil {
				t.Fatalf("ArgsBytes %v, ArgsFP %x, want both on every row", row.ArgsBytes, row.ArgsFP)
			}

			if tt.sent && *row.ArgsBytes == 0 {
				t.Error("ArgsBytes = 0, want the sent length: the request carried arguments")
			}

			if !tt.sent && *row.ArgsBytes != 0 {
				t.Errorf("ArgsBytes = %d, want 0: the request carried no arguments", *row.ArgsBytes)
			}

			if len(row.ArgsFP) != secrets.FingerprintSize {
				t.Errorf("ArgsFP is %d bytes, want %d", len(row.ArgsFP), secrets.FingerprintSize)
			}

			if row.Approval != "" || row.ApprovalCreated != "" {
				t.Errorf("Approval %q, ApprovalCreated %q, want none: no approval is involved", row.Approval, row.ApprovalCreated)
			}

			// As result_bytes: only a result that came back.
			if (row.ResultFP != nil) != tt.result || (row.ResultFP != nil) != (row.ResultBytes != nil) {
				t.Errorf("ResultFP %x with ResultBytes %v, want both set only when a result came back (came back: %v)",
					row.ResultFP, row.ResultBytes, tt.result)
			}

			if row.ResultFP != nil && len(row.ResultFP) != secrets.FingerprintSize {
				t.Errorf("ResultFP is %d bytes, want %d", len(row.ResultFP), secrets.FingerprintSize)
			}
		})
	}
}

// TestRefusedCallStillNamesTheToolItResolvedTo: once the catalog entry was
// found, the row names it, however the call was refused after that: here
// by its class, and by the approval gate (ADR 0024).
func TestRefusedCallStillNamesTheToolItResolvedTo(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		// create_issue is a write tool, so a read-only tools list hides it
		// by its class.
		gateway: gateway.Options{Calls: rec, Policy: func(string) config.ToolPolicy { return config.ToolPolicy{"@read"} }},
	})
	call(t, connect(t, e.url, fakeupstream.V20251125), "call_tool",
		map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}})

	hidden := rec.take()

	if len(hidden) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(hidden))
	}

	g := newGatedEnv(t)
	_, held := g.call(t, remote("@write"), "create_issue", `{"title":"x"}`)

	tests := []struct {
		name string
		row  store.Call
		// errCase is the refusal's; the class and the hash are
		// create_issue's.
		errCase string
		hash    []byte
	}{
		{"hidden by its class", hidden[0], "hidden_by_policy", catalogHash(t, e, "create_issue")},
		{"held for approval", held, "pending", catalogHash(t, g.env, "create_issue")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := tt.row

			if row.Result != store.CallRejected || row.ErrorCase != tt.errCase {
				t.Errorf("outcome %s/%s, want rejected/%s", row.Result, row.ErrorCase, tt.errCase)
			}

			if row.Class != "write" || !bytes.Equal(row.DefinitionHash, tt.hash) {
				t.Errorf("Class %q, DefinitionHash %x, want write and %x: the entry the call resolved to",
					row.Class, row.DefinitionHash, tt.hash)
			}

			if row.ResultFP != nil {
				t.Errorf("ResultFP %x, want none: nothing came back", row.ResultFP)
			}
		})
	}
}

// TestCallLogFingerprintsTheCanonicalArguments: the argument fingerprint
// is over the canonical arguments, so a key order or whitespace change
// gives the same fingerprint, while another tool or other arguments give
// another; the size is as sent, whitespace included. The result's
// fingerprint is over the result's encoding: one for the same result, and
// set for an isError result too. Driven through Call, which takes the
// arguments as written.
func TestCallLogFingerprintsTheCanonicalArguments(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{
			"linear": {fakeupstream.WithTools(createIssue(), searchIssues()), fakeupstream.WithFailingTool()},
		},
		gateway: gateway.Options{Calls: rec},
	})
	opts := gateway.CallOptions{
		Client:     clienttoken.Default(),
		ClientName: "wayfindr-cli",
		Narrow:     func() (config.Narrowing, error) { return config.Narrowing{}, nil },
	}

	// call sends linear.tool args, JSON exactly as written ("" for none),
	// and returns the row.
	call := func(tool, args string) store.Call {
		t.Helper()

		e.gateway.Call(t.Context(), gateway.CallRequest{Name: "linear." + tool, Args: raw(args)}, opts)

		rows := rec.take()

		if len(rows) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(rows))
		}

		return rows[0]
	}

	const (
		sent      = `{"b":1,"a":"x"}`
		reordered = `{"a":"x","b":1}`
		spaced    = "{ \"b\": 1,\n  \"a\": \"x\" }"
	)

	first := call("search_issues", sent)

	tests := []struct {
		name string
		tool string
		args string
		// bytes is the size as sent, and same whether the fingerprint is
		// the first call's.
		bytes int64
		same  bool
	}{
		{"as sent again", "search_issues", sent, 15, true},
		{"keys reordered", "search_issues", reordered, 15, true},
		{"whitespace changed", "search_issues", spaced, 22, true},
		{"another tool", fakeupstream.ToolFail, sent, 15, false},
		{"other arguments", "search_issues", `{"b":1,"a":"y"}`, 15, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := call(tt.tool, tt.args)

			if row.ArgsBytes == nil || *row.ArgsBytes != tt.bytes {
				t.Errorf("ArgsBytes = %v, want %d: the size as sent", row.ArgsBytes, tt.bytes)
			}

			if same := bytes.Equal(row.ArgsFP, first.ArgsFP); same != tt.same {
				t.Errorf("same fingerprint as the first call: %v, want %v", same, tt.same)
			}
		})
	}

	t.Run("a number as written", func(t *testing.T) {
		if a, b := call("search_issues", `{"n":1}`).ArgsFP, call("search_issues", `{"n":1.0}`).ArgsFP; bytes.Equal(a, b) {
			t.Errorf("1 and 1.0 fingerprint alike (%x): the canonical form keeps a number as written", a)
		}
	})

	t.Run("none, null, and an empty object", func(t *testing.T) {
		none, null, empty := call("search_issues", ""), call("search_issues", "null"), call("search_issues", "{}")

		if none.ArgsBytes == nil || *none.ArgsBytes != 0 || null.ArgsBytes == nil || *null.ArgsBytes != 0 {
			t.Errorf("ArgsBytes for none %v and for null %v, want 0 for both", none.ArgsBytes, null.ArgsBytes)
		}

		if !bytes.Equal(none.ArgsFP, null.ArgsFP) {
			t.Errorf("none (%x) and null (%x) fingerprint differently, want alike: both are no arguments", none.ArgsFP, null.ArgsFP)
		}

		if empty.ArgsBytes == nil || *empty.ArgsBytes != 2 || bytes.Equal(empty.ArgsFP, none.ArgsFP) {
			t.Errorf("{}: ArgsBytes %v, ArgsFP %x, want 2 and a fingerprint other than none's", empty.ArgsBytes, empty.ArgsFP)
		}
	})

	t.Run("the result", func(t *testing.T) {
		again := call("search_issues", sent)

		if first.ResultFP == nil || !bytes.Equal(first.ResultFP, again.ResultFP) {
			t.Errorf("the same call twice: ResultFP %x then %x, want one set fingerprint", first.ResultFP, again.ResultFP)
		}

		// The fake echoes the arguments as sent, so the reordered call is
		// one call to the tool but came back other bytes.
		if reordered := call("search_issues", reordered); bytes.Equal(reordered.ResultFP, first.ResultFP) {
			t.Errorf("a result of other bytes has the first call's ResultFP %x", first.ResultFP)
		}

		a, b := call(fakeupstream.ToolFail, `{"message":"a"}`), call(fakeupstream.ToolFail, `{"message":"b"}`)

		if a.Result != store.CallToolError || b.Result != store.CallToolError || a.ResultFP == nil || b.ResultFP == nil || bytes.Equal(a.ResultFP, b.ResultFP) {
			t.Errorf("isError results: %s and %s, ResultFP %x and %x, want two tool_error rows with two set fingerprints",
				a.Result, b.Result, a.ResultFP, b.ResultFP)
		}
	})
}

// TestCallLogFingerprintIsBoundToTheUser: a fingerprint is bound to the
// user (GLOSSARY: Fingerprint). The same call, with the same client token,
// tool, and arguments, under the same master key, leaves two argument
// fingerprints and two result fingerprints through two gateways built for
// two users; through one gateway twice, one of each, so the user is what
// tells the two apart. Driven through Call with the same CallOptions, so
// both gateways get the same client token.
func TestCallLogFingerprintIsBoundToTheUser(t *testing.T) {
	fakes := map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(searchIssues())}}

	// userEnv is an environment, so a user of its own (EnsureUser on a
	// fresh store), with the call log its gateway records into. Every
	// gateway newEnvWith builds gets testSealer, so the same master key.
	userEnv := func(t *testing.T) (env, *recorder) {
		t.Helper()

		rec := &recorder{}
		e := newEnvWith(t, envOptions{fakes: fakes, gateway: gateway.Options{Calls: rec}})

		return e, rec
	}

	first, firstLog := userEnv(t)
	second, secondLog := userEnv(t)

	if first.options.UserID == second.options.UserID {
		t.Fatalf("both gateways serve user %q, want two users", first.options.UserID)
	}

	// call makes the call through e's gateway, and returns the row rec got.
	call := func(e env, rec *recorder) store.Call {
		t.Helper()

		e.gateway.Call(t.Context(),
			gateway.CallRequest{Name: "linear.search_issues", Args: raw(`{"q":"x"}`)},
			gateway.CallOptions{
				Client: clienttoken.Default(),
				Narrow: func() (config.Narrowing, error) { return config.Narrowing{}, nil },
			})

		rows := rec.take()

		if len(rows) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(rows))
		}

		return rows[0]
	}

	// The fake echoes the arguments, so every call here came back with the
	// same result too.
	byFirst, byFirstAgain, bySecond := call(first, firstLog), call(first, firstLog), call(second, secondLog)

	for _, tt := range []struct {
		name string
		// of is a row's fingerprint.
		of func(store.Call) []byte
	}{
		{"ArgsFP", func(c store.Call) []byte { return c.ArgsFP }},
		{"ResultFP", func(c store.Call) []byte { return c.ResultFP }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mine, again, other := tt.of(byFirst), tt.of(byFirstAgain), tt.of(bySecond)

			if mine == nil || again == nil || other == nil {
				t.Fatalf("%s %x, %x, and %x, want all three set", tt.name, mine, again, other)
			}

			// Stable for one user, so the user is all that differs below.
			if !bytes.Equal(mine, again) {
				t.Errorf("the same call twice by one user: %s %x then %x, want one fingerprint", tt.name, mine, again)
			}

			if bytes.Equal(mine, other) {
				t.Errorf("the same call by two users: %s %x in both call logs, want two: a fingerprint is bound to the user", tt.name, mine)
			}
		})
	}
}

// TestCallLogNamesTheDoorAndTheTokenInstance: the door and the token
// instance on a row are the server's. A client's asserted clientInfo name
// is the client, and changes neither; a scoped token's instance is its
// name and when it was created; /mcp records mcp and Call records admin,
// whatever options its caller built.
func TestCallLogNamesTheDoorAndTheTokenInstance(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{Calls: rec},
	})
	args := map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}

	// overMCP calls call_tool on cs and returns the row.
	overMCP := func(t *testing.T, cs *mcp.ClientSession) store.Call {
		t.Helper()

		rec.take()
		call(t, cs, "call_tool", args)

		got := rec.take()

		if len(got) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(got))
		}

		return got[0]
	}

	created := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	nightly := clienttoken.Client{Name: "nightly", Connectors: []string{"linear"}, Created: created}

	// A client calling itself claude-code on the default token. Before
	// 2026-07-28 a stateless server never sees its initialize.
	for _, tt := range []struct{ version, client string }{{fakeupstream.V20250618, ""}, {fakeupstream.V20260728, "claude-code"}} {
		t.Run("asserted name "+tt.version, func(t *testing.T) {
			row := overMCP(t, connectNamed(t, e.url, tt.version, "claude-code"))

			if row.Client != tt.client {
				t.Errorf("Client = %q, want %q: the name the client asserts", row.Client, tt.client)
			}

			if row.TokenName != "default" || row.TokenInstance != "default" || row.Door != gateway.DoorMCP {
				t.Errorf("token %q, instance %q, door %q, want default, default, and mcp", row.TokenName, row.TokenInstance, row.Door)
			}
		})
	}

	t.Run("scoped token over /mcp", func(t *testing.T) {
		srv := httptest.NewServer(asClient(e.gateway, nightly))
		t.Cleanup(srv.Close)
		row := overMCP(t, connectHeaders(t, srv.URL, fakeupstream.V20260728, scopedToken("linear")))

		if row.TokenName != "nightly" || row.TokenInstance != "nightly@1795597200000" || row.Door != gateway.DoorMCP {
			t.Errorf("token %q, instance %q, door %q, want nightly, nightly@1795597200000, and mcp",
				row.TokenName, row.TokenInstance, row.Door)
		}
	})

	t.Run("the admin door", func(t *testing.T) {
		rec.take()

		// The caller's door is not the one recorded: Call's own is.
		e.gateway.Call(t.Context(), gateway.CallRequest{Name: "linear.create_issue", Args: json.RawMessage(`{"title":"x"}`)}, gateway.CallOptions{
			Client:     nightly,
			ClientName: "claude-code",
			Door:       gateway.DoorMCP,
			Narrow:     func() (config.Narrowing, error) { return config.Narrowing{Token: nightly.Connectors}, nil },
		})

		got := rec.take()

		if len(got) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(got))
		}

		if row := got[0]; row.Client != "claude-code" || row.TokenInstance != "nightly@1795597200000" || row.Door != gateway.DoorAdmin {
			t.Errorf("client %q, instance %q, door %q, want claude-code (asserted), nightly@1795597200000, and admin",
				row.Client, row.TokenInstance, row.Door)
		}
	})

	t.Run("no client token", func(t *testing.T) {
		rec.take()

		e.gateway.Call(t.Context(), gateway.CallRequest{Name: "linear.create_issue", Args: json.RawMessage(`{"title":"x"}`)}, gateway.CallOptions{
			Narrow: func() (config.Narrowing, error) { return config.Narrowing{}, nil },
		})

		got := rec.take()

		if len(got) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(got))
		}

		if row := got[0]; row.TokenName != "" || row.TokenInstance != "" || row.Door != gateway.DoorAdmin {
			t.Errorf("token %q, instance %q, door %q, want none, none, and admin", row.TokenName, row.TokenInstance, row.Door)
		}
	})
}

// TestCallLogNamesTheProfileTheRequestNamed: a row names the profile the
// request named, and none when it named none or was refused before it was
// narrowed, as for a profile the config doesn't define.
func TestCallLogNamesTheProfileTheRequestNamed(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{Calls: rec, Profile: profiles(map[string]*config.Scope{"acme": {}})},
	})

	tests := []struct {
		name    string
		profile string // the Wayfindr-Profile header; "" to send none
		want    string
	}{
		{"a profile", "acme", "acme"},
		{"no profile", "", ""},
		{"an unknown profile", "nope", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}

			if tt.profile != "" {
				h.Set(config.ProfileHeader, tt.profile)
			}

			rec.take()
			call(t, connectHeaders(t, e.url, fakeupstream.V20251125, h), "call_tool",
				map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}})

			got := rec.take()

			if len(got) != 1 {
				t.Fatalf("recorded %d calls, want 1", len(got))
			}

			if got[0].Profile != tt.want {
				t.Errorf("Profile = %q, want %q", got[0].Profile, tt.want)
			}
		})
	}
}

// TestCallLogDefinitionHashFollowsTheDefinitionNotTheContentHash: the
// definition hash is of the definition's bytes, so a schema-only change,
// which the catalog's content hash misses, gives the next row another hash.
func TestCallLogDefinitionHashFollowsTheDefinitionNotTheContentHash(t *testing.T) {
	rec := &recorder{}
	up := &stubUpstreams{
		res:      &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}},
		statuses: []upstream.ConnectorStatus{{Connector: "linear", State: upstream.StateReady}},
	}
	cat := &stubCatalog{tool: linearTool(t, createIssue())}
	g := gateway.New(gateway.Options{
		Upstreams: up,
		Catalog:   cat,
		Calls:     rec,
		Logger:    zerolog.Nop(),
		Sealer:    testSealer(t),
	})
	srv := httptest.NewServer(authed(g))
	t.Cleanup(srv.Close)
	cs := connect(t, srv.URL, fakeupstream.V20250618)
	args := map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}

	call(t, cs, "call_tool", args)

	first := rec.take()

	if len(first) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(first))
	}

	// Only the schema changes: title is now an integer. linearTool gives
	// both definitions the same content hash.
	changed := linearTool(t, schemaTool(map[string]any{
		"type":       "object",
		"properties": map[string]any{"title": map[string]any{"type": "integer", "description": "Issue title"}},
		"required":   []any{"title"},
	}))
	cat.set(changed)

	call(t, cs, "call_tool", args)

	second := rec.take()

	if len(second) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(second))
	}

	if second[0].Result != store.CallRejected || second[0].ErrorCase != "schema_mismatch" {
		t.Errorf("outcome %s/%s, want rejected/schema_mismatch under the new schema", second[0].Result, second[0].ErrorCase)
	}

	if bytes.Equal(first[0].DefinitionHash, second[0].DefinitionHash) {
		t.Errorf("DefinitionHash %x under both definitions, want another once the schema changed", first[0].DefinitionHash)
	}

	if want := store.DefinitionHash(changed.Definition); !bytes.Equal(second[0].DefinitionHash, want) {
		t.Errorf("DefinitionHash = %x, want store.DefinitionHash of the new definition %x", second[0].DefinitionHash, want)
	}
}

// answerTo is elicitCall answering request id of request state st with
// answer, which is nil for none, so the upstream asks again.
func answerTo(st, id string, answer *mcp.ElicitResult) *mcp.CallToolParams {
	p := elicitCall()
	p.RequestState = st

	if answer != nil {
		p.InputResponses = mcp.InputResponseMap{id: answer}
	}

	return p
}

// askRound calls call_tool with p, which must come back input_required, and
// returns its request state and the id of its one request.
func askRound(t *testing.T, cs *mcp.ClientSession, p *mcp.CallToolParams) (state, id string) {
	t.Helper()

	res, err := cs.CallTool(t.Context(), p)

	if err != nil || !res.NeedsInput() || res.RequestState == "" {
		t.Fatalf("CallTool = (%+v, %v), want input_required with a request state", res, err)
	}

	for k := range res.InputRequests {
		id = k
	}

	return res.RequestState, id
}

// stateFields is what the request state st holds, opened with the master
// key and the user that e's gateway seals under; sealStateFields seals
// fields back the same way.
func stateFields(t *testing.T, e env, st string) map[string]any {
	t.Helper()

	raw, err := base64.RawURLEncoding.DecodeString(st)

	if err != nil {
		t.Fatalf("decode the request state: %v", err)
	}

	plain, err := e.options.Sealer.Open(raw, secrets.AAD("request_state", e.options.UserID))

	if err != nil {
		t.Fatalf("open the request state: %v", err)
	}

	var fields map[string]any

	if err := json.Unmarshal(plain, &fields); err != nil {
		t.Fatalf("decode the request state: %v", err)
	}

	return fields
}

func sealStateFields(t *testing.T, e env, fields map[string]any) string {
	t.Helper()

	plain, err := json.Marshal(fields)

	if err != nil {
		t.Fatalf("encode the request state: %v", err)
	}

	return base64.RawURLEncoding.EncodeToString(e.options.Sealer.Seal(plain, secrets.AAD("request_state", e.options.UserID)))
}

// roundOf is row's round number, or "none".
func roundOf(row store.Call) string {
	if row.Round == nil {
		return "none"
	}

	return strconv.Itoa(*row.Round)
}

// wantRounds checks that rows are rounds from, from+1, and so on of one
// chain, and returns its id.
func wantRounds(t *testing.T, rows []store.Call, from int) string {
	t.Helper()

	for i, row := range rows {
		if row.Chain == "" || row.Chain != rows[0].Chain || row.Round == nil || *row.Round != from+i {
			t.Errorf("row %d: Chain %q, Round %s, want the first row's chain and round %d", i, row.Chain, roundOf(row), from+i)
		}
	}

	return rows[0].Chain
}

// wantOwnChain checks that row is round 1 of a chain of its own: none of
// the ids.
func wantOwnChain(t *testing.T, row store.Call, ids ...string) {
	t.Helper()

	if row.Chain == "" || slices.Contains(ids, row.Chain) || row.Round == nil || *row.Round != 1 {
		t.Errorf("Chain %q, Round %s, want a chain of its own at round 1 (not %v)", row.Chain, roundOf(row), ids)
	}
}

// TestCallToolRoundsOfOneCallShareAChain: each round of an input_required
// exchange is its own row, and the rounds share one chain, numbered from
// the call that asked. A call that answers nothing is a round too. Another
// call is the first round of a chain of its own.
func TestCallToolRoundsOfOneCallShareAChain(t *testing.T) {
	for _, uv := range upstreamVersions() {
		t.Run("upstream "+uv, func(t *testing.T) {
			rec := &recorder{}
			e := newEnvWith(t, envOptions{
				fakes:           map[string][]fakeupstream.Option{"linear": {fakeupstream.WithElicitation()}},
				upstreamVersion: uv,
				gateway:         gateway.Options{Calls: rec},
			})
			cs := connectWith(t, e.url, fakeupstream.V20260728, answering(true))

			rec.take()

			// Round 1 asks, round 2 answers nothing so the upstream asks
			// again, and round 3 answers.
			first, id := askRound(t, cs, elicitCall())
			second, id := askRound(t, cs, answerTo(first, id, nil))

			res, err := cs.CallTool(t.Context(), answerTo(second, id, yes()))

			if err != nil {
				t.Fatalf("CallTool with the answer: %v", err)
			}

			if got := text(t, res); res.IsError || got != wantAnswer {
				t.Errorf("third round: result (isError %v) %q, want %s", res.IsError, got, wantAnswer)
			}

			rows := rec.take()

			var results []store.CallResult

			for _, row := range rows {
				results = append(results, row.Result)
			}

			if diff := cmp.Diff([]store.CallResult{store.CallInputRequired, store.CallInputRequired, store.CallOK}, results); diff != "" {
				t.Fatalf("call log results (-want +got):\n%s", diff)
			}

			chain := wantRounds(t, rows, 1)

			if len(rows) == 3 && (rows[0].ResultFP != nil || rows[1].ResultFP != nil || rows[2].ResultFP == nil) {
				t.Errorf("ResultFP = %v, %v, %v, want none for the questions, then the answer's",
					rows[0].ResultFP, rows[1].ResultFP, rows[2].ResultFP)
			}

			// A call that answers nothing is not a round of that chain.
			askRound(t, cs, elicitCall())
			wantOwnChain(t, rec.take()[0], chain)
		})
	}
}

// TestAnswerToAStateSealedWithoutAChainStartsANewChain: a request state
// sealed before states carried a chain and a round still opens as it did,
// and its answer is taken as round 1 of a chain of its own, which the round
// after it goes on with.
func TestAnswerToAStateSealedWithoutAChainStartsANewChain(t *testing.T) {
	rec := &recorder{}
	e := newEnvWith(t, envOptions{
		fakes:           map[string][]fakeupstream.Option{"linear": {fakeupstream.WithElicitation()}},
		upstreamVersion: fakeupstream.V20260728,
		gateway:         gateway.Options{Calls: rec},
	})
	cs := connectWith(t, e.url, fakeupstream.V20260728, answering(true))

	state, id := askRound(t, cs, elicitCall())
	asked := rec.take()

	if len(asked) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(asked))
	}

	// The state as the previous code sealed it: what the gateway sealed,
	// without the two fields it has gained since.
	fields := stateFields(t, e, state)
	delete(fields, "chain")
	delete(fields, "round")

	old := sealStateFields(t, e, fields)

	// No answer, so the upstream asks again under a state of this gateway's own.
	again, id := askRound(t, cs, answerTo(old, id, nil))

	res, err := cs.CallTool(t.Context(), answerTo(again, id, yes()))

	if err != nil {
		t.Fatalf("CallTool with the answer: %v", err)
	}

	if got := text(t, res); res.IsError || got != wantAnswer {
		t.Errorf("answer after the old state: result (isError %v) %q, want %s", res.IsError, got, wantAnswer)
	}

	rows := rec.take()

	if len(rows) != 2 || rows[0].Result != store.CallInputRequired || rows[1].Result != store.CallOK {
		t.Fatalf("call log = %+v, want the old state's round, then the answer's", rows)
	}

	wantOwnChain(t, rows[0], asked[0].Chain)
	wantRounds(t, rows, 1)
}

// TestRefusedAnswerIsRound1OfAChainOfItsOwn: an answer that is refused is
// not a round of the call it says it answers, whatever refused it: a state
// this gateway didn't seal, one spent already, one sealed for another
// token instance, or a call refused before its state was looked at.
func TestRefusedAnswerIsRound1OfAChainOfItsOwn(t *testing.T) {
	t.Run("a state not sealed by this gateway", func(t *testing.T) {
		rec := &recorder{}
		e := newEnvWith(t, envOptions{
			fakes:           map[string][]fakeupstream.Option{"linear": {fakeupstream.WithElicitation()}},
			upstreamVersion: fakeupstream.V20260728,
			gateway:         gateway.Options{Calls: rec},
		})
		cs := connectWith(t, e.url, fakeupstream.V20260728, answering(true))

		state, id := askRound(t, cs, elicitCall())
		chain := wantRounds(t, rec.take(), 1)

		res, err := cs.CallTool(t.Context(), answerTo(flip(state), id, yes()))

		if err != nil {
			t.Fatalf("CallTool with a tampered state: %v", err)
		}

		if got := text(t, res); !res.IsError || !strings.Contains(got, "does not belong to this call") {
			t.Errorf("result (isError %v) %q, want the invalid request state error", res.IsError, got)
		}

		got := rec.take()

		if len(got) != 1 || got[0].ErrorKind != "invalid_request_state" {
			t.Fatalf("call log = %+v, want one invalid_request_state call", got)
		}

		wantOwnChain(t, got[0], chain)
	})

	t.Run("gated", func(t *testing.T) {
		g := newGatedEnv(t)
		c := remote("linear.*")
		state, id := g.approvedState(t, c, "")

		_, row := g.do(t, c, resume(state, id, "", yes()))
		expect(t, row, ran)

		asked := row.Chain

		// The state was taken: sent again, it is refused.
		_, row = g.do(t, c, resume(state, id, "", yes()))
		expect(t, row, badState)
		wantOwnChain(t, row, asked)

		state, id = g.approvedState(t, c, `{"n":1}`)

		// Sealed for another token instance.
		other := c
		other.Created = t0.Add(time.Minute)

		_, row = g.do(t, other, resume(state, id, `{"n":1}`, yes()))
		expect(t, row, badState)
		wantOwnChain(t, row, asked)

		// Refused before its state is looked at: the arguments don't pass
		// the schema.
		bad := gateway.CallRequest{Name: "linear.create_issue", Args: raw("{}"), Resume: &gateway.Resume{State: state}}
		_, row = g.do(t, c, bad)
		expect(t, row, outcome{"rejected", "invalid_arguments", "schema_mismatch"})
		wantOwnChain(t, row, asked)
	})
}

// wantEntry checks that row names the approval entry want (its id and
// creation instant), and that the door's answer res carries the id only
// while pending.
func wantEntry(t *testing.T, res gateway.CallResponse, row, want store.Call, pending bool) {
	t.Helper()

	if row.Approval != want.Approval || row.ApprovalCreated != want.ApprovalCreated {
		t.Errorf("call log Approval %q, ApprovalCreated %q, want %q, %q",
			row.Approval, row.ApprovalCreated, want.Approval, want.ApprovalCreated)
	}

	answer := ""

	if pending {
		answer = want.Approval
	}

	if res.Approval != answer {
		t.Errorf("CallResponse.Approval = %q, want %q: the answer names an id only while pending", res.Approval, answer)
	}
}

// TestCallLogNamesTheApprovalEntry: a row names the approval entry the call
// was about by its id and its creation instant, the pair an owner's answer
// names, since an id alone can belong to another entry after a restart. It
// is on a pending, denied, or expired refusal, and on the call that spends
// a grant; a queue_full refusal has none, and neither has a later round,
// which skips the gate. The answer the door gets still carries only a
// pending id.
func TestCallLogNamesTheApprovalEntry(t *testing.T) {
	const created = "2026-11-27T09:00:00Z" // t0, as the call log writes an instant

	// do makes r's call as c, and returns the door's answer and the row.
	do := func(t *testing.T, g *gatedEnv, c clienttoken.Client, r gateway.CallRequest) (gateway.CallResponse, store.Call) {
		t.Helper()

		res := g.gateway.Call(t.Context(), r, options(c))
		rows := g.rec.take()

		if len(rows) != 1 {
			t.Fatalf("recorded %d rows, want 1", len(rows))
		}

		return res, rows[0]
	}

	create := func(args string) gateway.CallRequest {
		return gateway.CallRequest{Name: "linear.create_issue", Args: raw(args)}
	}

	t.Run("each refusal, and the grant spent", func(t *testing.T) {
		g := newGatedEnv(t)
		c := remote("@write")
		args := `{"title":"x"}`

		res, row := do(t, g, c, create(args))
		expect(t, row, pending)

		a := g.onlyApproval(t)
		entry := store.Call{Approval: a.ID, ApprovalCreated: created}

		wantEntry(t, res, row, entry, true)

		if _, err := g.gateway.Deny(a.ID, time.Time{}); err != nil {
			t.Fatalf("Deny: %v", err)
		}

		res, row = do(t, g, c, create(args))
		expect(t, row, denied)

		wantEntry(t, res, row, entry, false)

		g.advance(24 * time.Hour)

		res, row = do(t, g, c, create(args))
		expect(t, row, expired)

		wantEntry(t, res, row, entry, false)

		// The entry is gone, so the same call pends again: a new entry,
		// created a day later.
		res, row = do(t, g, c, create(args))
		expect(t, row, pending)

		b := g.onlyApproval(t)

		if b.ID == a.ID {
			t.Fatalf("approval id after the expiry %s, want a new one: %s is retired", b.ID, a.ID)
		}

		entry = store.Call{Approval: b.ID, ApprovalCreated: "2026-11-28T09:00:00Z"}

		wantEntry(t, res, row, entry, true)

		if _, err := g.gateway.Approve(b.ID, time.Time{}); err != nil {
			t.Fatalf("Approve: %v", err)
		}

		res, row = do(t, g, c, create(args))
		expect(t, row, ran)

		// The call that spends the grant names the entry it spent.
		wantEntry(t, res, row, entry, false)
	})

	t.Run("a full queue refuses without an entry", func(t *testing.T) {
		g := newGatedEnv(t)
		c := remote("@write")

		for i := range 8 {
			_, row := do(t, g, c, create(fmt.Sprintf(`{"title":"%d"}`, i)))
			expect(t, row, pending)

			if row.Approval == "" || row.ApprovalCreated != created {
				t.Errorf("pending call %d: Approval %q, ApprovalCreated %q, want its entry's", i, row.Approval, row.ApprovalCreated)
			}
		}

		res, row := do(t, g, c, create(`{"title":"ninth"}`))
		expect(t, row, full)

		wantEntry(t, res, row, store.Call{}, false)
	})

	t.Run("later rounds", func(t *testing.T) {
		g := newGatedEnv(t)
		c := remote("linear.*")
		elicit := gateway.CallRequest{Name: "linear." + fakeupstream.ToolElicit}

		_, row := do(t, g, c, elicit)
		expect(t, row, pending)

		a := g.onlyApproval(t)

		if _, err := g.gateway.Approve(a.ID, time.Time{}); err != nil {
			t.Fatalf("Approve: %v", err)
		}

		// The call that asked spent the grant, so its row names it.
		res, row := do(t, g, c, elicit)

		if row.Result != store.CallInputRequired {
			t.Fatalf("call log %+v, want input_required", outcomeOf(row))
		}

		wantEntry(t, res, row, store.Call{Approval: a.ID, ApprovalCreated: created}, false)

		// The id of the question, which every round asks again under.
		var id string

		for k := range res.Result.InputRequests {
			id = k
		}

		// round answers the question of request state st, with answer or
		// with none, so the upstream asks again.
		round := func(st string, answer *mcp.ElicitResult) (gateway.CallResponse, store.Call) {
			t.Helper()

			r := elicit
			r.Resume = &gateway.Resume{State: st}

			if answer != nil {
				r.Resume.Responses = mcp.InputResponseMap{id: answer}
			}

			return do(t, g, c, r)
		}

		res, row = round(res.Result.RequestState, nil)

		if row.Result != store.CallInputRequired {
			t.Fatalf("unanswered round: %+v, want input_required", outcomeOf(row))
		}

		// The rounds after the one that spent the grant skip the gate.
		wantEntry(t, res, row, store.Call{}, false)

		res, row = round(res.Result.RequestState, yes())
		expect(t, row, ran)

		wantEntry(t, res, row, store.Call{}, false)
	})

	t.Run("the same id after a restart is another entry", func(t *testing.T) {
		// The daemon's clock may read in any zone; a row's instant is UTC.
		zoned := t0.In(time.FixedZone("UTC+2", 2*60*60))

		before := newGatedEnvIDs(t, zeros{})
		before.now.Store(&zoned)

		c := remote("@write")

		_, first := before.call(t, c, "create_issue", `{"title":"harmless"}`)
		expect(t, first, pending)

		shown := before.onlyApproval(t)

		if first.Approval != "0000" || first.ApprovalCreated != created {
			t.Errorf("before the restart: Approval %q, ApprovalCreated %q, want 0000 and %s, whatever the clock's zone",
				first.Approval, first.ApprovalCreated, created)
		}

		// The daemon restarts a little over an hour later; the agent's
		// next call draws the same id for another call.
		g := newGatedEnvIDs(t, zeros{})
		g.advance(time.Hour + 123456789*time.Nanosecond)

		res, live := do(t, g, c, create(`{"title":"harmful"}`))
		expect(t, live, pending)

		if live.Approval != shown.ID {
			t.Fatalf("approval id after the restart %q, want %q again", live.Approval, shown.ID)
		}

		// So only the pair tells the two entries apart.
		wantEntry(t, res, live, store.Call{Approval: "0000", ApprovalCreated: "2026-11-27T10:00:00.123456789Z"}, true)
	})
}

package gateway_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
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

// captureClasses is a gateway.Options.Capture that captures classes, each
// covering only itself, each payload up to maxBytes, with the call log on
// (a positive retention, as the daemon's config defaults to). None is
// capture off.
func captureClasses(maxBytes int, classes ...string) func() config.Calls {
	return func() config.Calls {
		return config.Calls{
			Retention:       config.Duration{Duration: config.DefaultCallRetention},
			Capture:         classes,
			CaptureMaxBytes: maxBytes,
		}
	}
}

// captureAll is captureClasses for every class.
func captureAll(maxBytes int) func() config.Calls {
	return captureClasses(maxBytes, "@read", "@write", "@destructive")
}

// A 2026-07-28 fake's result, as the agent gets it: its JSON starts with
// the server's _meta (SEP-2575) and ends with the resultType the protocol
// carries (SEP-2322). What a sealed result opens to is built from both.
const (
	fakeMeta = `{"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"fakeupstream","version":"v0"}},`
	complete = `,"resultType":"complete"}`
)

// captureEnv is a gateway over the linear and gmail fakes, with its call
// log in rec and its log in logs. linear has create_issue (write),
// search_issues (read), and the destructive fail, elicit, and sample.
type captureEnv struct {
	env
	rec  *recorder
	logs *lockedBuffer
}

func newCaptureEnv(t *testing.T, o gateway.Options) *captureEnv {
	t.Helper()

	c := &captureEnv{rec: &recorder{}, logs: &lockedBuffer{}}
	o.Calls = c.rec
	c.env = newEnvWith(t, envOptions{
		fakes: map[string][]fakeupstream.Option{
			"linear": {fakeupstream.WithTools(createIssue(), searchIssues()), fakeupstream.WithFailingTool(),
				fakeupstream.WithSampling(), fakeupstream.WithElicitation()},
			"gmail": {gmailTools()},
		},
		// Synced with every tool exposed, so a live policy can hide one
		// the catalog still holds.
		gateway:         o,
		upstreamVersion: fakeupstream.V20260728,
		logs:            c.logs,
	})

	return c
}

// do makes r's call through the admin door with opts, and returns the
// result and the one call-log row it made.
func (c *captureEnv) do(t *testing.T, r gateway.CallRequest, opts gateway.CallOptions) (*mcp.CallToolResult, store.Call) {
	t.Helper()

	res := c.gateway.Call(t.Context(), r, opts).Result
	rows := c.rec.take()

	if len(rows) != 1 {
		t.Fatalf("call recorded %d call-log rows, want 1", len(rows))
	}

	return res, rows[0]
}

// call makes linear.<tool>'s call with args (JSON, "" for none), as the
// default token, which can answer a question.
func (c *captureEnv) call(t *testing.T, tool, args string) (*mcp.CallToolResult, store.Call) {
	t.Helper()

	return c.do(t, gateway.CallRequest{Name: "linear." + tool, Args: raw(args)}, options(clienttoken.Default()))
}

// opened is what sealed, a call's field payload, opens to, under the AAD as
// ADR 0026 lays it out: the user, the row's id, and the field. It is built
// here from the record, not through gateway.OpenPayload, so that function
// is checked against something independent of it.
func opened(t *testing.T, s *secrets.Sealer, userID, id, field string, sealed []byte) []byte {
	t.Helper()

	plain, err := s.Open(sealed, secrets.AAD("calls", userID, id, field))

	if err != nil {
		t.Fatalf("open the %s payload of call %s: %v", field, id, err)
	}

	return plain
}

// openRow is opened on c's gateway's sealer and user, for row's field.
func (c *captureEnv) openRow(t *testing.T, row store.Call, field string, sealed []byte) []byte {
	t.Helper()

	return opened(t, c.options.Sealer, c.options.UserID, row.ID, field, sealed)
}

// wantNoPayload checks that row holds nothing captured: not captured, no
// payloads, no cut flags.
func wantNoPayload(t *testing.T, row store.Call) {
	t.Helper()

	if row.Captured || row.ArgsSealed != nil || row.ResultSealed != nil || row.ArgsCut || row.ResultCut {
		t.Errorf("row Captured %v, ArgsSealed %x, ResultSealed %x, ArgsCut %v, ResultCut %v, want nothing captured",
			row.Captured, row.ArgsSealed, row.ResultSealed, row.ArgsCut, row.ResultCut)
	}
}

// wantArgs checks that row keeps args, its call's arguments as sent, sealed:
// Captured set, the arguments sealed and opening to exactly args, no cut,
// and a result payload only when wantResult says so.
func (c *captureEnv) wantArgs(t *testing.T, row store.Call, args string, wantResult bool) {
	t.Helper()

	if !row.Captured || row.ArgsSealed == nil {
		t.Fatalf("row Captured %v, ArgsSealed %x, want the arguments sealed", row.Captured, row.ArgsSealed)
	}

	if got := c.openRow(t, row, gateway.PayloadArgs, row.ArgsSealed); string(got) != args {
		t.Errorf("arguments open to %q, want them exactly as sent: %q", got, args)
	}

	if row.ArgsCut {
		t.Error("ArgsCut set, want clear: the arguments were not cut")
	}

	if got := row.ResultSealed != nil; got != wantResult {
		t.Errorf("ResultSealed %x, want a result payload: %v", row.ResultSealed, wantResult)
	}
}

// TestCallLogGivesEveryRowAUUIDv7ID: the gateway mints each row's id when
// the call ends, captured or not, so that a captured call's payloads can be
// bound to their row before the row is queued (ADR 0026). It is a UUIDv7 in
// canonical form, and no two rows share one.
func TestCallLogGivesEveryRowAUUIDv7ID(t *testing.T) {
	c := newCaptureEnv(t, gateway.Options{})

	_, ran := c.call(t, "create_issue", `{"title":"x"}`)
	_, refusedAfter := c.call(t, "create_issue", `{}`)
	_, refusedBefore := c.call(t, "nope", "")

	seen := map[string]bool{}

	for i, row := range []store.Call{ran, refusedAfter, refusedBefore} {
		id, err := uuid.Parse(row.ID)

		if err != nil || id.Version() != 7 || id.Variant() != uuid.RFC4122 || id.String() != row.ID {
			t.Errorf("row %d: ID %q, want a canonical UUIDv7 (parse error %v, version %d, variant %d)",
				i, row.ID, err, id.Version(), id.Variant())
		}

		if seen[row.ID] {
			t.Errorf("row %d: ID %q was given to another row too", i, row.ID)
		}

		seen[row.ID] = true
	}

	if len(seen) != 3 {
		t.Errorf("%d distinct ids, want 3", len(seen))
	}
}

// TestCaptureReadsItsSettingsOncePerCall: Options.Capture is read once per
// call_tool call, before the call runs, however the call ends, and never
// for a search. So a call is captured by one setting from start to finish,
// and a reload applies from the next call on (ADR 0026).
func TestCaptureReadsItsSettingsOncePerCall(t *testing.T) {
	reads := 0
	on := captureClasses(4096, "@write")

	c := newCaptureEnv(t, gateway.Options{Capture: func() config.Calls {
		reads++

		// The settings as a reload changes them: on for the first call
		// only, as if the owner had turned capture off during it.
		if reads > 1 {
			return config.Calls{}
		}

		return on()
	}})

	_, row := c.call(t, "create_issue", `{"title":"x"}`)
	c.wantArgs(t, row, `{"title":"x"}`, true)

	if reads != 1 {
		t.Errorf("Capture read %d times for one call, want once", reads)
	}

	// Off from the next call, a refusal included.
	_, row = c.call(t, "create_issue", `{"title":"x"}`)
	wantNoPayload(t, row)

	_, row = c.call(t, "nope", "")
	wantNoPayload(t, row)

	if reads != 3 {
		t.Errorf("Capture read %d times for three calls, want once each", reads)
	}

	search(t, connect(t, c.url, fakeupstream.V20250618), map[string]any{"query": "issue"})

	if reads != 3 {
		t.Errorf("Capture read %d times after a search_tools call too, want it never read for one", reads)
	}
}

// TestCaptureKeepsNothingUnlessTheCallResolvesToAListedClass: capture is
// off until the owner lists a class (ADR 0026). With no Capture, with an
// empty list, or with a list that doesn't name the tool's class, a row is
// as it was before capture: nothing sealed, not captured, no cut. Each
// class covers only itself, as an approval entry does: @write captures
// neither a read tool nor a destructive one.
func TestCaptureKeepsNothingUnlessTheCallResolvesToAListedClass(t *testing.T) {
	tests := []struct {
		name    string
		capture func() config.Calls
		tool    string
		class   string
		// result is how the tool's call ends: fail answers with an error.
		result store.CallResult
	}{
		{"no Capture option", nil, "create_issue", "write", store.CallOK},
		{"an empty capture list", captureClasses(4096), "create_issue", "write", store.CallOK},
		{"@read leaves out a write tool", captureClasses(4096, "@read"), "create_issue", "write", store.CallOK},
		{"@write leaves out a read tool", captureClasses(4096, "@write"), "search_issues", "read", store.CallOK},
		{"@write leaves out a destructive tool", captureClasses(4096, "@write"), fakeupstream.ToolFail, "destructive", store.CallToolError},
		{"@destructive leaves out a write tool", captureClasses(4096, "@destructive"), "create_issue", "write", store.CallOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCaptureEnv(t, gateway.Options{Capture: tt.capture})

			_, row := c.call(t, tt.tool, `{"title":"x"}`)

			// The call resolved and ran: nothing here refused it early.
			if row.Result != tt.result || row.Class != tt.class || row.Duration == nil {
				t.Fatalf("outcome %s, class %q, duration %v, want %s, %q, and a call: the call resolved and ran",
					row.Result, row.Class, row.Duration, tt.result, tt.class)
			}

			wantNoPayload(t, row)

			if row.ID == "" {
				t.Error("ID is empty, want the row's id minted whether or not it is captured")
			}
		})
	}
}

// TestCaptureKeepsNothingWhileTheCallLogIsOff: capture needs the call log
// (ADR 0026). While [calls] retention is "0s" nothing is recorded, so a
// call that capture covers is not sealed either, and a cut flag or a
// large payload costs it nothing: its row still reaches the call log,
// which drops it, holding nothing captured, as a call capture never
// covered does. With a positive retention the same call is captured.
func TestCaptureKeepsNothingWhileTheCallLogIsOff(t *testing.T) {
	tests := []struct {
		name string
		// retention is [calls] retention, as the config writes it.
		retention string
		captured  bool
	}{
		{"the call log off", "0s", false},
		{"the call log on", "720h", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var retention config.Duration

			if err := retention.UnmarshalText([]byte(tt.retention)); err != nil {
				t.Fatalf("parse retention %q: %v", tt.retention, err)
			}

			// Capture on for create_issue's class, under that retention.
			c := newCaptureEnv(t, gateway.Options{Capture: func() config.Calls {
				return config.Calls{Retention: retention, Capture: []string{"@write"}, CaptureMaxBytes: 65536}
			}})

			res, row := c.call(t, "create_issue", `{"title":"x"}`)

			expect(t, row, ran)

			// The call itself is as ever: the upstream's echo comes back.
			if got := text(t, res); res.IsError || got != `{"title":"x"}` {
				t.Errorf("the call itself: (isError %v) %q, want the upstream's echo", res.IsError, got)
			}

			if !tt.captured {
				wantNoPayload(t, row)

				return
			}

			c.wantArgs(t, row, `{"title":"x"}`, true)
		})
	}
}

// TestCaptureKeepsNothingOfACallRefusedBeforeTheLookup: only a call whose
// catalog lookup succeeded has a class to capture by (ADR 0026). A call the
// gateway refuses before that keeps nothing, with capture on for every
// class: a bad or unqualified name, a connector that isn't configured or
// that the client token leaves out, a tool hidden by name, a tool missing
// from the catalog, and a lookup that fails. The checks before the lookup
// stay as they were; nothing is looked up just for capture.
func TestCaptureKeepsNothingOfACallRefusedBeforeTheLookup(t *testing.T) {
	const secret = "s3cret-7f1c"

	args := `{"title":"` + secret + `"}`
	nightly := clienttoken.Client{Name: "nightly", Connectors: []string{"linear"}}
	hiddenByName := func(string) config.ToolPolicy { return config.ToolPolicy{"!create_*"} }

	tests := []struct {
		name   string
		policy func(string) config.ToolPolicy
		client clienttoken.Client
		r      gateway.CallRequest
		want   outcome
	}{
		{"a missing name", nil, clienttoken.Default(),
			gateway.CallRequest{Args: raw(args)}, outcome{"rejected", "invalid_name", "missing_name"}},
		{"an unqualified name", nil, clienttoken.Default(),
			gateway.CallRequest{Name: "create_issue", Args: raw(args)}, outcome{"rejected", "invalid_name", "unqualified"}},
		{"a connector that isn't configured", nil, clienttoken.Default(),
			gateway.CallRequest{Name: "slack.send", Args: raw(args)}, outcome{"rejected", "unknown_tool", "no_connector"}},
		{"a connector the token leaves out", nil, nightly,
			gateway.CallRequest{Name: "gmail.get_thread", Args: raw(args)}, outcome{"rejected", "unknown_tool", "no_connector"}},
		{"a tool the tools list hides by name", hiddenByName, clienttoken.Default(),
			gateway.CallRequest{Name: "linear.create_issue", Args: raw(args)}, outcome{"rejected", "unknown_tool", "hidden_by_policy"}},
		{"a tool missing from the catalog", nil, clienttoken.Default(),
			gateway.CallRequest{Name: "linear.nope", Args: raw(args)}, outcome{"rejected", "unknown_tool", "not_in_catalog"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCaptureEnv(t, gateway.Options{Capture: captureAll(4096), Policy: tt.policy})

			_, row := c.do(t, tt.r, options(tt.client))

			expect(t, row, tt.want)
			wantNoPayload(t, row)

			// Not in the clear either: a refusal before the lookup
			// echoes nothing of the arguments.
			if b, _ := json.Marshal(row); bytes.Contains(b, []byte(secret)) {
				t.Errorf("the row holds the arguments in the clear:\n%s", b)
			}

			if strings.Contains(c.logs.String(), secret) {
				t.Errorf("the log holds the arguments:\n%s", c.logs.String())
			}
		})
	}

	t.Run("a lookup that fails", func(t *testing.T) {
		rec := &recorder{}
		g := gateway.New(gateway.Options{
			Upstreams: &stubUpstreams{statuses: []upstream.ConnectorStatus{{Connector: "broken", State: upstream.StateReady}}},
			Catalog:   &stubCatalog{},
			Calls:     rec,
			Logger:    zerolog.Nop(),
			Sealer:    testSealer(t),
			Capture:   captureAll(4096),
		})

		g.Call(t.Context(), gateway.CallRequest{Name: "broken.anything", Args: raw(args)}, options(clienttoken.Default()))

		rows := rec.take()

		if len(rows) != 1 {
			t.Fatalf("recorded %d calls, want 1", len(rows))
		}

		expect(t, rows[0], outcome{"failed", "internal", "catalog"})
		wantNoPayload(t, rows[0])
	})
}

// TestCaptureKeepsTheArgumentsOfACallRefusedAfterTheLookup: once the lookup
// succeeded the call has a class, and a selected class is captured however
// the call then ends (ADR 0026). A refusal after that, by the schema, by
// the class policy, or by a profile, keeps its arguments exactly as sent,
// so that "captured, no arguments" can't be mistaken for an expired
// payload; nothing came back, so no result is sealed.
func TestCaptureKeepsTheArgumentsOfACallRefusedAfterTheLookup(t *testing.T) {
	const secret = "s3cret-7f1c"

	args := `{"title":"` + secret + `"}`
	readOnly := func(string) config.ToolPolicy { return config.ToolPolicy{"@read"} }
	byProfile := func() (config.Narrowing, error) {
		return config.Narrowing{
			ProfileName: "acme",
			Profile:     &config.Scope{Tools: map[string]config.ToolPolicy{"linear": {"@read"}}},
		}, nil
	}

	tests := []struct {
		name   string
		policy func(string) config.ToolPolicy
		narrow func() (config.Narrowing, error)
		args   string
		want   outcome
	}{
		{"a schema mismatch", nil, nil, `{}`, outcome{"rejected", "invalid_arguments", "schema_mismatch"}},
		{"arguments that aren't an object", nil, nil, `[1,2]`, outcome{"rejected", "invalid_arguments", "not_object"}},
		{"a class the tools list hides", readOnly, nil, args, outcome{"rejected", "unknown_tool", "hidden_by_policy"}},
		{"a class the profile hides", nil, byProfile, args, outcome{"rejected", "unknown_tool", "hidden_by_profile"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCaptureEnv(t, gateway.Options{Capture: captureClasses(4096, "@write"), Policy: tt.policy})

			opts := options(clienttoken.Default())

			if tt.narrow != nil {
				opts.Narrow = tt.narrow
			}

			_, row := c.do(t, gateway.CallRequest{Name: "linear.create_issue", Args: raw(tt.args)}, opts)

			expect(t, row, tt.want)
			c.wantArgs(t, row, tt.args, false)

			if bytes.Contains(row.ArgsSealed, []byte(secret)) {
				t.Errorf("the sealed arguments hold %q in the clear", secret)
			}

			if strings.Contains(c.logs.String(), secret) {
				t.Errorf("the log holds the arguments:\n%s", c.logs.String())
			}
		})
	}
}

// TestCaptureKeepsTheArgumentsOfAHeldCall: a call the approval gate holds
// is refused after its lookup, so with capture on for its class its
// arguments are kept sealed like any other captured call's, pending or
// denied (ADR 0026, Held calls; the maintainer's decision of 2026-12-19,
// which this pins). The queue's own copy is still in memory only, and the
// call log never holds the arguments in the clear.
func TestCaptureKeepsTheArgumentsOfAHeldCall(t *testing.T) {
	const secret = "s3cret-7f1c"

	g := newGatedEnv(t)
	g.options.Capture = captureClasses(65536, "@write")
	// The gateway as a reload would build it: the same upstreams, catalog,
	// clock, and master key, with capture on.
	g.restart()

	c := remote("@write")
	args := `{"title":"` + secret + `"}`

	_, row := g.call(t, c, "create_issue", args)

	expect(t, row, pending)

	if !row.Captured || row.ResultSealed != nil {
		t.Fatalf("held call: Captured %v, ResultSealed %x, want captured with no result", row.Captured, row.ResultSealed)
	}

	if got := opened(t, g.options.Sealer, g.options.UserID, row.ID, gateway.PayloadArgs, row.ArgsSealed); string(got) != args {
		t.Errorf("a held call's arguments open to %q, want %q", got, args)
	}

	a := g.onlyApproval(t)

	if _, err := g.gateway.Deny(a.ID, time.Time{}); err != nil {
		t.Fatalf("Deny: %v", err)
	}

	_, row = g.call(t, c, "create_issue", args)

	expect(t, row, denied)

	if got := opened(t, g.options.Sealer, g.options.UserID, row.ID, gateway.PayloadArgs, row.ArgsSealed); string(got) != args {
		t.Errorf("a denied call's arguments open to %q, want %q", got, args)
	}

	if b, _ := json.Marshal(row); bytes.Contains(b, []byte(secret)) {
		t.Errorf("the row holds the arguments in the clear:\n%s", b)
	}

	if strings.Contains(g.logs.String(), secret) {
		t.Errorf("the log holds the arguments:\n%s", g.logs.String())
	}

	// Approved, the call runs, and is captured like any other: its
	// result, the upstream's echo, is sealed too.
	if _, err := g.gateway.Approve(a.ID, time.Time{}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	_, row = g.call(t, c, "create_issue", args)

	expect(t, row, ran)

	if got := opened(t, g.options.Sealer, g.options.UserID, row.ID, gateway.PayloadResult, row.ResultSealed); string(got) != fakeMeta+`"content":[{"type":"text","text":"{\"title\":\"`+secret+`\"}"}]`+complete {
		t.Errorf("the approved call's result opens to %q, want the echo's JSON", got)
	}
}

// TestCaptureSealsWhatTheCallSentAndGotBack: a captured call keeps its
// arguments exactly as sent, and the result when one came back, ok or an
// isError one. Each opens under the AAD of its own field and row, through
// the spec's layout as through gateway.OpenPayload. A question, a refusal,
// and a failure bring no result back, so their rows keep only the
// arguments. A call that sent no arguments has a sealed empty value, which
// is told from an expired payload by being there (ADR 0026).
func TestCaptureSealsWhatTheCallSentAndGotBack(t *testing.T) {
	c := newCaptureEnv(t, gateway.Options{Capture: captureAll(65536)})

	t.Run("ok, with the arguments as written", func(t *testing.T) {
		const (
			// As written, whitespace included.
			sent = "{ \"title\": \"x\" }"
			// The fake echoes what it decoded, compact, as one text block.
			echo     = `{"title":"x"}`
			echoJSON = fakeMeta + `"content":[{"type":"text","text":"{\"title\":\"x\"}"}]` + complete
		)

		res, row := c.call(t, "create_issue", sent)

		expect(t, row, ran)

		if !row.Captured || row.ResultSealed == nil || row.ResultCut {
			t.Fatalf("Captured %v, ResultSealed %x, ResultCut %v, want captured, a result, and no cut",
				row.Captured, row.ResultSealed, row.ResultCut)
		}

		if got := text(t, res); got != echo {
			t.Fatalf("the upstream's echo %q, want %q", got, echo)
		}

		if got := c.openRow(t, row, gateway.PayloadArgs, row.ArgsSealed); string(got) != sent {
			t.Errorf("arguments open to %q, want them as written: %q", got, sent)
		}

		if got := c.openRow(t, row, gateway.PayloadResult, row.ResultSealed); string(got) != echoJSON {
			t.Errorf("result opens to %q, want the result's JSON %q", got, echoJSON)
		}

		// The same through the exported functions, for the daemon.
		if got, err := gateway.OpenPayload(c.options.Sealer, c.options.UserID, row.ID, gateway.PayloadArgs, row.ArgsSealed); err != nil || string(got) != sent {
			t.Errorf("OpenPayload: %q, %v, want the arguments", got, err)
		}

		if got, err := c.gateway.OpenPayload(row, gateway.PayloadResult, row.ResultSealed); err != nil || string(got) != echoJSON {
			t.Errorf("Gateway.OpenPayload: %q, %v, want the result", got, err)
		}
	})

	t.Run("a tool error", func(t *testing.T) {
		_, row := c.call(t, fakeupstream.ToolFail, `{"message":"no"}`)

		expect(t, row, outcome{"tool_error", "", ""})

		if got := c.openRow(t, row, gateway.PayloadResult, row.ResultSealed); string(got) != fakeMeta+`"content":[{"type":"text","text":"no"}],"isError":true`+complete {
			t.Errorf("an isError result opens to %q, want the result's JSON, isError included", got)
		}

		c.wantArgs(t, row, `{"message":"no"}`, true)
	})

	t.Run("a question", func(t *testing.T) {
		res, row := c.call(t, fakeupstream.ToolElicit, `{"q":"x"}`)

		expect(t, row, outcome{"input_required", "", ""})

		if len(res.InputRequests) != 1 {
			t.Fatalf("result has %d input requests, want the one the tool asked", len(res.InputRequests))
		}

		c.wantArgs(t, row, `{"q":"x"}`, false)
	})

	t.Run("a failure", func(t *testing.T) {
		_, row := c.call(t, fakeupstream.ToolSample, `{"q":"x"}`)

		expect(t, row, outcome{"failed", "interactive_input", "sampling"})

		c.wantArgs(t, row, `{"q":"x"}`, false)
	})

	for _, tt := range []struct {
		name string
		args string
	}{
		{"no arguments", ""},
		{"null arguments", "null"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, row := c.call(t, "search_issues", tt.args)

			expect(t, row, ran)

			if !row.Captured || row.ArgsSealed == nil {
				t.Fatalf("Captured %v, ArgsSealed %x, want the arguments sealed even though there are none", row.Captured, row.ArgsSealed)
			}

			if got := c.openRow(t, row, gateway.PayloadArgs, row.ArgsSealed); len(got) != 0 {
				t.Errorf("no arguments open to %q, want an empty value", got)
			}

			// The fake is given {} for none, and echoes it.
			if got := c.openRow(t, row, gateway.PayloadResult, row.ResultSealed); string(got) != fakeMeta+`"content":[{"type":"text","text":"{}"}]`+complete {
				t.Errorf("result opens to %q, want the echo of {}", got)
			}
		})
	}
}

// TestCaptureSealsASecretAndKeepsTheErrorTextAsItWas: a payload can hold a
// secret, which is why it is sealed: the ciphertext doesn't contain it, and
// opening gives it back. The error excerpt is not sealed, and stays exactly
// as ADR 0014 kept it, on one line, printable, URL query strings masked,
// with capture on and with it off: ending it was declined by the
// maintainer (ADR 0026). Nothing of the call reaches the gateway's log.
func TestCaptureSealsASecretAndKeepsTheErrorTextAsItWas(t *testing.T) {
	const secret = "s3cret-7f1c"

	// The arguments, and the isError result, as JSON text; then the
	// excerpt as the call log always kept it.
	const (
		args    = `{"message":"Bad filter for ` + secret + `.\n\n  See https://api.example.com/docs?token=` + secret + ` for \u001b[2Jhelp."}`
		message = `Bad filter for ` + secret + `.\n\n  See https://api.example.com/docs?token=` + secret + ` for \u001b[2Jhelp."`
		result  = fakeMeta + `"content":[{"type":"text","text":"` + message + `}],"isError":true` + complete
		excerpt = "Bad filter for " + secret + ". See https://api.example.com/docs?REDACTED for \uFFFD[2Jhelp."
	)

	on := newCaptureEnv(t, gateway.Options{Capture: captureClasses(65536, "@destructive")})

	_, row := on.call(t, fakeupstream.ToolFail, args)

	expect(t, row, outcome{"tool_error", "", ""})

	if bytes.Contains(row.ArgsSealed, []byte(secret)) || bytes.Contains(row.ResultSealed, []byte(secret)) {
		t.Errorf("a sealed payload holds %q in the clear (args %x, result %x)", secret, row.ArgsSealed, row.ResultSealed)
	}

	if got := on.openRow(t, row, gateway.PayloadArgs, row.ArgsSealed); string(got) != args {
		t.Errorf("arguments open to %q, want %q", got, args)
	}

	if got := on.openRow(t, row, gateway.PayloadResult, row.ResultSealed); string(got) != result {
		t.Errorf("result opens to %q, want %q", got, result)
	}

	if row.ErrorText != excerpt {
		t.Errorf("with capture on: ErrorText = %q, want the excerpt as it always was: %q", row.ErrorText, excerpt)
	}

	if strings.Contains(on.logs.String(), secret) {
		t.Errorf("the log holds the secret:\n%s", on.logs.String())
	}

	off := newCaptureEnv(t, gateway.Options{})

	_, row = off.call(t, fakeupstream.ToolFail, args)

	wantNoPayload(t, row)

	if row.ErrorText != excerpt {
		t.Errorf("with capture off: ErrorText = %q, want the excerpt as it always was: %q", row.ErrorText, excerpt)
	}
}

// TestCaptureNamesNonTextContentInsteadOfKeepingIt: a result's content
// blocks that are not text are replaced, in the sealed copy only, by a text
// block naming the block's type and its size in bytes, the length of the
// block's JSON encoding, so the bytes of an image, a sound, an embedded
// file, or a link are not copied into the store (ADR 0026). Text blocks,
// and everything else in the result, are as the agent got them, and the
// client still receives every original block.
func TestCaptureNamesNonTextContentInsteadOfKeepingIt(t *testing.T) {
	// Each block's JSON encoding, as the SDK writes it: its size in bytes.
	const (
		imageJSON    = `{"type":"image","mimeType":"image/png","data":"iVBORw=="}`
		audioJSON    = `{"type":"audio","mimeType":"audio/wav","data":"UklGRg=="}`
		resourceJSON = `{"type":"resource","resource":{"uri":"file:///etc/hosts","text":"127.0.0.1 localhost"}}`
		linkJSON     = `{"type":"resource_link","uri":"https://example.com/a?token=s3cret-7f1c","name":"a"}`
	)

	original := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "Here it is:"},
		&mcp.ImageContent{MIMEType: "image/png", Data: []byte{0x89, 0x50, 0x4e, 0x47}},
		&mcp.AudioContent{MIMEType: "audio/wav", Data: []byte("RIFF")},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "file:///etc/hosts", Text: "127.0.0.1 localhost"}},
		&mcp.ResourceLink{URI: "https://example.com/a?token=s3cret-7f1c", Name: "a"},
		&mcp.TextContent{Text: "A text block with a s3cret-7f1c in it is kept."},
	}}

	before, err := json.Marshal(original)

	if err != nil {
		t.Fatal(err)
	}

	rec := &recorder{}
	s := testSealer(t)
	up := &stubUpstreams{res: original, statuses: []upstream.ConnectorStatus{{Connector: "linear", State: upstream.StateReady}}}
	g := gateway.New(gateway.Options{
		Upstreams: up,
		Catalog:   &stubCatalog{tool: linearTool(t, createIssue())},
		Calls:     rec,
		Logger:    zerolog.Nop(),
		Sealer:    s,
		Capture:   captureAll(65536),
	})

	res := g.Call(t.Context(), gateway.CallRequest{Name: "linear.create_issue", Args: raw(`{"title":"x"}`)}, options(clienttoken.Default())).Result

	rows := rec.take()

	if len(rows) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(rows))
	}

	row := rows[0]

	expect(t, row, ran)

	plain := opened(t, s, row.UserID, row.ID, gateway.PayloadResult, row.ResultSealed)

	want := `{"content":[{"type":"text","text":"Here it is:"},` +
		`{"type":"text","text":"[image content block, ` + strconv.Itoa(len(imageJSON)) + ` bytes]"},` +
		`{"type":"text","text":"[audio content block, ` + strconv.Itoa(len(audioJSON)) + ` bytes]"},` +
		`{"type":"text","text":"[resource content block, ` + strconv.Itoa(len(resourceJSON)) + ` bytes]"},` +
		`{"type":"text","text":"[resource_link content block, ` + strconv.Itoa(len(linkJSON)) + ` bytes]"},` +
		`{"type":"text","text":"A text block with a s3cret-7f1c in it is kept."}]}`

	if string(plain) != want {
		t.Errorf("the sealed result (-want +got):\n%s\n%s", want, plain)
	}

	for _, kept := range []string{"iVBORw==", "UklGRg==", "localhost", "token=s3cret"} {
		if bytes.Contains(row.ResultSealed, []byte(kept)) {
			t.Errorf("the sealed result holds %q, a non-text block's bytes, in the clear", kept)
		}
	}

	// The client's result is the upstream's, untouched.
	after, err := json.Marshal(res)

	if err != nil {
		t.Fatal(err)
	}

	if string(before) != string(after) || len(res.Content) != 6 {
		t.Errorf("the result changed (-before +after):\n%s\n%s", before, after)
	}

	if img, ok := res.Content[1].(*mcp.ImageContent); !ok || img.MIMEType != "image/png" || !bytes.Equal(img.Data, []byte{0x89, 0x50, 0x4e, 0x47}) {
		t.Errorf("content[1] is %T %+v, want the image the upstream sent", res.Content[1], res.Content[1])
	}
}

// logLine is one line of the gateway's log, as JSON, with the fields the
// tests read.
type logLine struct {
	Level   string `json:"level"`
	Error   string `json:"error"`
	CallID  string `json:"call_id"`
	Message string `json:"message"`
}

// logLines is the lines in logs, the gateway's log, whose message is
// message, in order.
func logLines(t *testing.T, logs *lockedBuffer, message string) []logLine {
	t.Helper()

	var lines []logLine

	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}

		var l logLine

		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("the log line %q is not JSON: %v", line, err)
		}

		if l.Message == message {
			lines = append(lines, l)
		}
	}

	return lines
}

// TestCaptureRecordsACallWithoutItsResultWhenTheResultDoesNotEncode: a
// captured call whose result cannot be encoded costs the call nothing, and
// its row only the result. The SDK's own block types are the only
// mcp.Content implementations, so the block that fails is an image whose
// _meta holds an invalid number, which JSON refuses: its MarshalJSON fails, as no
// upstream's can, since _meta arrives as JSON. The client gets the
// upstream's result as it came back, the row is recorded with its
// arguments sealed and no result, and one warning names the Go type that
// failed and the call's id. Nothing of either payload is in the clear, in
// the row or the log. A call that capture does not cover never encodes its
// result, so it logs no such warning (ADR 0026).
func TestCaptureRecordsACallWithoutItsResultWhenTheResultDoesNotEncode(t *testing.T) {
	const (
		argsSecret   = "s3cret-7f1c"
		resultSecret = "s3cret-9d2e"
		args         = `{"title":"` + argsSecret + `"}`
		warning      = "encode the captured result; recording the call without it"
		// JSON errors can quote the invalid number from the payload.
		wantError = "encode a *mcp.ImageContent content block"
	)

	hello := &mcp.TextContent{Text: "Created " + resultSecret}
	image := &mcp.ImageContent{MIMEType: "image/png", Data: []byte{0x89, 0x50, 0x4e, 0x47}, Meta: mcp.Meta{"progress": json.Number(resultSecret)}}
	original := &mcp.CallToolResult{Content: []mcp.Content{hello, image}}

	s, tool := testSealer(t), linearTool(t, createIssue())

	// serve is a gateway over a stub upstream that answers original,
	// capturing as capture says, with its call log in a recorder and its
	// log in a buffer.
	serve := func(capture func() config.Calls) (*gateway.Gateway, *recorder, *lockedBuffer) {
		rec, logs := &recorder{}, &lockedBuffer{}
		g := gateway.New(gateway.Options{
			Upstreams: &stubUpstreams{res: original, statuses: []upstream.ConnectorStatus{{Connector: "linear", State: upstream.StateReady}}},
			Catalog:   &stubCatalog{tool: tool},
			Calls:     rec,
			Logger:    zerolog.New(logs),
			Sealer:    s,
			Capture:   capture,
		})

		return g, rec, logs
	}

	// do makes the call through g, and returns its result and the one
	// call-log row it made.
	do := func(t *testing.T, g *gateway.Gateway, rec *recorder) (*mcp.CallToolResult, store.Call) {
		t.Helper()

		res := g.Call(t.Context(), gateway.CallRequest{Name: "linear.create_issue", Args: raw(args)}, options(clienttoken.Default())).Result
		rows := rec.take()

		if len(rows) != 1 {
			t.Fatalf("call recorded %d call-log rows, want 1", len(rows))
		}

		return res, rows[0]
	}

	g, rec, logs := serve(captureAll(65536))

	res, row := do(t, g, rec)

	expect(t, row, ran)

	// The client's result is the upstream's, as it came back: the same
	// result, its text and its image in place, not a copy with the image
	// replaced by the placeholder capture keeps.
	if res != original || len(res.Content) != 2 {
		t.Fatalf("the result is %p with %d content blocks, want the upstream's own result %p with its 2 blocks", res, len(res.Content), original)
	}

	if res.Content[0] != mcp.Content(hello) || res.Content[1] != mcp.Content(image) {
		t.Errorf("the result's blocks are %T and %T, want the upstream's text block and its image, neither replaced", res.Content[0], res.Content[1])
	}

	// The row keeps what could be sealed, the arguments as sent, and no
	// result: no payload, and no cut flag.
	if !row.Captured || row.ArgsSealed == nil || row.ArgsCut || row.ResultSealed != nil || row.ResultCut {
		t.Fatalf("row Captured %v, ArgsSealed %x, ArgsCut %v, ResultSealed %x, ResultCut %v, want captured, the arguments sealed, and no result",
			row.Captured, row.ArgsSealed, row.ArgsCut, row.ResultSealed, row.ResultCut)
	}

	if got := opened(t, s, row.UserID, row.ID, gateway.PayloadArgs, row.ArgsSealed); string(got) != args {
		t.Errorf("the arguments open to %q, want them as sent: %q", got, args)
	}

	// One warning, naming the Go type that failed and the call, and
	// nothing of either payload: in it, in any other line, or in the row.
	warnings := logLines(t, logs, warning)

	if len(warnings) != 1 {
		t.Fatalf("the log warns about the result %d times, want once:\n%s", len(warnings), logs.String())
	}

	if w := warnings[0]; w.Level != "warn" || w.Error != wantError || w.CallID != row.ID {
		t.Errorf("the warning is level %q, error %q, call_id %q, want warn, the error %q, and %q",
			w.Level, w.Error, w.CallID, wantError, row.ID)
	}

	if l := logs.String(); strings.Contains(l, argsSecret) || strings.Contains(l, resultSecret) {
		t.Errorf("the log holds a payload:\n%s", l)
	}

	if b, _ := json.Marshal(row); bytes.Contains(b, []byte(argsSecret)) || bytes.Contains(b, []byte(resultSecret)) {
		t.Errorf("the row holds a payload in the clear:\n%s", b)
	}

	// A call that capture does not cover is never sealed, so its result
	// is never encoded, and nothing is logged about it.
	for _, tt := range []struct {
		name    string
		capture func() config.Calls
	}{
		{"capture off", nil},
		{"a class the capture list leaves out", captureClasses(65536, "@read")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, rec, logs := serve(tt.capture)

			_, row := do(t, g, rec)

			expect(t, row, ran)
			wantNoPayload(t, row)

			if n := len(logLines(t, logs, warning)); n != 0 {
				t.Errorf("the log warns about the result %d times for a call capture does not cover, want never:\n%s", n, logs.String())
			}
		})
	}
}

// TestPayloadsAreBoundToTheirRowAndField: a payload is sealed for its user,
// its row, and its field (ADR 0026). Only that combination opens it: the
// arguments blob doesn't open as the result of its own row, neither blob
// under another row's id, nor under another user; OpenPayload with the
// wrong field fails; and a tampered blob fails too. So a blob swapped
// between rows, or between the fields of one row, is useless.
func TestPayloadsAreBoundToTheirRowAndField(t *testing.T) {
	c := newCaptureEnv(t, gateway.Options{Capture: captureAll(65536)})

	_, a := c.call(t, "create_issue", `{"title":"a"}`)
	_, b := c.call(t, "create_issue", `{"title":"b"}`)

	if a.ID == "" || a.ID == b.ID {
		t.Fatalf("ids %q and %q, want two rows with two ids", a.ID, b.ID)
	}

	s, user := c.options.Sealer, c.options.UserID

	// Both open under the AAD as ADR 0026 lays it out.
	for _, row := range []struct {
		store.Call
		args string
	}{{a, `{"title":"a"}`}, {b, `{"title":"b"}`}} {
		if got, err := s.Open(row.ArgsSealed, secrets.AAD("calls", user, row.ID, gateway.PayloadArgs)); err != nil || string(got) != row.args {
			t.Errorf("call %s: the arguments open to %q, %v under their own AAD, want %q and no error", row.ID, got, err, row.args)
		}
	}

	tampered := bytes.Clone(a.ArgsSealed)
	tampered[len(tampered)-1] ^= 1

	tests := []struct {
		name string
		open func() ([]byte, error)
	}{
		{"the arguments as the result of their own row", func() ([]byte, error) {
			return gateway.OpenPayload(s, user, a.ID, gateway.PayloadResult, a.ArgsSealed)
		}},
		{"the result as the arguments of its own row", func() ([]byte, error) {
			return gateway.OpenPayload(s, user, a.ID, gateway.PayloadArgs, a.ResultSealed)
		}},
		{"the arguments under another row's id", func() ([]byte, error) {
			return gateway.OpenPayload(s, user, b.ID, gateway.PayloadArgs, a.ArgsSealed)
		}},
		{"the result under another row's id", func() ([]byte, error) {
			return gateway.OpenPayload(s, user, b.ID, gateway.PayloadResult, a.ResultSealed)
		}},
		{"the arguments under another user", func() ([]byte, error) {
			return gateway.OpenPayload(s, "someone-else", a.ID, gateway.PayloadArgs, a.ArgsSealed)
		}},
		{"through the method, under another row", func() ([]byte, error) {
			return c.gateway.OpenPayload(store.Call{ID: b.ID}, gateway.PayloadArgs, a.ArgsSealed)
		}},
		{"through the method, with the wrong field", func() ([]byte, error) {
			return c.gateway.OpenPayload(a, gateway.PayloadResult, a.ArgsSealed)
		}},
		{"the arguments, with a bit flipped", func() ([]byte, error) {
			return gateway.OpenPayload(s, user, a.ID, gateway.PayloadArgs, tampered)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.open()

			if !errors.Is(err, secrets.ErrOpen) {
				t.Errorf("opened to %q, %v, want an error wrapping secrets.ErrOpen", got, err)
			}
		})
	}
}

// wantCut checks that kept is whole's cut payload (ADR 0026): at most limit
// bytes, a prefix of whole that is valid UTF-8, and the longest such one,
// so no character is split.
func wantCut(t *testing.T, kept, whole []byte, limit int) {
	t.Helper()

	if len(kept) > limit || !bytes.HasPrefix(whole, kept) || !utf8.Valid(kept) {
		t.Errorf("kept %d bytes of %d (a prefix: %v, valid UTF-8: %v), want a valid prefix of at most %d bytes",
			len(kept), len(whole), bytes.HasPrefix(whole, kept), utf8.Valid(kept), limit)
	}

	// The longest one on a boundary: the next character would cross the cap.
	if r, size := utf8.DecodeRune(whole[len(kept):]); r != utf8.RuneError && len(kept)+size <= limit {
		t.Errorf("kept %d bytes, but the next %d-byte character would still fit in %d: want the longest prefix on a boundary",
			len(kept), size, limit)
	}
}

// TestCaptureCutsAPayloadOnAUTF8Boundary: a payload longer than
// capture_max_bytes is kept as its longest prefix that ends on a UTF-8
// boundary within the cap, so a character is never split, and the row's cut
// flag for its field is set (ADR 0026). The prefix may be invalid JSON,
// which is expected. A payload that fits, at the cap included, is kept
// whole with its flag clear; a CaptureMaxBytes of zero is the default cap.
func TestCaptureCutsAPayloadOnAUTF8Boundary(t *testing.T) {
	const limit = 1024

	// `{"title": "` is 11 bytes, so each two-byte é starts on an odd
	// offset: the one covering byte 1024 starts at 1023, and a cut at the
	// cap alone would split it.
	whole := `{"title": "` + strings.Repeat("é", 1000) + `"}`

	if !utf8.ValidString(whole) || utf8.ValidString(whole[:limit]) {
		t.Fatalf("the test's arguments must be valid UTF-8 whose first %d bytes are not", limit)
	}

	c := newCaptureEnv(t, gateway.Options{Capture: captureAll(limit)})

	res, row := c.call(t, "create_issue", whole)

	expect(t, row, ran)

	if !row.ArgsCut || !row.ResultCut {
		t.Fatalf("ArgsCut %v, ResultCut %v, want both set: each payload is over %d bytes", row.ArgsCut, row.ResultCut, limit)
	}

	args := c.openRow(t, row, gateway.PayloadArgs, row.ArgsSealed)

	if string(args) != whole[:limit-1] {
		t.Errorf("the kept arguments are %d bytes, want the %d before the character that straddles the cap", len(args), limit-1)
	}

	wantCut(t, args, []byte(whole), limit)

	if json.Valid(args) {
		t.Error("the kept arguments are valid JSON, want a prefix cut mid-string")
	}

	// The result is the echo of the arguments, which the fake re-encodes
	// compact, as one text block: longer still.
	echo := `{"title":"` + strings.Repeat("é", 1000) + `"}`

	if got := text(t, res); got != echo {
		t.Fatalf("the upstream's echo %q is not what the test expects", got)
	}

	wholeResult := fakeMeta + `"content":[{"type":"text","text":"` + `{\"title\":\"` + strings.Repeat("é", 1000) + `\"}` + `"}]` + complete

	result := c.openRow(t, row, gateway.PayloadResult, row.ResultSealed)

	wantCut(t, result, []byte(wholeResult), limit)

	t.Run("a payload at the cap is kept whole", func(t *testing.T) {
		// Exactly limit bytes; its echo is longer, so only the result is cut.
		exact := `{"title":"` + strings.Repeat("x", limit-len(`{"title":""}`)) + `"}`

		if len(exact) != limit {
			t.Fatalf("the arguments are %d bytes, want %d", len(exact), limit)
		}

		_, row := c.call(t, "create_issue", exact)

		expect(t, row, ran)
		c.wantArgs(t, row, exact, true)

		if row.ArgsCut {
			t.Error("ArgsCut set for a payload of exactly the cap, want clear")
		}

		if !row.ResultCut {
			t.Error("ResultCut clear for the echo, which is over the cap, want set")
		}
	})

	t.Run("a CaptureMaxBytes of zero is the default cap", func(t *testing.T) {
		// Over the cap of the other calls, well under the default.
		small := `{"title":"` + strings.Repeat("x", 2000) + `"}`

		d := newCaptureEnv(t, gateway.Options{Capture: captureClasses(0, "@write")})

		_, row := d.call(t, "create_issue", small)

		expect(t, row, ran)
		d.wantArgs(t, row, small, true)

		if row.ResultCut {
			t.Error("ResultCut set under the default cap, want clear")
		}
	})
}

// TestCallIsRecordedUncapturedWhenItsIDCannotBeMinted: a payload is bound
// to its row's id, so without an id nothing can be sealed (ADR 0026). When
// the id can't be minted, which takes the system's random source failing,
// the call is neither failed nor lost: its row is recorded without an id,
// for the store to mint one, with nothing sealed and Captured clear, and
// one warning says so, for a captured call and for any other alike.
// uuid.SetRand is the library's own switch for its random source; the test
// restores it when it ends.
func TestCallIsRecordedUncapturedWhenItsIDCannotBeMinted(t *testing.T) {
	const secret = "s3cret-7f1c"

	// Both environments first: the store mints the user's id with uuid
	// too. Then the source fails for the rest of the test, and is restored
	// before the environments are cleaned up.
	c := newCaptureEnv(t, gateway.Options{Capture: captureAll(4096)})
	plain := newCaptureEnv(t, gateway.Options{})

	uuid.SetRand(noEntropy{})
	t.Cleanup(func() { uuid.SetRand(nil) })

	res, row := c.call(t, "create_issue", `{"title":"`+secret+`"}`)

	expect(t, row, ran)

	if got := text(t, res); res.IsError || got != `{"title":"`+secret+`"}` {
		t.Errorf("the call itself: (isError %v) %q, want the upstream's echo", res.IsError, got)
	}

	if row.ID != "" {
		t.Errorf("ID %q, want none: the id could not be minted, and the store gives the row one", row.ID)
	}

	wantNoPayload(t, row)

	if n := strings.Count(c.logs.String(), "mint the call's id"); n != 1 {
		t.Errorf("the log says the id could not be minted %d times, want once:\n%s", n, c.logs.String())
	}

	if strings.Contains(c.logs.String(), secret) {
		t.Errorf("the log holds the arguments:\n%s", c.logs.String())
	}

	_, row = plain.call(t, "create_issue", `{"title":"x"}`)

	if row.ID != "" {
		t.Errorf("an uncaptured call: ID %q, want none likewise", row.ID)
	}

	if n := strings.Count(plain.logs.String(), "mint the call's id"); n != 1 {
		t.Errorf("an uncaptured call: the log warns %d times, want once:\n%s", n, plain.logs.String())
	}
}

// noEntropy is a random source that fails, as the system's would have to
// for uuid.NewV7 to.
type noEntropy struct{}

func (noEntropy) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

// TestCaptureChangesNothingTheClientReceives: what a client gets over /mcp
// is the same with capture on and with it off, for a call that worked, one
// that ended in a tool error, one the gateway refused, and one whose result
// holds a non-text content block (ADR 0026: nothing a client sees changes).
func TestCaptureChangesNothingTheClientReceives(t *testing.T) {
	texts := func(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }

	tests := []struct {
		name string
		up   *stubUpstreams
		args map[string]any
	}{
		{"ok", &stubUpstreams{res: &mcp.CallToolResult{Content: texts("ok")}},
			map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}},
		{"a tool error", &stubUpstreams{res: &mcp.CallToolResult{Content: texts("no"), IsError: true}},
			map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}},
		{"a refusal", &stubUpstreams{res: &mcp.CallToolResult{Content: texts("never sent")}},
			map[string]any{"name": "linear.create_issue", "arguments": map[string]any{}}},
		{"an image", &stubUpstreams{res: &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: "pic"}, &mcp.ImageContent{MIMEType: "image/png", Data: []byte{1, 2, 3}},
		}}},
			map[string]any{"name": "linear.create_issue", "arguments": map[string]any{"title": "x"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.up.statuses = []upstream.ConnectorStatus{{Connector: "linear", State: upstream.StateReady}}

			// serve is a /mcp over tt.up, capturing as capture says, and
			// its call log.
			serve := func(capture func() config.Calls) (*mcp.ClientSession, *recorder) {
				t.Helper()

				rec := &recorder{}
				g := gateway.New(gateway.Options{
					Upstreams: tt.up,
					Catalog:   &stubCatalog{tool: linearTool(t, createIssue())},
					Calls:     rec,
					Logger:    zerolog.Nop(),
					Sealer:    testSealer(t),
					Capture:   capture,
				})
				srv := httptest.NewServer(authed(g))
				t.Cleanup(srv.Close)

				return connect(t, srv.URL, fakeupstream.V20251125), rec
			}

			offCS, offRec := serve(nil)
			onCS, onRec := serve(captureAll(65536))

			off, on := call(t, offCS, "call_tool", tt.args), call(t, onCS, "call_tool", tt.args)

			if diff := cmp.Diff(asJSON(t, off), asJSON(t, on)); diff != "" {
				t.Errorf("the client's result (-capture off +capture on):\n%s", diff)
			}

			offRows, onRows := offRec.take(), onRec.take()

			if len(offRows) != 1 || len(onRows) != 1 {
				t.Fatalf("recorded %d calls with capture off and %d with it on, want 1 each", len(offRows), len(onRows))
			}

			wantNoPayload(t, offRows[0])

			if !onRows[0].Captured || onRows[0].ArgsSealed == nil {
				t.Errorf("with capture on: Captured %v, ArgsSealed %x, want the call captured", onRows[0].Captured, onRows[0].ArgsSealed)
			}
		})
	}
}

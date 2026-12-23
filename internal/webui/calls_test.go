package webui_test

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/webui"
)

// The Calls page (GET /ui/calls) and a call's detail page (GET
// /ui/calls/{id}): the call log as the console shows it (design §7.10),
// through the console's handler with the admin API faked.

// The ids of the calls the pages are tested with.
const (
	idToolError = "0193f2e3-6666-7b2d-8c3a-9f1e2d3c4b07"
	idRound3    = "0193f2d2-5555-7b2d-8c3a-9f1e2d3c4b06"
	idRound2    = "0193f2d2-4444-7b2d-8c3a-9f1e2d3c4b05"
	idRound1    = "0193f2d2-3333-7b2d-8c3a-9f1e2d3c4b04"
	idRead      = "0193f2c1-2222-7b2d-8c3a-9f1e2d3c4b03"
	idPending   = "0193f2b0-1111-7b2d-8c3a-9f1e2d3c4b02"
	idLegacy    = "0191e5a2-3c4d-7e8f-9a0b-1c2d3e4f5a01"
)

// loggedCalls is the call log the calls pages are tested with, newest
// first as the daemon lists it, at the fake clock's 2026-11-12 10:00 UTC.
// Oldest first, it holds:
//
//   - a call logged before the audit columns: linear.create_issue by
//     claude-code, ok, and nothing else but its duration and result size;
//   - a github.create_issue the approval gate held: refused with the id
//     and creation time of its entry, and never dispatched, so with no
//     duration;
//   - a linear.get_issue that two more requests of its listing match (×3);
//   - three rounds of one github.create_issue sent with no arguments, so
//     with a size of 0, the first two asking the client for input, which
//     share a chain;
//   - a slack.post_message through the admin door that ended tool_error,
//     and that one more request matches (×2).
func loggedCalls() []admin.Call {
	const (
		instance = "nightly-triage@1763000000000"
		chain    = "6IG7Q3M4TBQZJNV5WPFM7QHZJHNQ"
		created  = "2026-11-12T09:51:03.000000001Z"
		issueDef = "3333bcdef47a4c1e9d2b8f60a1c3e5b7d9f1a3c5e7b9d1f3a5c7e9b1d3f5a7b9"
	)

	defPost, defRead := strings.Repeat("22", 32), strings.Repeat("44", 32)
	fpPost, fpRead, fpReadRes, fpPending := strings.Repeat("dd", 16), strings.Repeat("cc", 16), strings.Repeat("ff", 16), strings.Repeat("71", 16)
	fpIssue, fpIssueRes := strings.Repeat("0b", 16), strings.Repeat("9e", 16)

	// at is m minutes past nine on the day of the fake clock.
	at := func(m int) time.Time { return time.Date(2026, 11, 12, 9, m, 0, 0, time.UTC) }
	size := func(n int64) *int64 { return &n }

	// round is one round of the github.create_issue call claude-code made
	// with the default token through /mcp, at m minutes past nine.
	round := func(id string, n, m int, ms int64, result store.CallResult) admin.Call {
		return admin.Call{ID: id, StartedAt: at(m), Client: "claude-code", TokenName: "default", TokenInstance: "default", Door: "mcp",
			Connector: "github", Tool: "create_issue", DurationMS: size(ms), Result: result,
			Class: "write", DefinitionHash: issueDef, ArgsBytes: size(0), ArgsFP: fpIssue, Chain: chain, Round: n}
	}

	first := round(idRound1, 1, 56, 95, "input_required")
	second := round(idRound2, 2, 57, 120, "input_required")
	last := round(idRound3, 3, 58, 310, "ok")
	last.ResultBytes, last.ResultFP, last.Repeats = size(40_961), fpIssueRes, 1

	zero := int64(0)

	return []admin.Call{
		{ID: idToolError, StartedAt: at(59), Client: "wayfindr-cli", TokenName: "nightly-triage", TokenInstance: instance, Door: "admin",
			Connector: "slack", Tool: "post_message", DurationMS: &zero, Result: "tool_error", Error: "channel not found", ResultBytes: size(118),
			Class: "destructive", DefinitionHash: defPost, ArgsBytes: size(89), ArgsFP: fpPost, Chain: "6IG7Q3M4TBQZJNV5WPFM7QHZJHDA", Round: 1, Repeats: 2},
		last,
		second,
		first,
		{ID: idRead, StartedAt: at(55), Client: "cursor", TokenName: "default", TokenInstance: "default", Door: "mcp", Profile: "docs",
			Connector: "linear", Tool: "get_issue", DurationMS: size(812), Result: "ok", ResultBytes: size(312),
			Class: "read", DefinitionHash: defRead, ArgsBytes: size(12), ArgsFP: fpRead, ResultFP: fpReadRes, Chain: "6IG7Q3M4TBQZJNV5WPFM7QHZJH3Q", Round: 1, Repeats: 3},
		{ID: idPending, StartedAt: at(52), Client: "claude-code", TokenName: "nightly-triage", TokenInstance: instance, Door: "mcp", Profile: "work",
			Connector: "github", Tool: "create_issue", Result: "rejected", Kind: "approval", Case: "pending",
			Error: "Approve b7c1e0 in the console, or with wayfindr approvals approve b7c1e0.",
			Class: "write", DefinitionHash: issueDef, ArgsBytes: size(55), ArgsFP: fpPending, Chain: "6IG7Q3M4TBQZJNV5WPFM7QHZJHAQ", Round: 1,
			Approval: "b7c1e0", ApprovalCreated: created},
		{ID: idLegacy, StartedAt: time.Date(2026, 11, 11, 9, 30, 0, 0, time.UTC), Client: "claude-code", TokenName: "default",
			Connector: "linear", Tool: "create_issue", DurationMS: size(412), Result: "ok", ResultBytes: size(312)},
	}
}

// roundDetail is what the daemon answers for the middle round of the chain,
// loggedCalls()[2]: the call, and its chain's three rounds oldest first, as
// a listing renders them, with no count on any.
func roundDetail() admin.CallDetail {
	calls := loggedCalls()

	return admin.CallDetail{Call: calls[2], Rounds: []admin.Call{calls[3], calls[2], calls[1]}}
}

// captureDetail is roundDetail in the capture state state (one of the
// admin API's: admin.CaptureOn, admin.CaptureExpired, or
// admin.CaptureOff), with the payloads and cut flags the daemon sends
// beside it (ADR 0026).
func captureDetail(state string, payload *admin.Payload, argsCut, resultCut bool) admin.CallDetail {
	d := roundDetail()
	d.Capture, d.Payload, d.ArgsCut, d.ResultCut = state, payload, argsCut, resultCut

	return d
}

// signedIn opens a session and returns its cookie and CSRF token.
func signedIn(t *testing.T, c *console) (*http.Cookie, string) {
	t.Helper()

	ck := c.signIn(t)

	return ck, csrfOf(t, c.get("/ui/tokens", ck).Body.String())
}

// rowOf is the row of the call id, in a Calls page.
func rowOf(t *testing.T, page, id string) string {
	t.Helper()

	rows := strings.Split(page, "<tr")
	i := slices.IndexFunc(rows, func(tr string) bool { return strings.Contains(tr, `href="/ui/calls/`+id+`"`) })

	if i < 0 {
		t.Fatalf("no row links to call %s", id)
	}

	return rows[i]
}

func TestCallsPageGolden(t *testing.T) {
	c := newConsole(t)
	c.admin.calls = loggedCalls()
	ck, csrf := signedIn(t, c)
	rec := c.get("/ui/calls", ck)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/calls = %d, want 200", rec.Code)
	}

	golden(t, "calls.html", content(t, rec.Body.String(), csrf))
}

// TestCallsPageMarksEachCall: beside each call's tool, which links to the
// call's page, stand its class, its round from the second on, and its
// count of matching requests from two, and none of them where there is
// none. A round is never "2 of 3": the list is filtered and limited, so it
// can't know how long the chain is.
func TestCallsPageMarksEachCall(t *testing.T) {
	c := newConsole(t)
	c.admin.calls = loggedCalls()
	ck, _ := signedIn(t, c)
	body := c.get("/ui/calls", ck).Body.String()

	for _, tc := range []struct {
		id         string
		want, lack []string
	}{
		{idToolError, []string{`class="badge cls-destructive">destructive</span>`, `title="2 matching requests">×2<`}, []string{"round "}},
		{idRound3, []string{`class="badge cls-write">write</span>`, `round 3</span>`}, []string{"×"}},
		{idRound2, []string{`class="badge cls-write">write</span>`, `round 2</span>`}, []string{"×"}},
		{idRound1, []string{`class="badge cls-write">write</span>`}, []string{"round ", "×"}},
		{idRead, []string{`class="badge cls-read">read</span>`, `title="3 matching requests">×3<`}, []string{"round "}},
		{idPending, []string{`class="badge cls-write">write</span>`}, []string{"round ", "×"}},
		{idLegacy, nil, []string{"badge cls-", "round ", "×"}},
	} {
		row := rowOf(t, body, tc.id)

		for _, w := range tc.want {
			if !strings.Contains(row, w) {
				t.Errorf("the row of %s lacks %q", tc.id, w)
			}
		}

		for _, w := range tc.lack {
			if strings.Contains(row, w) {
				t.Errorf("the row of %s shows %q, want none", tc.id, w)
			}
		}
	}

	if regexp.MustCompile(`round \d+ of \d+`).MatchString(body) {
		t.Error("the page gives a round as N of M")
	}

	// A tool's link carries the call's id, and opens that call.
	c.admin.detail = roundDetail()

	if rec := c.get("/ui/calls/"+idRound2, ck); rec.Code != http.StatusOK {
		t.Errorf("GET the link of %s = %d, want 200", idRound2, rec.Code)
	}

	if diff := cmp.Diff([]string{idRound2}, c.admin.detailIDs); diff != "" {
		t.Errorf("the daemon was asked for (-want +got):\n%s", diff)
	}
}

// The capture of a call as its page shows it (GLOSSARY: Capture, ADR
// 0026). The admin API answers the state beside every call, and the
// payloads only while they are kept.

// The row of a call's capture, as its page shows it in each state.
const (
	rowNotCaptured = `<dt>Captured payloads</dt><dd>—</dd>`
	rowKept        = `<dt>Captured payloads</dt><dd>kept</dd>`
	rowExpired     = `<dt>Captured payloads</dt><dd>expired</dd>`
)

// The sentence in place of the payloads, once they have expired.
const expiredSentence = `The arguments and the result of this call were captured, and have since been deleted after the capture retention (<code>calls.capture_retention</code>).`

// payloadBlock is what a payload's block opens with: its label, and what
// follows it on the same line.
func payloadBlock(label, next string) string {
	return "<h3>" + label + "</h3>\n      " + next
}

// keptDetail is the middle round with its payloads kept: the arguments
// whole, and a result cut at the cap, mid-string.
func keptDetail() admin.CallDetail {
	return captureDetail(admin.CaptureOn, &admin.Payload{
		Arguments: `{"title":"Ship it","team":"ENG"}`,
		Result:    `{"content":[{"type":"text","text":"The build log ends he`,
	}, false, true)
}

func TestCallPageGolden(t *testing.T) {
	for _, tc := range []struct {
		name, golden string
		detail       admin.CallDetail
	}{
		{"not captured", "call.html", captureDetail(admin.CaptureOff, nil, false, false)},
		{"captured", "call_captured.html", keptDetail()},
		// The cut flags are the row's: they stay after its payloads are pruned.
		{"expired", "call_expired.html", captureDetail(admin.CaptureExpired, nil, true, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConsole(t)
			c.admin.detail = tc.detail
			ck, csrf := signedIn(t, c)
			rec := c.get("/ui/calls/"+idRound2, ck)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET /ui/calls/{id} = %d, want 200", rec.Code)
			}

			golden(t, tc.golden, content(t, rec.Body.String(), csrf))
		})
	}
}

// TestCallPageOfACallThatWasNotCaptured: most calls are never captured, so
// the page says so with a dash and shows no payload block. The state alone
// decides: payloads sent beside another state are not shown.
func TestCallPageOfACallThatWasNotCaptured(t *testing.T) {
	c := newConsole(t)
	c.admin.detail = captureDetail(admin.CaptureOff, &admin.Payload{Arguments: `{"title":"Ship it"}`, Result: `{"content":[]}`}, false, false)
	body := c.get("/ui/calls/"+idRound2, c.signIn(t)).Body.String()

	if !strings.Contains(body, rowNotCaptured) {
		t.Errorf("the row does not read as a dash: %s", rowNotCaptured)
	}

	for _, w := range []string{"<h2>Captured payloads</h2>", `class="payload"`, "payload-text", "Ship it", "Cut at the capture limit", "No arguments were sent", "No result came back", expiredSentence} {
		if strings.Contains(body, w) {
			t.Errorf("the page shows %q, want no payload block", w)
		}
	}
}

// TestCallPageShowsTheKeptPayloads: while they are kept, the page shows
// the arguments and then the result, each as it decodes, indented and with
// its keys sorted, as an approval's arguments are. One the call stored
// none of says so in its place, in the page's words.
func TestCallPageShowsTheKeptPayloads(t *testing.T) {
	// shown is a whole payload as the page lays it out: quotes are the
	// template's escaping, and the keys are sorted.
	shown := func(s string) string {
		return `<pre class="why-text payload-text">` + s + `</pre>`
	}

	for _, tc := range []struct {
		name    string
		payload *admin.Payload
		want    []string
		lack    []string
	}{
		{
			name:    "both",
			payload: &admin.Payload{Arguments: `{"title":"Ship it","team":"ENG"}`, Result: `{"content":[{"type":"text","text":"Issue #412 created"}]}`},
			want: []string{
				payloadBlock("Arguments", shown("{\n  &#34;team&#34;: &#34;ENG&#34;,\n  &#34;title&#34;: &#34;Ship it&#34;\n}")),
				payloadBlock("Result", shown("{\n  &#34;content&#34;: [\n    {\n      &#34;text&#34;: &#34;Issue #412 created&#34;,\n      &#34;type&#34;: &#34;text&#34;\n    }\n  ]\n}")),
			},
			lack: []string{"Cut at the capture limit", "No arguments were sent", "No result came back"},
		},
		{
			// A call held by the approval gate, or one that was refused,
			// failed, or asked for input, stored no result.
			name:    "no result",
			payload: &admin.Payload{Arguments: `{"title":"Ship it"}`},
			want: []string{
				payloadBlock("Arguments", shown("{\n  &#34;title&#34;: &#34;Ship it&#34;\n}")),
				payloadBlock("Result", `<p class="muted">— No result came back.</p>`),
			},
			lack: []string{"Cut at the capture limit", "No arguments were sent"},
		},
		{
			// A captured call that sent no arguments is told from one whose
			// payloads are gone.
			name:    "no arguments",
			payload: &admin.Payload{Result: `{"content":[]}`},
			want: []string{
				payloadBlock("Arguments", `<p class="muted">— No arguments were sent.</p>`),
				payloadBlock("Result", shown("{\n  &#34;content&#34;: []\n}")),
			},
			lack: []string{"Cut at the capture limit", "No result came back"},
		},
		{
			// The daemon sends none with the state, which it never should.
			name: "no payload",
			want: []string{
				payloadBlock("Arguments", `<p class="muted">— No arguments were sent.</p>`),
				payloadBlock("Result", `<p class="muted">— No result came back.</p>`),
			},
			lack: []string{"Cut at the capture limit", "payload-text"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConsole(t)
			c.admin.detail = captureDetail(admin.CaptureOn, tc.payload, false, false)
			body := c.get("/ui/calls/"+idRound2, c.signIn(t)).Body.String()

			for _, w := range append([]string{rowKept, "<h2>Captured payloads</h2>"}, tc.want...) {
				if !strings.Contains(body, w) {
					t.Errorf("the page lacks %q", w)
				}
			}

			for _, w := range tc.lack {
				if strings.Contains(body, w) {
					t.Errorf("the page shows %q, want none", w)
				}
			}

			// The arguments come before the result, and both before the
			// rounds.
			args, res, rounds := strings.Index(body, "<h3>Arguments</h3>"), strings.Index(body, "<h3>Result</h3>"), strings.Index(body, "<h2>Rounds</h2>")

			if args < 0 || res < args || rounds < res {
				t.Errorf("the blocks sit at %d, %d and the rounds at %d, want arguments, result, rounds", args, res, rounds)
			}
		})
	}
}

// TestCallPageShowsACutPayloadAsText: a payload cut at the capture limit
// is a prefix that may not be JSON, so the page never decodes it: it shows
// as it was kept, under a line that says it was cut and that the rest was
// not kept. It goes through redact.Visible, so an escape sequence, a
// bidirectional control, and each byte of a lone surrogate come out as
// escapes. A prefix that happens to be JSON, with its keys as sent and a
// lone surrogate written as an escape, is not decoded either.
func TestCallPageShowsACutPayloadAsText(t *testing.T) {
	c := newConsole(t)
	c.admin.detail = captureDetail(admin.CaptureOn, &admin.Payload{
		Arguments: `{"z":1,"a":"\ud800"}`,
		Result:    "{\"content\":[{\"type\":\"text\",\"text\":\"\xed\xa0\x80\x1b[31mred \u202eEnds he",
	}, true, true)
	body := c.get("/ui/calls/"+idRound2, c.signIn(t)).Body.String()
	const cut = `<p class="muted">Cut at the capture limit. The rest was not kept.</p>`

	for _, w := range []string{
		rowKept,
		payloadBlock("Arguments", cut+`<pre class="why-text payload-text">{&#34;z&#34;:1,&#34;a&#34;:&#34;\ud800&#34;}</pre>`),
		payloadBlock("Result", cut+`<pre class="why-text payload-text">{&#34;content&#34;:[{&#34;type&#34;:&#34;text&#34;,&#34;text&#34;:&#34;\xED\xA0\x80\u001B[31mred \u202EEnds he</pre>`),
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q", w)
		}
	}

	if got := strings.Count(body, cut); got != 2 {
		t.Errorf("the page says %d payloads were cut, want 2", got)
	}

	for _, bad := range []string{"\x1b", "\u202e", "\xed\xa0\x80", "No arguments were sent", "No result came back"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page holds %q, want its escape", bad)
		}
	}

	// Decoded, the prefix would be indented with its keys sorted, and the
	// lone surrogate would read as the replacement character.
	for _, bad := range []string{`&#34;a&#34;: &#34;`, `\ufffd`, `\uFFFD`} {
		if strings.Contains(body, bad) {
			t.Errorf("the cut prefix was decoded: the page holds %q", bad)
		}
	}
}

// TestCallPageOfExpiredPayloads: a captured call's payloads are deleted
// after the capture retention, and its row stays to say they were kept.
// The page reads "expired", says what became of them in one sentence, and
// shows none of them, whatever the daemon sends beside the state.
func TestCallPageOfExpiredPayloads(t *testing.T) {
	c := newConsole(t)
	c.admin.detail = captureDetail(admin.CaptureExpired, &admin.Payload{Arguments: `{"title":"Ship it"}`, Result: `{"content":[]}`}, true, true)
	body := c.get("/ui/calls/"+idRound2, c.signIn(t)).Body.String()

	for _, w := range []string{rowExpired, expiredSentence} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q", w)
		}
	}

	for _, bad := range []string{"<h2>Captured payloads</h2>", `class="payload"`, "payload-text", "Ship it", "Cut at the capture limit", "No arguments were sent", "No result came back"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page shows %q, want none of the expired payloads", bad)
		}
	}
}

// TestCallPageEscapesThePayloads: a payload is text an agent or an
// upstream wrote. Every field of it, whole or cut, reaches the page
// escaped, never as markup or a link: an HTML tag in a key and in a value,
// a quote, a javascript: URL, and a bidirectional control, which redact
// shows as its escape whether it was written as the character or as a
// JSON escape. The page keeps the console's content security policy, and
// carries no inline script or style.
func TestCallPageEscapesThePayloads(t *testing.T) {
	c := newConsole(t)
	c.admin.detail = captureDetail(admin.CaptureOn, &admin.Payload{
		// Whole: shown as it decodes, keys sorted.
		Arguments: `{"title":"<img src=x onerror=alert(1)>","url":"javascript:alert(2)","note":"end ` + "\u202e" + `begin, said \"she\"","<b>key</b>":"<script>alert(3)</script>"}`,
		// Cut: shown as it was kept. \u202e is the six characters an agent
		// wrote, and they stay as written: a prefix is never decoded.
		Result: `{"content":[{"type":"text","text":"<a href="javascript:alert(4)">click \u202eme`,
	}, false, true)
	ck := c.signIn(t)
	rec := c.get("/ui/calls/"+idRound2, ck)
	body := rec.Body.String()

	for _, w := range []string{
		payloadBlock("Arguments", `<pre class="why-text payload-text">{`+"\n"+
			`  &#34;&lt;b&gt;key&lt;/b&gt;&#34;: &#34;&lt;script&gt;alert(3)&lt;/script&gt;&#34;,`+"\n"+
			`  &#34;note&#34;: &#34;end \u202Ebegin, said \&#34;she\&#34;&#34;,`+"\n"+
			`  &#34;title&#34;: &#34;&lt;img src=x onerror=alert(1)&gt;&#34;,`+"\n"+
			`  &#34;url&#34;: &#34;javascript:alert(2)&#34;`+"\n"+`}</pre>`),
		payloadBlock("Result", `<p class="muted">Cut at the capture limit. The rest was not kept.</p><pre class="why-text payload-text">{&#34;content&#34;:[{&#34;type&#34;:&#34;text&#34;,&#34;text&#34;:&#34;&lt;a href=&#34;javascript:alert(4)&#34;&gt;click \u202eme</pre>`),
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks the payload, escaped:\n%s", w)
		}
	}

	// The layout's own links are <a class=… href=…> or the breadcrumb's
	// <a href="/ui/calls">: none of these is the page's.
	for _, bad := range []string{"<img src=x", "<script>alert", "<b>key</b>", `href="javascript:`, "\u202e"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page holds %q as markup", bad)
		}
	}

	// The URLs are text, never a link the page offers.
	if n := strings.Count(body, "javascript:"); n != 2 {
		t.Errorf("the page holds %d javascript: URLs, want the two sent, as text", n)
	}

	// The content security policy is the console's, and the page needs
	// nothing it forbids: each script is a file, and no style is inline.
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "style-src 'self';") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP = %q, want script-src and style-src 'self', and nothing unsafe", csp)
	}

	if strings.Contains(body, " style=") {
		t.Error("the page carries an inline style")
	}

	for _, s := range regexp.MustCompile(`<script\b[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(s, ` src="/ui/static/`) {
			t.Errorf("the page carries a script that is not one of its files: %s", s)
		}
	}
}

// withoutCapture takes what a call's page shows of its capture alone, the
// "Captured payloads" row and, when there is one, the card between the
// facts and the rounds, out of it, so the pages of two capture states can
// be compared in everything else.
func withoutCapture(t *testing.T, page string) string {
	t.Helper()

	const factsEnd = "  </dl>\n</div>\n\n"

	rounds, row := strings.Index(page, "<h2>Rounds</h2>"), strings.Index(page, `<div><dt>Captured payloads</dt>`)
	start := strings.Index(page, factsEnd)

	if rounds < 0 || row < 0 || start < 0 {
		t.Fatalf("the page lacks its rounds (%d), its capture row (%d), or the end of its facts (%d):\n%s", rounds, row, start, page)
	}

	// The card, if the page has one: whatever sits right after the facts,
	// where the rounds' card sits otherwise.
	rounds = strings.LastIndex(page[:rounds], `<div class="card">`)

	if start += len(factsEnd); start != rounds {
		page = page[:start] + page[rounds:]
	}

	// The row, which is a line of its own, before any card.
	row = strings.LastIndex(page[:row], "\n") + 1

	return page[:row] + page[row+strings.Index(page[row:], "\n")+1:]
}

// TestCallPageKeepsEverythingElseAsItWas: what a call's page shows of its
// capture is one row and, at most, one card. Every other field and the
// rounds are the same in each state.
func TestCallPageKeepsEverythingElseAsItWas(t *testing.T) {
	pages := map[string]string{}

	for name, d := range map[string]admin.CallDetail{
		"not captured": captureDetail(admin.CaptureOff, nil, false, false),
		"kept":         keptDetail(),
		"expired":      captureDetail(admin.CaptureExpired, nil, true, true),
	} {
		c := newConsole(t)
		c.admin.detail = d
		pages[name] = c.get("/ui/calls/"+idRound2, c.signIn(t)).Body.String()
	}

	for _, name := range []string{"kept", "expired"} {
		if diff := cmp.Diff(withoutCapture(t, pages["not captured"]), withoutCapture(t, pages[name])); diff != "" {
			t.Errorf("beyond its capture, the %s page differs from the not captured one (-not captured +%s):\n%s", name, name, diff)
		}
	}
}

// TestCallPageWordsTheArgumentSize: the page shows the size the daemon
// sends, 0 B for a call that sent no arguments, and a dash only for a row
// logged before the size was recorded, which has none. The size alone
// decides, whichever fingerprint comes with it.
func TestCallPageWordsTheArgumentSize(t *testing.T) {
	c := newConsole(t)
	ck, _ := signedIn(t, c)
	base := loggedCalls()[2]
	ptr := func(n int64) *int64 { return &n }

	for _, tc := range []struct {
		name string
		args *int64
		// fp is the argument fingerprint the daemon sends with it.
		fp   string
		want string
	}{
		{"a call that sent no arguments", ptr(0), base.ArgsFP, "<dt>Arguments</dt><dd>0 B</dd>"},
		{"a size of 0 with no fingerprint", ptr(0), "", "<dt>Arguments</dt><dd>0 B</dd>"},
		{"a call with arguments", ptr(71), base.ArgsFP, "<dt>Arguments</dt><dd>71 B</dd>"},
		{"a row logged before the size", nil, "", "<dt>Arguments</dt><dd>—</dd>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := base
			call.ArgsBytes, call.ArgsFP = tc.args, tc.fp
			c.admin.detail = admin.CallDetail{Call: call, Rounds: []admin.Call{call}}
			body := c.get("/ui/calls/"+idRound2, ck).Body.String()

			if !strings.Contains(body, tc.want) {
				t.Errorf("the page lacks %q", tc.want)
			}
		})
	}
}

// TestCallPageListsTheRoundsOldestFirst: a call's page lists the rounds of
// its chain oldest first, each a link to its own page, and marks the call
// the page is about.
func TestCallPageListsTheRoundsOldestFirst(t *testing.T) {
	c := newConsole(t)
	c.admin.detail = roundDetail()
	ck, _ := signedIn(t, c)
	body := c.get("/ui/calls/"+idRound2, ck).Body.String()
	_, rounds, ok := strings.Cut(body, "<h2>Rounds</h2>")

	if !ok {
		t.Fatal("the page lists no rounds")
	}

	rounds, _, _ = strings.Cut(rounds, "</table>")

	// Where each round's own link sits in the list.
	link := func(id string) int { return strings.Index(rounds, `href="/ui/calls/`+id+`"`) }
	one, two, three := link(idRound1), link(idRound2), link(idRound3)

	if one < 0 || two < 0 || three < 0 || one > two || two > three {
		t.Errorf("the rounds' links sit at %d, %d, %d, want oldest first from 0", one, two, three)
	}

	// Each round: its time, its round, its result, its duration, and its size, or a dash for none.
	for _, w := range []string{
		`>09:56:00</a>`, `>1</td>`, "Asked for input", "95 ms", "—",
		`>09:57:00</a>`, `>2</td>`, "120 ms",
		`>09:58:00</a>`, `>3</td>`, "40 KiB",
	} {
		if !strings.Contains(rounds, w) {
			t.Errorf("the rounds lack %q", w)
		}
	}

	// The page's own call is marked, once.
	if got := strings.Count(rounds, `>this call</span>`); got != 1 {
		t.Errorf("the rounds mark %d calls as this call, want 1", got)
	}
}

// TestCallPageOfACallLoggedBeforeChains: a call logged before chains has
// no rounds to list, so its page shows the call alone and says why, and
// each field it predates reads as a dash.
func TestCallPageOfACallLoggedBeforeChains(t *testing.T) {
	c := newConsole(t)
	calls := loggedCalls()
	legacy := calls[len(calls)-1]

	// The daemon answers such a call with itself alone.
	c.admin.detail = admin.CallDetail{Call: legacy, Rounds: []admin.Call{legacy}}
	ck, _ := signedIn(t, c)
	rec := c.get("/ui/calls/"+idLegacy, ck)
	body := rec.Body.String()

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/calls/{id} = %d, want 200", rec.Code)
	}

	for _, w := range []string{
		// Itself, as it was recorded.
		"<h1>linear.create_issue</h1>", "claude-code", `<span class="badge secondary">default</span>`, "Nov 11, 2026, 09:30:00 UTC", "412 ms", "312 B",
		// Why there is no list.
		"Logged before Wayfindr linked the rounds of a call",
		// What it predates.
		"<dt>Token instance</dt><dd>—</dd>", "<dt>Door</dt><dd>—</dd>", "<dt>Class</dt><dd>—</dd>", "<dt>Definition hash</dt><dd>—</dd>",
		"<dt>Arguments</dt><dd>—</dd>", "<dt>Argument fingerprint</dt><dd>—</dd>", "<dt>Result fingerprint</dt><dd>—</dd>", rowNotCaptured,
		"<dt>Chain</dt><dd>—</dd>", "<dt>Round</dt><dd>—</dd>", "<dt>Approval</dt><dd>—</dd>", "<dt>Approval created</dt><dd>—</dd>",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q", w)
		}
	}

	for _, w := range []string{"<h2>Rounds</h2>", "this call", `href="/ui/calls/` + idLegacy + `"`} {
		if strings.Contains(body, w) {
			t.Errorf("the page shows %q, want no list of rounds", w)
		}
	}
}

// TestCallPageOfAnUnknownCall: an id the daemon has no call under is the
// console's error page, as a 404, with the daemon's own sentence.
func TestCallPageOfAnUnknownCall(t *testing.T) {
	const (
		sentence = `no call "nope" in the call log: it was pruned, or never existed`
		// shown is the sentence as the page shows it: the template escapes
		// the daemon's quotes too.
		shown = `no call &#34;nope&#34; in the call log: it was pruned, or never existed`
	)

	t.Run("from the admin API", func(t *testing.T) {
		c := newConsole(t)
		c.admin.detailErr = &admin.APIError{Status: http.StatusNotFound, Message: sentence}
		ck, _ := signedIn(t, c)
		rec := c.get("/ui/calls/nope", ck)

		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), shown) {
			t.Errorf("GET an unknown call = %d, want 404 with the daemon's message: %s", rec.Code, rec.Body.String())
		}
	})

	// The daemon wires the console to admin.NewLocalClient, whose 404 for
	// an unknown call is its own error, wrapping the daemon's answer: the
	// page reads it all the same.
	t.Run("through admin.Client, as the daemon wires it", func(t *testing.T) {
		clock := &fakeClock{now: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)}
		sessions := webui.NewSessions(clock.Now)

		daemon := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/admin/calls/nope" {
				http.Error(w, sentence, http.StatusNotFound)

				return
			}

			// What the sidebar reads is empty.
			_, _ = w.Write([]byte("{}"))
		})

		h, err := webui.New(webui.Options{Admin: admin.NewLocalClient(daemon), Sessions: sessions, Now: clock.Now, Logger: zerolog.New(zerolog.NewTestWriter(t))})

		if err != nil {
			t.Fatalf("New: %v", err)
		}

		c := &console{h: h, sessions: sessions, admin: &fakeAdmin{}, clock: clock}
		ck := c.signIn(t)
		rec := c.get("/ui/calls/nope", ck)

		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), shown) {
			t.Errorf("GET an unknown call = %d, want 404 with the daemon's message: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestCallPagesEscapeWhatTheClientAndTheAgentWrote: the client, the tool,
// the profile, the error text, the class, and the id, none of which the
// console chose, reach the Calls page and a call's page as text, never as
// markup: in the title, in an attribute, and in the link.
func TestCallPagesEscapeWhatTheClientAndTheAgentWrote(t *testing.T) {
	call := admin.Call{ //nolint:gosec // G101: markup in a fixture's token fields, not a credential
		ID: `0"><script>alert(1)</script>`, Client: `<img src=x onerror=alert(2)>`, TokenName: `t"><b>t</b>`, TokenInstance: `<b>i</b>`, Door: `<b>d</b>`,
		Connector: `<b>c</b>`, Tool: `<script>alert(3)</script>`, Class: `write" onclick="alert(4)`, DefinitionHash: `<i>h</i>`, Profile: `<i>p</i>`,
		Result: `<b>r</b>`, Kind: `<b>k</b>`, Case: `<b>c</b>`, Error: `<script>alert(5)</script>`,
		ArgsFP: `<i>a</i>`, ResultFP: `<i>f</i>`, Chain: `<i>ch</i>`, Round: 2, Approval: `<i>ap</i>`, ApprovalCreated: `<i>t</i>`,
	}
	c := newConsole(t)
	c.admin.calls = []admin.Call{call}
	c.admin.detail = admin.CallDetail{Call: call, Rounds: []admin.Call{call}}
	ck, _ := signedIn(t, c)
	list := c.get("/ui/calls", ck).Body.String()
	detail := c.get("/ui/calls/x", ck).Body.String()

	for name, page := range map[string]string{"the Calls page": list, "the call's page": detail} {
		for _, bad := range []string{"<script>alert", `<b>t</b>`, "<b>d</b>", "<b>c</b>", `<b>r</b>`, `onclick="alert(4)"`} {
			if strings.Contains(page, bad) {
				t.Errorf("%s holds %q as markup", name, bad)
			}
		}

		if !strings.Contains(page, "&lt;script&gt;alert(3)&lt;/script&gt;") {
			t.Errorf("%s lacks the tool, escaped", name)
		}
	}

	// The Calls page shows no client name; the call's page shows it.
	if strings.Contains(list, "<img src=x") || !strings.Contains(detail, "&lt;img src=x onerror=alert(2)&gt;") {
		t.Error("the call's page lacks the client, escaped, or the Calls page shows it as markup")
	}

	for _, bad := range []string{"<img src=x", "<b>i</b>", "<i>h</i>", "<i>p</i>", "<i>a</i>", "<i>f</i>", "<i>ch</i>", "<i>ap</i>", "<i>t</i>"} {
		if strings.Contains(detail, bad) {
			t.Errorf("the call's page holds %q as markup", bad)
		}
	}

	// Each link carries the id, escaped for the path.
	const link = `href="/ui/calls/0%22%3E%3Cscript%3Ealert%281%29%3C%2Fscript%3E"`

	if !strings.Contains(list, link) || !strings.Contains(detail, link) {
		t.Error("a link does not carry the id, escaped")
	}

	if !strings.Contains(detail, "&lt;script&gt;alert(5)&lt;/script&gt;") {
		t.Error("the call's page lacks the error text, escaped")
	}
}

func TestCallPageNeedsASession(t *testing.T) {
	c := newConsole(t)

	if rec := c.get("/ui/calls/"+idRound2, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != webui.LoginPath {
		t.Errorf("GET without a session = %d to %q, want 303 to login", rec.Code, rec.Header().Get("Location"))
	}
}

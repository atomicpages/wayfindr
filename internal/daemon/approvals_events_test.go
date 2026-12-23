package daemon_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/drivers"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
)

// Approval events as the daemon wires them (ADR 0027): each answer the
// owner gives through the admin API is one event, approval_granted or
// approval_denied, whose every value is the text the call log holds for
// the call the entry held, so a reader joins the two as strings. An
// answer that changes nothing, a failed one, or an event log switched off
// writes none. No event, and no log line, carries the arguments.

// nanos is a fraction of a second the clock is moved on by before a gated
// call, so a creation instant that lost its precision would show.
const nanos = 123456789

// gated is a daemon on the fake clock over one Streamable fake, and grok,
// a remote client token whose calls to files.echo wait for the owner
// (ADR 0024). calls counts the calls gate made.
type gated struct {
	running

	clock *fakeClock
	grok  admin.TokenCreated
	calls int
}

// startGated starts the daemon with [events] events (nil for the table's
// absence), waits for the sync, and creates grok.
func startGated(t *testing.T, h host, events map[string]any) *gated {
	t.Helper()

	up := fakeupstream.StartStreamable(t, fakeupstream.V20260728)
	clock := newFakeClock()

	r := serve(t, h, pollOptions(t, h, clock), polledConfig(freeAddr(t), up.URL, events))
	r.waitStatus(t, "files synced", synced("files"))

	grok, err := r.admin().CreateToken(t.Context(), admin.TokenSpec{
		Name: "grok", Connectors: []string{"files"}, Remote: true, Approval: []string{"files.echo"},
	})

	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	return &gated{running: r, clock: clock, grok: grok}
}

// gate calls files.echo with args as grok, as `wayfindr call --token-file`
// does, and returns the pending approval the call waits on, and the call's
// row as GET /admin/calls/{id} renders it.
func (g *gated) gate(t *testing.T, token, args string) (admin.ApprovalRow, admin.CallDetail) {
	t.Helper()

	res, err := g.admin().Call(t.Context(), admin.CallRequest{
		Name: "files.echo", Arguments: json.RawMessage(args), Client: admin.CallClientCLI, Token: token,
	})

	if err != nil {
		t.Fatalf("Call: %v", err)
	}

	if res.Approval == "" {
		t.Fatalf("the call came back with no approval to wait on: %+v", res)
	}

	g.calls++

	for _, c := range g.waitCalls(t, g.calls).Calls {
		if c.Approval == res.Approval {
			return g.shown(t, res.Approval), g.callDetail(t, c.ID)
		}
	}

	t.Fatalf("no call row names approval %s", res.Approval)

	return admin.ApprovalRow{}, admin.CallDetail{}
}

// shown is the live entry id as GET /admin/approvals lists it.
func (g *gated) shown(t *testing.T, id string) admin.ApprovalRow {
	t.Helper()

	list, err := g.admin().Approvals(t.Context())

	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}

	if i := slices.IndexFunc(list.Approvals, func(a admin.ApprovalRow) bool { return a.ID == id }); i >= 0 {
		return list.Approvals[i]
	}

	t.Fatalf("approval %s is not listed: %+v", id, list.Approvals)

	return admin.ApprovalRow{}
}

// approvalEvents reads the event log's approval events, newest first.
func (g *gated) approvalEvents(t *testing.T) []admin.Event {
	t.Helper()

	res, err := g.admin().Events(t.Context(), admin.EventsQuery{
		Kinds: []string{"approval_granted", "approval_denied"}, Limit: admin.MaxCallsLimit,
	})

	if err != nil {
		t.Fatalf("admin events: %v", err)
	}

	return res.Events
}

// waitApprovalEvent polls until the event log lists the event of kind
// about the approval id, and returns every approval event listed then.
// The writer stores what it queued before that event with it or ahead of
// it, so an event an earlier answer should not have made is listed too.
func (g *gated) waitApprovalEvent(t *testing.T, kind, id string) []admin.Event {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for {
		got := g.approvalEvents(t)

		if slices.ContainsFunc(got, func(e admin.Event) bool { return e.Kind == store.EventKind(kind) && e.Subject == id }) {
			return got
		}

		if time.Now().After(deadline) {
			t.Fatalf("the event log never listed %s of approval %s; last: %+v", kind, id, got)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// wantApprovalEvent is the event of the owner's answer to the call d
// renders, built from that call's row value by value: what joins the
// event to the call it was shown for.
func wantApprovalEvent(kind string, d admin.CallDetail) admin.Event {
	return admin.Event{
		Kind:      store.EventKind(kind),
		Connector: d.Connector,
		Subject:   d.Approval,
		Detail: json.RawMessage(`{"created":"` + d.ApprovalCreated + `","tool":"` + d.Tool +
			`","client_token":"` + d.TokenInstance + `","argument_fingerprint":"` + d.ArgsFP + `"}`),
	}
}

// wantNoArguments fails if the arguments' own bytes reached the event log.
func wantNoArguments(t *testing.T, h host, secret string) {
	t.Helper()

	st, user := openStored(t, h)

	events, err := st.ListEvents(t.Context(), store.EventFilter{UserID: user, Limit: 1000})

	if err != nil {
		t.Fatal(err)
	}

	for _, e := range events {
		if strings.Contains(e.Subject+" "+e.Detail, secret) {
			t.Errorf("event %s %s holds the arguments: %s", e.Kind, e.Subject, e.Detail)
		}
	}
}

// TestAnAnswerWritesOneEventThatJoinsToTheCallItWasShownFor: approving a
// pending entry is one approval_granted, and denying one is one
// approval_denied. Each is about the call's connector, its subject is the
// approval's id, and its four detail values equal the gated call's row:
// the creation instant to the nanosecond, the tool, the client token
// instance, and the keyed fingerprint in the hex the call detail gives.
func TestAnAnswerWritesOneEventThatJoinsToTheCallItWasShownFor(t *testing.T) {
	// The arguments' own bytes, which no event may carry.
	const secret = "s3cret-7f1c"

	tests := []struct {
		kind string
		// answer is the owner's answer, by name.
		answer string
	}{
		{"approval_granted", "approve"},
		{"approval_denied", "deny"},
	}

	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			h := newHost(t)
			g := startGated(t, h, nil)

			g.clock.advance(nanos * time.Nanosecond)

			entry, call := g.gate(t, g.grok.Token, `{"text":"`+secret+`"}`)

			if !entry.Created.Equal(epoch.Add(nanos*time.Nanosecond)) || call.Approval != entry.ID {
				t.Fatalf("the entry was created %v for call %+v, want %v and approval %s", entry.Created, call.Call, epoch.Add(nanos*time.Nanosecond), entry.ID)
			}

			var err error

			switch tt.answer {
			case "approve":
				err = g.admin().ApproveApproval(t.Context(), entry.ID, entry.Created)
			case "deny":
				err = g.admin().DenyApproval(t.Context(), entry.ID, entry.Created)
			}

			if err != nil {
				t.Fatalf("the answer: %v", err)
			}

			got := g.waitApprovalEvent(t, tt.kind, entry.ID)

			if diff := cmp.Diff([]admin.Event{wantApprovalEvent(tt.kind, call)}, got, withoutIDs); diff != "" {
				t.Errorf("the approval events after the answer (-want +got):\n%s", diff)
			}

			// The same values from literals, not from the row.
			e := got[0]

			if e.Connector != "files" || e.Subject != entry.ID || e.DefinitionHash != "" || e.PreviousDefinitionHash != "" {
				t.Errorf("event %+v, want files, subject %s, and no definition hash", e, entry.ID)
			}

			var detail map[string]string

			if err := json.Unmarshal(e.Detail, &detail); err != nil {
				t.Fatalf("detail %s: %v", e.Detail, err)
			}

			if diff := cmp.Diff(map[string]string{
				"created": "2026-11-05T09:00:00.123456789Z", "tool": "echo",
				"client_token":         "grok@1793869200000",
				"argument_fingerprint": call.ArgsFP,
			}, detail); diff != "" {
				t.Errorf("the event's detail (-want +got):\n%s", diff)
			}

			if len(call.ArgsFP) != 32 || strings.ToLower(call.ArgsFP) != call.ArgsFP {
				t.Errorf("the call's argument fingerprint %q, want 32 characters of lowercase hex", call.ArgsFP)
			}

			r, _ := g.admin().Events(t.Context(), admin.EventsQuery{Limit: admin.MaxCallsLimit})

			b, _ := json.Marshal(r)

			if strings.Contains(string(b), secret) {
				t.Errorf("the event log holds the arguments: %s", b)
			}

			g.stop()
			wantNoArguments(t, h, secret)
		})
	}
}

// TestAnAnswerThatChangesNothingWritesNoEvent: approving a granted entry,
// denying a denied one, an unknown id, and a creation instant that names
// another call each leave the event log as it was. The event of the answer
// after each is what shows it: one queued before it would be listed with
// it.
func TestAnAnswerThatChangesNothingWritesNoEvent(t *testing.T) {
	h := newHost(t)
	g := startGated(t, h, nil)
	c := g.admin()

	entry, first := g.gate(t, g.grok.Token, `{"text":"a"}`)

	if err := c.ApproveApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("ApproveApproval: %v", err)
	}

	g.waitApprovalEvent(t, "approval_granted", entry.ID)

	// An unchanged decision: granted again.
	if err := c.ApproveApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("ApproveApproval of a granted entry: %v, want none", err)
	}

	// An unknown id is 404, and another creation instant 409.
	if ae := (*admin.APIError)(nil); !errors.As(c.ApproveApproval(t.Context(), "zzzz", time.Time{}), &ae) || ae.Status != http.StatusNotFound {
		t.Errorf("approving an unknown id = %v, want 404", ae)
	}

	if ae := (*admin.APIError)(nil); !errors.As(c.DenyApproval(t.Context(), entry.ID, entry.Created.Add(time.Nanosecond)), &ae) || ae.Status != http.StatusConflict {
		t.Errorf("denying with another creation instant = %v, want 409", ae)
	}

	if err := c.DenyApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("DenyApproval: %v", err)
	}

	// Denying a denied entry changes nothing.
	if err := c.DenyApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("DenyApproval of a denied entry: %v, want none", err)
	}

	g.clock.advance(time.Minute)

	second, _ := g.gate(t, g.grok.Token, `{"text":"b"}`)

	if err := c.ApproveApproval(t.Context(), second.ID, second.Created); err != nil {
		t.Fatalf("ApproveApproval: %v", err)
	}

	// Newest first.
	want := []admin.Event{
		wantApprovalEvent("approval_granted", callOf(t, g, second.ID)),
		wantApprovalEvent("approval_denied", first),
		wantApprovalEvent("approval_granted", first),
	}

	if diff := cmp.Diff(want, g.waitApprovalEvent(t, "approval_granted", second.ID), withoutIDs); diff != "" {
		t.Errorf("the approval events (-want +got):\n%s", diff)
	}
}

// callOf is the row of the call refused for the pending approval id.
func callOf(t *testing.T, g *gated, id string) admin.CallDetail {
	t.Helper()

	for _, c := range g.waitCalls(t, g.calls).Calls {
		if c.Approval == id {
			return g.callDetail(t, c.ID)
		}
	}

	t.Fatalf("no call row names approval %s", id)

	return admin.CallDetail{}
}

// TestApprovalEventsAreNotWrittenWithTheEventLogOff: with events.retention
// "0s" an answer changes the queue and reaches the admin API as usual, and
// nothing is recorded.
func TestApprovalEventsAreNotWrittenWithTheEventLogOff(t *testing.T) {
	h := newHost(t)
	g := startGated(t, h, map[string]any{"retention": "0s"})

	entry, _ := g.gate(t, g.grok.Token, `{"text":"a"}`)

	if err := g.admin().ApproveApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("ApproveApproval: %v", err)
	}

	if list, err := g.admin().Approvals(t.Context()); err != nil || len(list.Approvals) != 1 || list.Approvals[0].State != admin.ApprovalGranted {
		t.Errorf("after the answer: %+v (%v), want the entry granted: only the event is switched off", list, err)
	}

	other, _ := g.gate(t, g.grok.Token, `{"text":"b"}`)

	if err := g.admin().DenyApproval(t.Context(), other.ID, other.Created); err != nil {
		t.Fatalf("DenyApproval: %v", err)
	}

	if got := g.events(t); got.Retention != "0s" || len(got.Events) != 0 {
		t.Errorf("the event log with retention 0s = %+v, want retention 0s and no event", got)
	}

	g.stop()

	st, user := openStored(t, h)

	events, err := st.ListEvents(t.Context(), store.EventFilter{UserID: user, Limit: 100})

	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 0 {
		t.Errorf("the store holds %d events with the log off: %+v", len(events), events)
	}
}

// TestAnApprovalEventJoinsOnlyTheCallOfItsOwnEntry: an approval id is
// short, and a restart starts the ids over, so two entries can have one.
// Only the pair of id and creation instant names one, and a row and an
// event each carry the pair. Here the live entry shares its id with the
// call an entry from before a restart held, whose row the call log keeps.
// Approving the live entry is one event, whose created equals the live
// call's ApprovalCreated and not the earlier call's: a reader joining on
// the id alone finds both calls, and joining on the pair finds one.
func TestAnApprovalEventJoinsOnlyTheCallOfItsOwnEntry(t *testing.T) {
	h := newHost(t)
	g := startGated(t, h, nil)

	g.clock.advance(nanos * time.Nanosecond)

	live, call := g.gate(t, g.grok.Token, `{"text":"live"}`)

	// The earlier entry: a day before, the same id, another call.
	earlier := "2026-11-04T09:00:00.987654321Z"
	seedEarlierApprovalCall(t, h, live.ID, earlier, call.TokenInstance)

	if err := g.admin().ApproveApproval(t.Context(), live.ID, live.Created); err != nil {
		t.Fatalf("ApproveApproval: %v", err)
	}

	got := g.waitApprovalEvent(t, "approval_granted", live.ID)

	if diff := cmp.Diff([]admin.Event{wantApprovalEvent("approval_granted", call)}, got, withoutIDs); diff != "" {
		t.Fatalf("the approval events (-want +got):\n%s", diff)
	}

	var detail map[string]string

	if err := json.Unmarshal(got[0].Detail, &detail); err != nil {
		t.Fatalf("detail %s: %v", got[0].Detail, err)
	}

	if detail["created"] != "2026-11-05T09:00:00.123456789Z" || detail["created"] == earlier {
		t.Errorf("the event's created %q is the live entry's %q, not the earlier call's %q", detail["created"], call.ApprovalCreated, earlier)
	}

	// A reader's join, over the call log.
	rows := g.waitCalls(t, 2).Calls
	byID, byPair := []string{}, []string{}

	for _, c := range rows {
		if c.Approval == got[0].Subject {
			byID = append(byID, c.ID)
		}

		if c.Approval == got[0].Subject && c.ApprovalCreated == detail["created"] {
			byPair = append(byPair, c.ID)
		}
	}

	if len(byID) != 2 {
		t.Errorf("joining on the id alone finds %d calls (%v), want both", len(byID), byID)
	}

	if diff := cmp.Diff([]string{call.ID}, byPair); diff != "" {
		t.Errorf("joining on the id and creation instant (-want +got):\n%s", diff)
	}
}

// seedEarlierApprovalCall records in h's store the call that an approval
// entry called id, created at created (RFC 3339 with nanoseconds), held
// before a restart: refused as pending, as the gateway records it. The
// queue of before the restart is gone, and the call log keeps its row.
func seedEarlierApprovalCall(t *testing.T, h host, id, created, instance string) {
	t.Helper()

	st, err := drivers.Open(t.Context(), "sqlite", h.paths.DBFile())

	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	defer func() { _ = st.Close() }()

	user, err := st.EnsureUser(t.Context())

	if err != nil {
		t.Fatal(err)
	}

	at, err := time.Parse(time.RFC3339Nano, created)

	if err != nil {
		t.Fatal(err)
	}

	err = st.RecordCall(t.Context(), store.Call{
		UserID: user, TokenName: "grok", Connector: "files", Tool: "echo", StartedAt: at,
		Result: store.CallRejected, ErrorKind: "approval", ErrorCase: "pending",
		TokenInstance: instance, Door: "admin", Approval: id, ApprovalCreated: created,
	})

	if err != nil {
		t.Fatalf("record the earlier call: %v", err)
	}
}

// TestAnApprovalEventCarriesTheTokenInstanceThatMadeTheCall: a client
// token revoked and created again under its name is another instance. A
// pending entry outlives its token's revoke, since the queue is bound to
// the instance and nothing of a revoke reaches it, and the owner can still
// answer it. The event then carries the instance of the call that made the
// entry, the first token's, which the new token's calls never match.
func TestAnApprovalEventCarriesTheTokenInstanceThatMadeTheCall(t *testing.T) {
	h := newHost(t)
	g := startGated(t, h, nil)
	c := g.admin()

	entry, call := g.gate(t, g.grok.Token, `{"text":"a"}`)

	if _, err := c.RevokeToken(t.Context(), "grok"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	// The entry outlives its token: still pending, still listed.
	if got := g.shown(t, entry.ID); got.State != admin.ApprovalPending {
		t.Fatalf("after the revoke the entry is %s, want pending", got.State)
	}

	// The same name, another instance: created a minute later.
	g.clock.advance(time.Minute)

	again, err := c.CreateToken(t.Context(), admin.TokenSpec{
		Name: "grok", Connectors: []string{"files"}, Remote: true, Approval: []string{"files.echo"},
	})

	if err != nil {
		t.Fatalf("CreateToken again: %v", err)
	}

	if want := "grok@1793869260000"; again.CreatedAt.UnixMilli() != 1793869260000 {
		t.Fatalf("the new token was created at %v, want %s", again.CreatedAt, want)
	}

	// The new token's call matches no entry of the old one: it waits on
	// its own.
	fresh, freshCall := g.gate(t, again.Token, `{"text":"a"}`)

	if fresh.ID == entry.ID || freshCall.TokenInstance != "grok@1793869260000" || freshCall.ArgsFP != call.ArgsFP {
		t.Fatalf("the new token's call waits on %s with instance %q; want its own entry, the new instance, and the old call's fingerprint",
			fresh.ID, freshCall.TokenInstance)
	}

	if err := c.ApproveApproval(t.Context(), entry.ID, entry.Created); err != nil {
		t.Fatalf("ApproveApproval of the first entry: %v", err)
	}

	got := g.waitApprovalEvent(t, "approval_granted", entry.ID)

	if diff := cmp.Diff([]admin.Event{wantApprovalEvent("approval_granted", call)}, got, withoutIDs); diff != "" {
		t.Errorf("the approval events (-want +got):\n%s", diff)
	}

	var detail map[string]string

	if err := json.Unmarshal(got[0].Detail, &detail); err != nil {
		t.Fatalf("detail %s: %v", got[0].Detail, err)
	}

	if want := "grok@1793869200000"; detail["client_token"] != want {
		t.Errorf("the event's client_token %q, want the first token's instance %q", detail["client_token"], want)
	}
}

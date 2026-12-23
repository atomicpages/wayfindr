package daemon

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/store"
)

// adminApprovals adapts the gateway's approval queue to admin.Approvals
// (ADR 0024), and records each answer in the event log (ADR 0027). It only
// converts: rows to admin's, gateway.ErrNoApproval and ErrApprovalChanged
// to admin's, and the change an answer made to one event. It never logs an
// entry's arguments, and no event carries them: the change is metadata
// only, as the gateway returns it.
type adminApprovals struct {
	gw     *gateway.Gateway
	events *eventLog
}

var _ admin.Approvals = adminApprovals{}

// List implements admin.Approvals.
func (a adminApprovals) List(context.Context) ([]admin.ApprovalRow, error) {
	entries := a.gw.Approvals()
	rows := make([]admin.ApprovalRow, 0, len(entries))

	for _, e := range entries {
		rows = append(rows, admin.ApprovalRow{
			ID:        e.ID,
			Client:    e.Client,
			Tool:      e.Connector + "." + e.Tool,
			Class:     string(e.Class),
			Arguments: e.Args,
			State:     adminApprovalState(e.State),
			Created:   e.Created,
			Expires:   e.Expires,
		})
	}

	return rows, nil
}

// adminApprovalState is s in admin's words. The switch lists every
// gateway state, so a new one fails the exhaustive lint here rather than
// reaching the CLI and console unnamed.
func adminApprovalState(s gateway.ApprovalState) admin.ApprovalState {
	switch s {
	case gateway.ApprovalPending:
		return admin.ApprovalPending
	case gateway.ApprovalGranted:
		return admin.ApprovalGranted
	case gateway.ApprovalDenied:
		return admin.ApprovalDenied
	}

	return admin.ApprovalState(s)
}

// Approve implements admin.Approvals.
func (a adminApprovals) Approve(_ context.Context, id string, created time.Time) error {
	ch, err := a.gw.Approve(id, created)

	return a.answered(ch, err)
}

// Deny implements admin.Approvals.
func (a adminApprovals) Deny(_ context.Context, id string, created time.Time) error {
	ch, err := a.gw.Deny(id, created)

	return a.answered(ch, err)
}

// answered records ch, the change an answer made, and returns the answer's
// error in admin's words. A failed answer records nothing, nor does one
// that changed nothing: the gateway returns the zero change for both. The
// admin API's answer is the same whether an event was recorded, since
// Record never blocks and turns away what it cannot take.
func (a adminApprovals) answered(ch gateway.ApprovalChange, err error) error {
	if err != nil {
		return adminApprovalErr(err)
	}

	if (ch != gateway.ApprovalChange{}) {
		a.events.Record(approvalEvent(ch))
	}

	return nil
}

// approvalEvent is ch, a change an answer made, as its event (ADR 0027):
// one approval_granted or approval_denied, about the call's connector,
// whose subject is the approval's id. The detail joins the event to the
// calls its entry held, each value in the text the call log holds for it,
// so that the event and a row compare equal as strings. At and UserID are
// left for the writer.
func approvalEvent(ch gateway.ApprovalChange) store.Event {
	id, created := ch.Recorded()

	// A change is only ever made to granted or denied; the entry stood
	// pending before the answer.
	kind := store.EventApprovalGranted

	if ch.State == gateway.ApprovalDenied {
		kind = store.EventApprovalDenied
	}

	return store.Event{
		Kind:      kind,
		Connector: ch.Connector,
		Subject:   id,
		Detail: eventDetail(approvalDetail{
			Created:             created,
			Tool:                ch.Tool,
			ClientToken:         ch.TokenInstance,
			ArgumentFingerprint: hex.EncodeToString(ch.ArgsFP[:]),
		}),
	}
}

// approvalDetail is the detail of an approval event: what joins the
// owner's answer to the calls its entry held (ADR 0027). An id alone
// can't, since a restart starts the ids over, so the creation instant
// travels with it. Names, an instant, and a keyed fingerprint, and never
// an argument.
type approvalDetail struct {
	// Created is the entry's creation instant, as a call row's
	// ApprovalCreated reads it.
	Created string `json:"created"`
	// Tool is the upstream tool name, as a call row's Tool reads it.
	Tool string `json:"tool"`
	// ClientToken is the client token instance the call came with, as a
	// call row's TokenInstance reads it.
	ClientToken string `json:"client_token"`
	// ArgumentFingerprint is the keyed fingerprint of the call's
	// arguments, in the form the admin API's call detail gives a row's:
	// lowercase hex.
	ArgumentFingerprint string `json:"argument_fingerprint"`
}

// adminApprovalErr translates an error of the gateway's Approve or Deny
// into admin's: ErrNoApproval into admin.ErrNoApproval, ErrApprovalChanged
// into admin.ErrApprovalChanged, any other error passed through.
func adminApprovalErr(err error) error {
	switch {
	case errors.Is(err, gateway.ErrNoApproval):
		return fmt.Errorf("%w: %w", admin.ErrNoApproval, err)
	case errors.Is(err, gateway.ErrApprovalChanged):
		return fmt.Errorf("%w: %w", admin.ErrApprovalChanged, err)
	}

	return err
}

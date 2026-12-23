package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/store"
)

// eventsTimeout bounds each event log request, as callsTimeout bounds the
// call log's: the daemon answers both from the store.
const eventsTimeout = callsTimeout

// hashPrefix is how much of a hash the text table shows, in hex
// characters: the start of a definition hash or of an argument
// fingerprint, enough to tell two apart and to look either up in --json,
// which has both in full.
const hashPrefix = 12

// eventsOptions is the flags of `events`.
type eventsOptions struct {
	connectors []string
	kinds      []string
	since      lookback
	limit      int
}

// newEventsOptions is the command's flags at their defaults. --since
// starts at the whole log, where `calls` looks back a day: an event log is
// already bounded by its retention, and a window by default would make
// "No events match." mean either an empty log or a quiet day.
func newEventsOptions() eventsOptions {
	return eventsOptions{limit: admin.DefaultCallsLimit}
}

// add registers the command's flags on fs, bound to o.
func (o *eventsOptions) add(fs *pflag.FlagSet) {
	fs.StringArrayVar(&o.connectors, "connector", nil, "only events about this connector (repeatable)")
	fs.StringArrayVar(&o.kinds, "kind", nil, "only events of these kinds (repeatable): "+strings.Join(eventKindNames(), ", "))
	fs.Var(&o.since, "since", "how far back to look, such as 90m, 36h, 7d, or 1d12h; 0 for the whole log")
	fs.IntVar(&o.limit, "limit", admin.DefaultCallsLimit, "at most this many events, newest first")
}

// query is the flags as the query the daemon takes, or an error for a flag
// out of range. A kind that is not one is refused here, naming the kinds,
// so the daemon is not asked.
func (o eventsOptions) query() (admin.EventsQuery, error) {
	for _, kind := range o.kinds {
		if !store.EventKind(kind).Valid() {
			return admin.EventsQuery{}, fmt.Errorf("invalid --kind %q: want one of %s", kind, strings.Join(eventKindNames(), ", "))
		}
	}

	if o.since < 0 {
		return admin.EventsQuery{}, fmt.Errorf("--since must not be negative")
	}

	if o.limit < 1 || o.limit > admin.MaxCallsLimit {
		return admin.EventsQuery{}, fmt.Errorf("--limit must be from 1 to %d", admin.MaxCallsLimit)
	}

	q := admin.EventsQuery{Connectors: o.connectors, Kinds: o.kinds, Limit: o.limit}

	if o.since > 0 {
		q.Since = time.Now().Add(-time.Duration(o.since))
	}

	return q, nil
}

func newEventsCmd(host Host) *cobra.Command {
	opts := newEventsOptions()

	cmd := &cobra.Command{
		Use:   "events",
		Short: "Show the event log: what changed around the calls",
		Long: `Ask the running daemon for its event log: one row per change around the
calls, newest first. ` + "`wayfindr calls`" + ` says what agents did; the event log
says what changed around what they can do. Each row gives when it
happened, the kind, the connector, the subject (the tool, connector,
client token or OAuth grant, secret, or approval id), and the detail in
words. The kinds are:

  tool added, tool changed, tool removed
      A sync first listed a tool, stored another definition of it, or
      lost it, removed upstream or hidden by the tools list. The detail
      gives the class of the definition and, for a change, the class it
      replaced when that differs and the fields that differed: title,
      description, input_schema, required, annotations, output_schema, or
      other, for a field outside those.
  connector added, connector removed, connector changed
      The config gained or lost a connector, or one of its settings
      changed. A change says whether the url changed, since that is the
      change that re-binds a connector's tokens.
  token created, token revoked
      A scoped client token, a remote one, or an OAuth grant was created
      or revoked, never its value. The detail gives which of the three it
      is, its connectors, and when it was created.
  secret set, secret deleted
      A secret was stored or deleted. Never its value.
  credential stored, credential revoked
      A connector's OAuth credential was stored by an auth flow, or
      revoked. The detail gives the grant it came from; a stored
      credential keeps none to name when it is revoked.
  approval granted, approval denied
      You answered a call that waited for your approval. The detail gives
      the tool, the client token instance, and a keyed fingerprint of the
      arguments, which reveals nothing of them.

A definition hash or an argument fingerprint shows as its first 12 hex
characters; --json has both in full.

Events are kept for [events] retention, 90 days by default. "0s" turns
the event log off, and the command then says so.

The log is not a complete record: Wayfindr drops an event rather than
slow a sync when the writer's queue is full, and the retention removes
old events.

The flags narrow the rows: --connector and --kind take a connector's
name or a kind, and each may be repeated; --since says how far back to
look, the whole log by default; --limit bounds the rows.`,
		Example: `  wayfindr events
  wayfindr events --kind tool_changed --since 7d
  wayfindr events --connector linear --kind tool_added --kind tool_removed
  wayfindr events --since 0 --limit 200 --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runEvents(cmd, host, opts) },
	}
	opts.add(cmd.Flags())
	supportsJSON(cmd)

	return cmd
}

// runEvents is `events`. A query the daemon refuses, which the checks
// above leave it no way to do, is its 400 and message.
func runEvents(cmd *cobra.Command, host Host, opts eventsOptions) error {
	q, err := opts.query()

	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), eventsTimeout)
	defer cancel()

	d, err := findDaemon(ctx, host)

	if err != nil {
		return err
	}

	res, err := d.Events(ctx, q)

	if err != nil {
		return d.explain(err)
	}

	if wantJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), res)
	}

	return writeEventsTable(cmd.OutOrStdout(), res)
}

// eventKindNames is the kinds as --kind takes them and the daemon stores
// them.
func eventKindNames() []string {
	names := make([]string, 0, len(store.EventKinds()))

	for _, kind := range store.EventKinds() {
		names = append(names, string(kind))
	}

	return names
}

// kindWords is the kind for the table's KIND column, in words: the stored
// name with its underscore as a space. The switch lists every kind, so a
// new one fails to compile here rather than print unnamed. A kind this
// build does not know, from a daemon newer than it, prints as its stored
// name.
func kindWords(kind store.EventKind) string {
	switch kind {
	case store.EventToolAdded:
		return "tool added"
	case store.EventToolChanged:
		return "tool changed"
	case store.EventToolRemoved:
		return "tool removed"
	case store.EventConnectorAdded:
		return "connector added"
	case store.EventConnectorRemoved:
		return "connector removed"
	case store.EventConnectorChanged:
		return "connector changed"
	case store.EventTokenCreated:
		return "token created"
	case store.EventTokenRevoked:
		return "token revoked"
	case store.EventSecretSet:
		return "secret set"
	case store.EventSecretDeleted:
		return "secret deleted"
	case store.EventCredentialStored:
		return "credential stored"
	case store.EventCredentialRevoked:
		return "credential revoked"
	case store.EventApprovalGranted:
		return "approval granted"
	case store.EventApprovalDenied:
		return "approval denied"
	}

	return strings.ReplaceAll(string(kind), "_", " ")
}

// The shapes of an event's detail, one per family of kinds, as the daemon
// builds each (ADR 0027). A detail is always decoded into one of these
// and never matched as text: a store may keep a JSON object's keys in an
// order of its own, and the text says less than the fields do.

// classDetail is a tool's addition or removal: the class of the
// definition the event names.
type classDetail struct {
	Class string `json:"class"`
}

// changeDetail is a tool's change: the new definition's class, the one it
// replaced, and the fields that differed, the store's names for them.
type changeDetail struct {
	Class         string   `json:"class"`
	PreviousClass string   `json:"previous_class"`
	Changed       []string `json:"changed"`
}

// connectorDetail is a connector's change: whether its url changed.
type connectorDetail struct {
	URLChanged bool `json:"url_changed"`
}

// tokenDetail is a client token's or an OAuth grant's creation or
// revocation: which of the three it is, the connectors it allows, and
// when it was created.
type tokenDetail struct {
	Kind       string   `json:"kind"`
	Connectors []string `json:"connectors"`
	Created    string   `json:"created"`
}

// credentialDetail is a credential's storage or revocation: the grant it
// came from.
type credentialDetail struct {
	Grant string `json:"grant"`
}

// approvalDetail is an approval's answer: what joins the event to the
// calls its entry held. The fingerprint is keyed, and reveals nothing.
type approvalDetail struct {
	Created             string `json:"created"`
	Tool                string `json:"tool"`
	ClientToken         string `json:"client_token"`
	ArgumentFingerprint string `json:"argument_fingerprint"`
}

// detailOf is e's detail decoded as D, one of the shapes above; ok is
// false when the row has none or it does not decode, and the caller then
// says what the columns alone say.
func detailOf[D any](e admin.Event) (d D, ok bool) {
	if len(e.Detail) == 0 || json.Unmarshal(e.Detail, &d) != nil {
		return d, false
	}

	return d, true
}

// eventDetail is what e's DETAIL cell says: what the kind has to say, in
// words, with clauses joined by "; " and a list by ", ". Nothing, which
// prints as -, for a kind with no detail. A tool event's hashes are
// columns of the row, so they show whether or not the detail decodes. The
// names in the words are printed as they are; writeEventsTable makes the
// cell visible, since a tool's name is an upstream's text.
//
// The switch lists every kind and has no default, so a kind added to the
// set fails to compile here rather than print wrongly.
func eventDetail(e admin.Event) string {
	switch e.Kind {
	case store.EventToolAdded:
		d, _ := detailOf[classDetail](e)

		return toolWords(d.Class, "", nil, e.DefinitionHash, e.PreviousDefinitionHash)
	case store.EventToolChanged:
		d, _ := detailOf[changeDetail](e)

		return toolWords(d.Class, d.PreviousClass, d.Changed, e.DefinitionHash, e.PreviousDefinitionHash)
	case store.EventToolRemoved:
		d, _ := detailOf[classDetail](e)

		return toolWords(d.Class, "", nil, e.DefinitionHash, e.PreviousDefinitionHash)
	case store.EventConnectorAdded:
		return ""
	case store.EventConnectorRemoved:
		return ""
	case store.EventConnectorChanged:
		d, ok := detailOf[connectorDetail](e)

		if !ok {
			return ""
		}

		if d.URLChanged {
			return "url changed"
		}

		return "url unchanged"
	case store.EventTokenCreated:
		return tokenWords(e)
	case store.EventTokenRevoked:
		return tokenWords(e)
	case store.EventSecretSet:
		return ""
	case store.EventSecretDeleted:
		return ""
	case store.EventCredentialStored:
		return grantWords(e)
	case store.EventCredentialRevoked:
		return grantWords(e)
	case store.EventApprovalGranted:
		return approvalWords(e)
	case store.EventApprovalDenied:
		return approvalWords(e)
	}

	return ""
}

// toolWords is a tool event's detail: the class of the definition, for a
// change the class it replaced when that differs and the fields that
// changed, and the definition hash, for a change the one it replaced, an
// arrow, and the new one. What the row or its detail does not hold is
// left out.
func toolWords(class, previousClass string, changed []string, hash, previousHash string) string {
	var parts []string

	switch {
	case class == "" && previousClass == "":
	case previousClass == "" || previousClass == class:
		parts = append(parts, class)
	default:
		parts = append(parts, class+", was "+previousClass)
	}

	if len(changed) > 0 {
		parts = append(parts, joinAnd(changed)+" changed")
	}

	switch {
	case previousHash == "":
		if hash != "" {
			parts = append(parts, "definition "+shortHash(hash))
		}
	case hash == "":
		parts = append(parts, "definition "+shortHash(previousHash))
	default:
		parts = append(parts, "definition "+shortHash(previousHash)+" → "+shortHash(hash))
	}

	return strings.Join(parts, "; ")
}

// tokenWords is a token event's detail: the kind of client token or OAuth
// grant, the connectors it allows, and when it was created, as the daemon
// wrote the instant, to the millisecond.
func tokenWords(e admin.Event) string {
	d, ok := detailOf[tokenDetail](e)

	if !ok {
		return ""
	}

	var parts []string

	if d.Kind != "" {
		parts = append(parts, d.Kind)
	}

	if len(d.Connectors) == 0 {
		parts = append(parts, "no connectors")
	} else {
		parts = append(parts, "connectors "+strings.Join(d.Connectors, ", "))
	}

	if d.Created != "" {
		parts = append(parts, "created "+d.Created)
	}

	return strings.Join(parts, "; ")
}

// grantWords is a credential event's detail: the grant the credential
// came from. A stored credential keeps none, so its revocation says
// nothing.
func grantWords(e admin.Event) string {
	d, ok := detailOf[credentialDetail](e)

	if !ok || d.Grant == "" {
		return ""
	}

	return "grant " + d.Grant
}

// approvalWords is an approval event's detail: the tool, qualified by the
// event's connector as a call row's TOOL column spells it, the instance
// of the client token the call came with, and the argument fingerprint.
func approvalWords(e admin.Event) string {
	d, ok := detailOf[approvalDetail](e)

	if !ok {
		return ""
	}

	var parts []string

	if d.Tool != "" {
		tool := d.Tool

		if e.Connector != "" {
			tool = e.Connector + "." + d.Tool
		}

		parts = append(parts, "tool "+tool)
	}

	if d.ClientToken != "" {
		parts = append(parts, "token "+d.ClientToken)
	}

	if d.ArgumentFingerprint != "" {
		parts = append(parts, "argument fingerprint "+shortHash(d.ArgumentFingerprint))
	}

	return strings.Join(parts, "; ")
}

// shortHash is the first hashPrefix hex characters of a hash, or the
// whole of a shorter one.
func shortHash(hash string) string {
	if len(hash) <= hashPrefix {
		return hash
	}

	return hash[:hashPrefix]
}

// eventsOff says the event log is off, in place of an empty table, and
// under rows recorded before it was turned off: with a retention of 0s
// nothing is recorded and nothing is pruned, so those stay to be read
// (ADR 0027).
const eventsOff = "The event log is off: [events] retention is 0s, so nothing is recorded. Set a retention to turn it on.\n"

// writeEventsTable prints one row per event, newest first, and says so
// when there are none or the event log is off. Times are UTC.
//
// The CONNECTOR, SUBJECT, and DETAIL cells go through redact.Visible, as
// the approvals table's cells do (writeApprovalsTable): each carries a
// name someone else wrote, a tool an upstream published or a connector a
// config names, which the store keeps unclipped, since a tool's name
// needs only be non-empty. So a character that would act on the terminal
// or that the owner could not see, and a run of spaces or a line break
// that could forge or hide a row, print as an escape. The detail is made
// visible whole, which covers every name its words hold, an approval's
// tool and a token's connectors among them. The kind, the times, and the
// hashes are the command's own words and the store's hex, and need
// nothing.
func writeEventsTable(w io.Writer, res admin.Events) error {
	var b bytes.Buffer

	if len(res.Events) == 0 {
		if res.Retention == "0s" {
			// The line says why nothing matches, so that is all.
			b.WriteString(eventsOff)
		} else {
			b.WriteString("No events match.\n")
		}
	} else {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		rows := []string{"TIME\tKIND\tCONNECTOR\tSUBJECT\tDETAIL"}

		for _, e := range res.Events {
			rows = append(rows, strings.Join([]string{
				formatTime(e.At), kindWords(e.Kind), orDash(redact.Visible(e.Connector)), orDash(redact.Visible(e.Subject)),
				orDash(redact.Visible(eventDetail(e))),
			}, "\t"))
		}

		// A tabwriter over a bytes.Buffer cannot fail.
		_, _ = io.WriteString(tw, strings.Join(rows, "\n")+"\n")
		_ = tw.Flush()

		if res.Retention == "0s" {
			b.WriteString("\n" + eventsOff)
		}
	}

	_, err := w.Write(b.Bytes())

	return err
}

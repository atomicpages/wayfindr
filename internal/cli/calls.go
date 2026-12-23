package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/store"
)

// callsTimeout bounds each call log request; the daemon answers both from
// the store.
const callsTimeout = 10 * time.Second

// callsOptions is the flags of the call log's listing, which `calls` and
// `calls list` share.
type callsOptions struct {
	connectors []string
	tokens     []string
	tools      []string
	classes    []string
	chain      string
	since      lookback
	errorsOnly bool
	repeats    bool
	limit      int
}

// newCallsOptions is the listing's flags at their defaults.
func newCallsOptions() callsOptions {
	return callsOptions{since: lookback(24 * time.Hour), limit: admin.DefaultCallsLimit}
}

// add registers the listing's flags on fs, bound to o.
func (o *callsOptions) add(fs *pflag.FlagSet) {
	fs.StringArrayVar(&o.connectors, "connector", nil, "only calls to this connector (repeatable)")
	fs.StringArrayVar(&o.tokens, "token", nil, "only calls that authenticated with this client token, by name (repeatable)")
	fs.StringArrayVar(&o.tools, "tool", nil, "only calls to this tool by qualified name, connector.tool (repeatable)")
	fs.StringArrayVar(&o.classes, "class", nil, "only calls to tools of this class: read, write, or destructive (repeatable)")
	fs.StringVar(&o.chain, "chain", "", "only the rounds of the call with this chain id")
	fs.Var(&o.since, "since", "how far back to look, such as 90m, 36h, 7d, or 1d12h; 0 for the whole log")
	fs.BoolVar(&o.errorsOnly, "errors", false, "only calls whose result is not ok")
	fs.BoolVar(&o.repeats, "repeats", false, "only calls made more than once")
	fs.IntVar(&o.limit, "limit", admin.DefaultCallsLimit, "at most this many calls, newest first")
}

// query is the flags as the query the daemon takes, or an error for a flag
// out of range.
func (o callsOptions) query() (admin.CallsQuery, error) {
	if o.since < 0 {
		return admin.CallsQuery{}, fmt.Errorf("--since must not be negative")
	}

	if o.limit < 1 || o.limit > admin.MaxCallsLimit {
		return admin.CallsQuery{}, fmt.Errorf("--limit must be from 1 to %d", admin.MaxCallsLimit)
	}

	q := admin.CallsQuery{
		Connectors: o.connectors,
		Tokens:     o.tokens,
		Tools:      o.tools,
		Classes:    o.classes,
		Chain:      o.chain,
		ErrorsOnly: o.errorsOnly,
		Repeats:    o.repeats,
		Limit:      o.limit,
	}

	if o.since > 0 {
		q.Since = time.Now().Add(-time.Duration(o.since))
	}

	return q, nil
}

func newCallsCmd(host Host) *cobra.Command {
	opts := newCallsOptions()

	cmd := &cobra.Command{
		Use:   "calls",
		Short: "Show the tools agents called through Wayfindr",
		Long: `Ask the running daemon for its call log: one row per call_tool call, newest
first. ID is the call's id in the log; copy it into ` + "`wayfindr calls show`" + ` to
read one call in full. Each row also shows when the call started, the
client, the client token it authenticated with, the tool and its class, how
long the upstream took, how it ended, and how big the result was. A call
that did not end ok is followed by the error text the agent got back.
Arguments and results are not stored unless [calls] capture is on for the
tool's class; then they are kept sealed with the master key, and ` + "`wayfindr calls show`" + ` prints them.

CLASS is what the tool's annotations say it does: read, write, or
destructive. It is - for a call that resolved no tool.

A tool followed by ×N was sent N times. N is the call's matching requests:
the calls that sent the same arguments with the same client token,
connector, and tool, this one among them. Wayfindr matches them by a
fingerprint, a keyed digest of the arguments: two rows with one fingerprint
are the same call made twice, and a fingerprint reveals nothing about the
arguments. A match shows the call was made again, not that the tool did the
same thing twice.

A call that asks the client for input and is answered is logged once per
request: the call that asked, and each answer. Those rows form a chain, and
each is a round of it, numbered from 1.

With no subcommand this lists the calls. The flags narrow them: --connector,
--token, --tool, and --class take a connector, a client token's name, a
qualified tool name (connector.tool), or a class, and each may be repeated;
--chain lists the rounds of one call; --repeats lists only calls made more
than once.`,
		Example: `  wayfindr calls --errors --since 7d
  wayfindr calls --class destructive --repeats
  wayfindr calls show 0193f0c5-6b2e-7000-8000-000000000007`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runCallsList(cmd, host, opts) },
	}
	opts.add(cmd.Flags())
	cmd.AddCommand(newCallsListCmd(host), newCallsShowCmd(host))
	supportsJSON(cmd)

	return cmd
}

func newCallsListCmd(host Host) *cobra.Command {
	opts := newCallsOptions()

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the call log (the same as `wayfindr calls`)",
		Args:    cobra.NoArgs,
		RunE:    func(cmd *cobra.Command, _ []string) error { return runCallsList(cmd, host, opts) },
	}
	opts.add(cmd.Flags())
	supportsJSON(cmd)

	return cmd
}

// runCallsList is `calls` and `calls list`. A query the daemon refuses,
// such as a tool name without a connector, is its 400 and message.
func runCallsList(cmd *cobra.Command, host Host, opts callsOptions) error {
	q, err := opts.query()

	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), callsTimeout)
	defer cancel()

	d, err := findDaemon(ctx, host)

	if err != nil {
		return err
	}

	res, err := d.Calls(ctx, q)

	if err != nil {
		return d.explain(err)
	}

	if wantJSON(cmd) {
		return writeCallsJSON(cmd.OutOrStdout(), res)
	}

	return writeCallsTable(cmd.OutOrStdout(), res)
}

func newCallsShowCmd(host Host) *cobra.Command {
	return supportsJSON(&cobra.Command{
		Use:   "show <id>",
		Short: "Show one call in full, with the rounds of its chain",
		Long: `Print one call of the call log in full, then the rounds of its chain,
oldest first, each with its id so you can show another round the same way.
Every field the daemon records gets a line: when the call started and who
made it, through which door (a client connection or the admin API), the
tool and the class and definition hash it resolved to, how it ended and how
long it took, the size and the fingerprint of its arguments and of its
result, the chain and round it belongs to, the approval it waited for or
spent, and the error text when the call did not end ok. A field the call
log doesn't hold is -, and an argument size of 0 B means the call sent no
arguments.

After the definition hash comes the definition the call ran under, as the
catalog held it when the call arrived: its class and name, when it was
first and last seen, when it stopped being current if it has, and the
definition itself. A definition that is no longer stored says so in its
place, and a call logged before definitions were kept, or one that
resolved no tool, has none.

Arguments and results are not stored unless [calls] capture is on for the
tool's class. Then they are kept sealed with the master key, and this
command prints them, each on a line of its own, after a Capture line: on
while they are kept, expired once [calls] capture_retention has passed and
they were deleted, or off when the call was never captured. A payload cut
at [calls] capture_max_bytes is shown as the prefix that was kept, under a
label that says it was cut.

A call that asks the client for input and is answered is logged once per
request: the call that asked, and each answer. Those rows form a chain, and
each is a round of it, numbered from 1. A call logged before chains were
recorded lists only itself.

The id is in the ID column of ` + "`wayfindr calls`" + `. An id the call log
doesn't hold, because it was pruned or never existed, is an error.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runCallsShow(cmd, host, args[0]) },
	})
}

// runCallsShow is `calls show <id>`. An id the daemon answers 404 is its
// sentence, as `calls` shows any other refused request.
func runCallsShow(cmd *cobra.Command, host Host, id string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), callsTimeout)
	defer cancel()

	d, err := findDaemon(ctx, host)

	if err != nil {
		return err
	}

	res, err := d.CallDetail(ctx, id)

	if err != nil {
		return d.explain(err)
	}

	if wantJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), res)
	}

	return writeCallDetail(cmd.OutOrStdout(), res)
}

// day is what d stands for in --since: 24 hours, not a calendar day.
const day = 24 * time.Hour

// lookback is the --since flag: a Go duration, which may lead with a whole
// number of days, as in 7d or 1d12h.
type lookback time.Duration

func (l *lookback) Set(s string) error {
	d, err := parseLookback(s)

	if err != nil {
		return err
	}

	*l = lookback(d)

	return nil
}

func (l *lookback) String() string { return time.Duration(*l).String() }

func (l *lookback) Type() string { return "duration" }

// errLookback is a --since value that is not a duration.
var errLookback = errors.New("want a duration such as 90m, 36h, 7d, or 1d12h")

// parseLookback reads a Go duration (time.ParseDuration), optionally led by
// a sign and a whole number of days: "7d", "1d12h", "-1d". The days come
// first, so "12h1d" is refused, as is a sign after them.
func parseLookback(s string) (time.Duration, error) {
	rest, neg := strings.CutPrefix(s, "-")

	if !neg {
		rest = strings.TrimPrefix(rest, "+")
	}

	var days int64
	numDays, after, hasDays := strings.Cut(rest, "d")

	if hasDays {
		n, err := strconv.ParseInt(numDays, 10, 64)

		// ParseInt takes a sign; days are digits only.
		if err != nil || n < 0 || numDays[0] < '0' || numDays[0] > '9' || n > int64(math.MaxInt64/day) {
			return 0, errLookback
		}

		days, rest = n, after
	}

	var d time.Duration

	if rest != "" || !hasDays {
		var err error

		if rest == "" || rest[0] == '+' || rest[0] == '-' {
			return 0, errLookback
		}

		if d, err = time.ParseDuration(rest); err != nil {
			return 0, errLookback
		}
	}

	total := time.Duration(days) * day

	if d > math.MaxInt64-total {
		return 0, errLookback
	}

	total += d

	if neg {
		total = -total
	}

	return total, nil
}

func writeCallsJSON(w io.Writer, res admin.Calls) error {
	b, err := json.MarshalIndent(res, "", "  ")

	if err != nil {
		return err
	}

	_, err = w.Write(append(b, '\n'))

	return err
}

// writeCallsTable prints one row per call, newest first, and says so when
// there are none or the call log is off. Times are UTC.
func writeCallsTable(w io.Writer, res admin.Calls) error {
	var b bytes.Buffer

	if len(res.Calls) == 0 {
		b.WriteString("No calls match.\n")
	} else {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		rows := []string{"ID\tTIME\tCLIENT\tTOKEN\tTOOL\tCLASS\tDURATION\tRESULT\tSIZE"}

		for _, c := range res.Calls {
			rows = append(rows, strings.Join([]string{
				orDash(c.ID), formatTime(c.StartedAt), orDash(c.Client), orDash(c.TokenName), callTool(c) + repeatMarker(c), orDash(c.Class),
				callDuration(c.DurationMS), callResult(c), callSize(c.ResultBytes),
			}, "\t"))
		}

		// A tabwriter over a bytes.Buffer cannot fail.
		_, _ = io.WriteString(tw, strings.Join(rows, "\n")+"\n")
		_ = tw.Flush()

		// A call that is not ok is followed by its error text, under the
		// result. It is added after the table is laid out: a row with fewer
		// cells would break the RESULT and SIZE columns into blocks that
		// each align on their own. The header is ASCII, so the offset of
		// RESULT in it is the indent, in characters. The daemon stores the
		// text printable and on one line.
		lines := strings.SplitAfter(b.String(), "\n")
		indent := strings.Repeat(" ", strings.Index(lines[0], "RESULT"))
		b.Reset()

		for i, line := range lines {
			b.WriteString(line)

			if i > 0 && i <= len(res.Calls) && res.Calls[i-1].Error != "" {
				b.WriteString(indent + res.Calls[i-1].Error + "\n")
			}
		}
	}

	if res.Retention == "0s" {
		b.WriteString("\nThe call log is off: [calls] retention is 0s, so no calls are recorded.\n")
	}

	_, err := w.Write(b.Bytes())

	return err
}

// callField is one labelled line of `calls show`: a field's name and its
// value, laid out in one column.
type callField struct{ label, value string }

// writeCallDetail prints one call in full, a labelled line per field the
// daemon records, with the lines of the definition the call ran under
// after its hash (definitionFields), then what capture kept of the call
// (ADR 0026), then the rounds of its chain, oldest first, as a small table
// with each round's id. A field the call log doesn't hold is -, as in the
// listing; the error text has a line only when there is one. The count of
// matching requests belongs to the listing, which alone makes it, so it
// has no line here. Times are UTC.
//
// A Capture line gives the state of the call's payloads. While they are
// kept (on), the arguments and the result follow, each on a line of its
// own (payloadField); once they have expired, one line says so; when the
// call was never captured (off), nothing more is printed. A payload is
// printed only in the on state, whatever else the detail carries.
func writeCallDetail(w io.Writer, d admin.CallDetail) error {
	c := d.Call

	fields := []callField{
		{"ID", orDash(c.ID)},
		{"Time", formatTime(c.StartedAt)},
		{"Client", orDash(c.Client)},
		{"Token", orDash(c.TokenName)},
		{"Token instance", orDash(c.TokenInstance)},
		{"Door", orDash(c.Door)},
		{"Tool", callTool(c)},
		{"Class", orDash(c.Class)},
		{"Definition hash", orDash(c.DefinitionHash)},
	}

	fields = append(fields, definitionFields(d.Definition)...)

	fields = append(fields, []callField{
		{"Profile", orDash(c.Profile)},
		{"Result", string(c.Result)},
		{"Kind", orDash(c.Kind)},
		{"Case", orDash(c.Case)},
		{"Duration", callDuration(c.DurationMS)},
		{"Argument size", callSize(c.ArgsBytes)},
		{"Argument fingerprint", orDash(c.ArgsFP)},
		{"Result size", callSize(c.ResultBytes)},
		{"Result fingerprint", orDash(c.ResultFP)},
		{"Chain", orDash(c.Chain)},
		{"Round", countOrDash(c.Round)},
		{"Approval", orDash(c.Approval)},
		{"Approval created", orDash(c.ApprovalCreated)},
	}...)

	if c.Error != "" {
		fields = append(fields, callField{"Error", c.Error})
	}

	// The state is the daemon's word, shown as it is. Only its three
	// spellings are read below; any other prints no payload.
	fields = append(fields, callField{"Capture", orDash(redact.Visible(d.Capture))})

	var b bytes.Buffer
	width := 0

	for _, f := range fields {
		width = max(width, len(f.label))
	}

	for _, f := range fields {
		// A bytes.Buffer cannot fail.
		// The width is the longest label, without its colon: one more
		// makes room for the colon, so every value starts in one column,
		// where the longest label otherwise stands a column to the right.
		fmt.Fprintf(&b, "%-*s  %s\n", width+1, f.label+":", f.value)
	}

	// The payload lines take the fields' column, not the widest label of
	// their own: a cut label is long, and would push every field to the
	// right.
	var payload admin.Payload

	if d.Payload != nil {
		payload = *d.Payload
	}

	switch d.Capture {
	case admin.CaptureOn:
		// A bytes.Buffer cannot fail.
		label, value := payloadField("Arguments", payload.Arguments, d.ArgsCut, captureNoArguments)
		fmt.Fprintf(&b, "%-*s  %s\n", width+1, label, value)

		label, value = payloadField("Result", payload.Result, d.ResultCut, captureNoResult)
		fmt.Fprintf(&b, "%-*s  %s\n", width+1, label, value)
	case admin.CaptureExpired:
		// Indented to the values' column, as a line of the Capture line's.
		fmt.Fprintf(&b, "%*s  %s\n", width+1, "", captureExpired)
	}

	if len(d.Rounds) > 0 {
		b.WriteString("\nRounds, oldest first:\n")

		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		rows := []string{"ID\tTIME\tROUND\tRESULT\tDURATION\tSIZE"}

		for _, r := range d.Rounds {
			rows = append(rows, strings.Join([]string{
				orDash(r.ID), formatTime(r.StartedAt), countOrDash(r.Round), callResult(r), callDuration(r.DurationMS), callSize(r.ResultBytes),
			}, "\t"))
		}

		_, _ = io.WriteString(tw, strings.Join(rows, "\n")+"\n")
		_ = tw.Flush()
	}

	_, err := w.Write(b.Bytes())

	return err
}

// The one line `calls show` prints for a call whose definition cannot be
// shown, each under a Definition label (ADR 0027).
const (
	// definitionMissing completes the line for a row whose hash no
	// version holds: the definition was replaced before the history
	// began. A version a retained call names is never pruned (ADR
	// 0027), so that is the one way it can be missing. The row's hash
	// follows it.
	definitionMissing = "The version this call ran under is no longer stored: it was replaced before definitions were kept."

	// definitionNone is the line for a row with no hash to resolve: one
	// logged before hashes were recorded, or one that resolved no tool.
	definitionNone = "No definition is kept for this call: it was logged before definitions were kept, or it resolved no tool."
)

// definitionFields is the definition the call ran under (ADR 0027), the
// lines after the row's Definition hash, by the state the daemon reports.
//
// An available version gives its class and name, when it was first and
// last seen, when it stopped being current once it has, and the
// definition itself, printed as a captured payload is (payloadField):
// decoded, with its keys sorted and every invisible character an escape,
// since it is text an upstream published. The name goes through
// redact.Visible for the same reason: the history keeps a version's exact
// name, unclipped, where the call log clips the name the agent wrote. A
// hash no version holds says so and names the hash, so the row is never
// read against today's definition. A row with no hash says why it has
// none. A state this build does not know, from a daemon newer than it,
// prints a dash.
func definitionFields(d admin.CallDefinition) []callField {
	switch d.State {
	case admin.DefinitionAvailable:
		fields := []callField{
			{"Definition class", orDash(d.Class)},
			{"Definition name", orDash(redact.Visible(d.Name))},
			{"Definition first seen", timeOrDash(d.FirstSeen)},
			{"Definition last seen", timeOrDash(d.LastSeen)},
		}

		if d.RetiredAt != nil {
			fields = append(fields, callField{"Definition retired at", formatTime(*d.RetiredAt)})
		}

		text := "-"

		if d.Text != "" {
			// A version is stored whole, so it is read as JSON, and
			// a value that is not JSON shows as it is.
			text = redact.VisibleArguments(json.RawMessage(d.Text), "")
		}

		return append(fields, callField{"Definition", text})
	case admin.DefinitionMissing:
		line := definitionMissing

		if d.DefinitionHash != "" {
			line += " Its definition hash is " + d.DefinitionHash + "."
		}

		return []callField{{"Definition", line}}
	case admin.DefinitionNone:
		return []callField{{"Definition", definitionNone}}
	}

	return []callField{{"Definition", "-"}}
}

// timeOrDash is t in UTC, or a dash when it was not recorded.
func timeOrDash(t time.Time) string {
	if t.IsZero() {
		return "-"
	}

	return formatTime(t)
}

// The lines a captured call's detail adds under its Capture line (ADR
// 0026). A payload the call stored none of says so; a cut one is marked,
// since what is shown is a prefix of what was sent or came back.
const (
	captureNoArguments = "No arguments were sent."
	captureNoResult    = "No result came back."

	// captureCut completes a payload's label, Arguments or Result, when the
	// payload was cut at [calls] capture_max_bytes.
	captureCut = " (cut at the cap; the rest was not kept)"

	// captureExpired says why an expired call shows no payload: the row
	// outlives what it kept.
	captureExpired = "The arguments and result were captured and have since been deleted, after [calls] capture_retention."
)

// payloadField is one captured payload's line under a Capture line of on:
// its label and its value. A whole payload goes through
// redact.VisibleArguments, as `wayfindr approvals` shows an approval's
// arguments: decoded, keys sorted, and every invisible character as an
// escape. A cut payload is a prefix that may be invalid JSON, so it is
// never handed to anything that parses: it goes through redact.Visible as
// untrusted text, under a label that says it was cut. An empty payload is
// one the call stored none of, and reads none, which says which. Nothing a
// payload holds reaches the terminal as it is: an agent or an upstream
// wrote it.
func payloadField(name, payload string, cut bool, none string) (label, value string) {
	if payload == "" {
		return name + ":", none
	}

	if cut {
		return name + captureCut + ":", redact.Visible(payload)
	}

	return name + ":", redact.VisibleArguments(json.RawMessage(payload), "")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

// countOrDash is n, or a dash when it is not recorded.
func countOrDash(n int) string {
	if n < 1 {
		return "-"
	}

	return strconv.Itoa(n)
}

// callTool is the qualified name as the agent wrote it.
func callTool(c admin.Call) string {
	if c.Connector == "" {
		return orDash(c.Tool)
	}

	return c.Connector + "." + c.Tool
}

// repeatMarker is " ×N" for a call with matching requests (GLOSSARY:
// Matching requests), N being their count, and nothing for a call made
// once. A call that was not dispatched, or lacks what it is grouped by,
// counts 0 and gets no marker.
func repeatMarker(c admin.Call) string {
	if c.Repeats < 2 {
		return ""
	}

	return " ×" + strconv.Itoa(c.Repeats)
}

// callDuration renders milliseconds below a second, and tenths of a
// second from there.
func callDuration(ms *int64) string {
	switch {
	case ms == nil:
		return "-"
	case *ms < 1000:
		return fmt.Sprintf("%dms", *ms)
	default:
		return fmt.Sprintf("%.1fs", float64(*ms)/1000)
	}
}

// callSize is a size the daemon sends, the result's or the arguments', in
// binary units, or a dash when it has none: the arguments of a row logged
// before their size was recorded. A size of 0 is 0 B, which says the call
// sent no arguments.
func callSize(n *int64) string {
	if n == nil {
		return "-"
	}

	return admin.FormatBytes(*n)
}

// callResult is the result, followed for a call that is not ok by its
// Case, or its Kind when it has none.
func callResult(c admin.Call) string {
	why := c.Case

	if why == "" {
		why = c.Kind
	}

	if c.Result == store.CallOK || why == "" {
		return string(c.Result)
	}

	return string(c.Result) + ": " + why
}

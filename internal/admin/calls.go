package admin

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/store"
)

const (
	// DefaultCallsLimit is GET /admin/calls's limit when the query has none.
	DefaultCallsLimit = 50
	// MaxCallsLimit is the largest limit GET /admin/calls accepts.
	MaxCallsLimit = 1000
	// allRounds is the limit GET /admin/calls/{id} lists a chain's rounds
	// with: every one retained, since no chain has so many.
	allRounds = math.MaxInt32
)

// msgCallsUnavailable is what both call log routes answer when the store
// fails: the reason goes to the daemon log.
const msgCallsUnavailable = "call log unavailable; see the daemon log"

// msgPayloadsUnavailable is what GET /admin/calls/{id} answers when a
// captured call's payloads cannot be opened: the reason goes to the daemon
// log as the call's id and a PayloadOpenReason, never as the error's text,
// which could quote what the agent sent (ADR 0026).
const msgPayloadsUnavailable = "call payloads unavailable; see the daemon log"

// CallsQuery selects the calls GET /admin/calls lists. Every filter that is
// set applies, together with the others.
type CallsQuery struct {
	// Connectors keeps only calls to these connectors; empty keeps all.
	Connectors []string
	// Tokens keeps only calls that authenticated with a client token of one
	// of these names; empty keeps all.
	Tokens []string
	// Tools keeps only calls to these tools by qualified name,
	// <connector>.<tool>; empty keeps all.
	Tools []string
	// Classes keeps only calls that resolved to one of these classes
	// (GLOSSARY: Tool class): "read", "write", or "destructive". Empty keeps
	// all. A call that resolved no catalog entry has no class.
	Classes []string
	// Chain keeps only the rounds of the call with this chain id
	// (GLOSSARY: Chain); empty keeps all.
	Chain string
	// Since keeps only calls that started at or after it; zero keeps all.
	Since time.Time
	// ErrorsOnly keeps only calls whose result is not ok.
	ErrorsOnly bool
	// Repeats keeps only calls with matching requests (GLOSSARY: Matching
	// requests): those whose Repeats is two or more.
	Repeats bool
	// Limit is the most calls listed, newest first: 1 to MaxCallsLimit,
	// or 0 for DefaultCallsLimit.
	Limit int
}

// Calls is the body of GET /admin/calls.
type Calls struct {
	// Retention is calls.retention as a Go duration, such as "720h0m0s".
	// "0s" means the call log is off: nothing is recorded.
	Retention string `json:"retention"`
	// Calls are the matching calls, newest first. Always an array.
	Calls []Call `json:"calls"`
}

// Call is one row of the call log. It never holds the call's arguments or
// result: only the size of the result and the error text of a call that is
// not ok, and what the call resolved to (ADR 0014, amended), of which the
// fingerprints are keyed digests that can't be read back. The fields of a
// call logged before they were recorded are absent.
type Call struct {
	// ID is the call's id in the log, the id GET /admin/calls/{id} reads.
	// Always present.
	ID string `json:"id"`
	// StartedAt is when the call arrived, in UTC.
	StartedAt time.Time `json:"started_at"`
	// Client names the calling client; absent when unknown.
	Client string `json:"client,omitempty"`
	// TokenName names the client token the call authenticated with: "default"
	// or a scoped token's name. Unlike Client, the daemon checked it.
	// Absent when unknown, as for calls logged before tokens were recorded.
	TokenName string `json:"token_name,omitempty"`
	// Connector and Tool are as the agent wrote them; Connector is empty
	// when the name had no dot, and both are when there was no name.
	Connector string `json:"connector"`
	Tool      string `json:"tool"`
	// DurationMS is how long Wayfindr spent on the upstream call,
	// connecting included; absent when the call never reached that point.
	DurationMS *int64           `json:"duration_ms,omitempty"`
	Result     store.CallResult `json:"result"`
	// ResultBytes is the size of the result the agent got back: the length
	// of its JSON encoding, content and structuredContent included. Absent
	// when no upstream result came back (a refusal, a failure), for an
	// input_required call, and for calls logged before it was recorded.
	ResultBytes *int64 `json:"result_bytes,omitempty"`
	// Kind and Case say why a call that is not ok ended as it did, in the
	// gateway's or the upstream's vocabulary; absent when not known.
	Kind string `json:"kind,omitempty"`
	Case string `json:"case,omitempty"`
	// Error is the error text the agent got back from a call that is not
	// ok, on one line and at most 500 bytes; absent when ok or not known.
	Error string `json:"error,omitempty"`

	// Class is the class of the catalog entry the call resolved to
	// (GLOSSARY: Tool class): "read", "write", or "destructive"; absent
	// when no entry was resolved.
	Class string `json:"class,omitempty"`
	// DefinitionHash identifies the entry the call was validated against:
	// the SHA-256 of its stored definition, as lowercase hex; absent when
	// no entry was resolved.
	DefinitionHash string `json:"definition_hash,omitempty"`
	// Profile is the profile the request named (GLOSSARY: Profile); absent
	// when it named none.
	Profile string `json:"profile,omitempty"`
	// TokenInstance is the instance of the client token the call came with,
	// such as "nightly@1763000000000": its name and, for a scoped token or
	// an OAuth grant, when it was created, so a token created again under a
	// revoked one's name is not read as the old one. Absent when unknown.
	TokenInstance string `json:"token_instance,omitempty"`
	// Door is which entry took the call (GLOSSARY: Door): "mcp" for a client
	// connection or "admin" for the admin API. The daemon sets it, unlike
	// Client, which any client can assert. Absent for calls logged before
	// it was recorded.
	Door string `json:"door,omitempty"`
	// ArgsBytes is the size of the call's arguments as sent, 0 when it sent
	// none: metadata, never the arguments. Absent only for a call logged
	// before the size was recorded, so a client can tell the two apart.
	ArgsBytes *int64 `json:"args_bytes,omitempty"`
	// ArgsFP is the argument fingerprint, a keyed digest of the canonical
	// arguments as lowercase hex: two calls with the same one sent the same
	// arguments. Absent when not recorded.
	ArgsFP string `json:"args_fp,omitempty"`
	// ResultFP is the result fingerprint, over the result's JSON encoding
	// with the same binding, as lowercase hex. Absent when no result came
	// back, as ResultBytes is.
	ResultFP string `json:"result_fp,omitempty"`
	// Chain is the id shared by every round of one logical call (GLOSSARY:
	// Chain). Absent for calls logged before chains.
	Chain string `json:"chain,omitempty"`
	// Round is the call's place in its chain, from 1. Absent for calls
	// logged before chains.
	Round int `json:"round,omitempty"`
	// Repeats is the call's count of matching requests (GLOSSARY: Matching
	// requests): how many dispatched chains, its own among them, sent the
	// same arguments with the same token instance, connector, and tool, in
	// the listing it was counted in. Absent, as 0, for a call that was
	// never dispatched or lacks what it is grouped by. Only a listing
	// counts: GET /admin/calls/{id} leaves it out.
	Repeats int `json:"repeats,omitempty"`
	// Approval is the id of the approval entry involved (ADR 0024): of a
	// pending, denied, or expired refusal, or of the approval the call spent
	// (GLOSSARY: Spent). Absent when none was.
	Approval string `json:"approval,omitempty"`
	// ApprovalCreated is when that entry was created, RFC 3339 with
	// nanoseconds in UTC. An id is short and can be given to a later entry,
	// so the two together identify one. Absent when Approval is.
	ApprovalCreated string `json:"approval_created,omitempty"`
}

// The capture states GET /admin/calls/{id} reports for its call (ADR
// 0026): its payloads are kept, were pruned, or were never sealed.
const (
	CaptureOn      = "on"
	CaptureExpired = "expired"
	CaptureOff     = "off"
)

// Payload is a captured call's arguments and result (ADR 0026), opened for
// the owner. Each is a JSON string, never raw JSON: a cut payload is not
// valid JSON, and must still leave the response decodable. A field is left
// out when the call stored none of it.
type Payload struct {
	Arguments string `json:"arguments,omitempty"`
	Result    string `json:"result,omitempty"`
}

// CallDetail is the body of GET /admin/calls/{id}: the call, as the list
// renders a row, the state of its capture, and the rounds of its chain.
// Only the requested row carries payloads (ADR 0026): the rounds, as the
// listing, stay metadata-only.
type CallDetail struct {
	Call
	// Capture is the state of the call's captured payloads: CaptureOn when
	// at least one sealed payload is kept, CaptureExpired when they were
	// pruned, and CaptureOff when the call was never captured.
	Capture string `json:"capture"`
	// ArgsCut says the captured arguments were cut at capture_max_bytes, so
	// the payload holds a prefix rather than the whole; absent when they
	// were not. It is the row's own flag: it stays after the payloads are
	// pruned.
	ArgsCut bool `json:"args_cut,omitempty"`
	// ResultCut says the captured result was cut the same way; absent when
	// it was not.
	ResultCut bool `json:"result_cut,omitempty"`
	// Payload is the call's payloads, opened, when Capture is CaptureOn;
	// nil otherwise.
	Payload *Payload `json:"payload,omitempty"`
	// Rounds are the retained rows of the call's chain, oldest first, the
	// call itself among them. Always an array: a call logged before chains
	// has just itself.
	Rounds []Call `json:"rounds"`
	// Definition says which definition the call ran under (GLOSSARY: Tool
	// version): the version its hash resolves to, that no version holds it,
	// or that the row has no hash to resolve (ADR 0027). Always present,
	// whatever the rest of the detail is.
	Definition CallDefinition `json:"definition"`
}

// The states of a call detail's definition: what the hash the row names
// resolves to (ADR 0027).
const (
	// DefinitionAvailable: a version of the user's holds the row's hash,
	// and carries the definition the call ran under.
	DefinitionAvailable = "available"
	// DefinitionMissing: no version of the user's holds the row's hash. It
	// was replaced before the history began, or belongs to another user's
	// history. A version a retained call names is never pruned (ADR 0027).
	DefinitionMissing = "missing"
	// DefinitionNone: the row has no hash. It was logged before hashes
	// were, or it resolved no tool.
	DefinitionNone = "none"
)

// CallDefinition says which definition a call ran under. State is one of
// DefinitionAvailable, DefinitionMissing, and DefinitionNone, and decides
// which other fields the response carries: everything but State and
// DefinitionHash belongs to an available version, and a missing one names
// the row's hash alone.
type CallDefinition struct {
	// State is what the row's hash resolved to, from the three constants
	// above. Always present.
	State string `json:"state"`
	// Class is the class the version's definition had when it was stored
	// (GLOSSARY: Tool class): the same tool may be read under one version
	// and destructive under another. Available only.
	Class string `json:"class,omitempty"`
	// Name is the version's tool name, kept for display. It is the exact
	// name the definition was stored under, not the one the agent wrote,
	// which the call log clips. Available only.
	Name string `json:"name,omitempty"`
	// FirstSeen is when the version was first stored, and LastSeen when it
	// was last seen in the catalog, in UTC. Available only. A zero time is
	// left out, as omit would leave a zero time in: omitzero drops it.
	FirstSeen time.Time `json:"first_seen,omitzero"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
	// RetiredAt is when the version stopped being the catalog's current
	// definition, in UTC; absent while it is current. Available only.
	RetiredAt *time.Time `json:"retired_at,omitempty"`
	// Text is the definition's exact stored bytes, as a JSON string, never
	// raw JSON. Available only.
	Text string `json:"text,omitempty"`
	// DefinitionHash is the hash the row names, as lowercase hex. Missing
	// only: an available one is the row's own definition_hash.
	DefinitionHash string `json:"definition_hash,omitempty"`
}

// calls serves GET /admin/calls?connector=&token=&tool=&class=&chain=&since=&errors=&repeats=&limit=.
// connector, token, tool, and class may repeat; since is an RFC 3339 time.
func (a api) calls(w http.ResponseWriter, r *http.Request) {
	q, msg := parseCallsQuery(r.URL.Query())

	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)

		return
	}

	rows, err := a.Store.ListCalls(r.Context(), store.CallFilter{
		UserID:     a.UserID,
		Connectors: q.Connectors,
		Tokens:     q.Tokens,
		Tools:      q.Tools,
		Classes:    q.Classes,
		Chain:      q.Chain,
		Since:      q.Since,
		ErrorsOnly: q.ErrorsOnly,
		Repeats:    q.Repeats,
		Limit:      q.Limit,
	})

	if err != nil {
		a.Logger.Error().Err(err).Msg("admin calls")
		http.Error(w, msgCallsUnavailable, http.StatusInternalServerError)

		return
	}

	var retention time.Duration

	if a.CallRetention != nil {
		retention = a.CallRetention()
	}

	res := Calls{Retention: retention.String(), Calls: make([]Call, 0, len(rows))}

	for _, c := range rows {
		res.Calls = append(res.Calls, callRow(c))
	}

	writeJSON(w, res)
}

// callRow is a stored call as the call log routes render it.
func callRow(c store.Call) Call {
	call := Call{
		ID:              c.ID,
		StartedAt:       c.StartedAt.UTC(),
		Client:          c.Client,
		TokenName:       c.TokenName,
		Connector:       c.Connector,
		Tool:            c.Tool,
		Result:          c.Result,
		ResultBytes:     c.ResultBytes,
		Kind:            c.ErrorKind,
		Case:            c.ErrorCase,
		Error:           c.ErrorText,
		Class:           c.Class,
		DefinitionHash:  hex.EncodeToString(c.DefinitionHash),
		Profile:         c.Profile,
		TokenInstance:   c.TokenInstance,
		Door:            c.Door,
		Chain:           c.Chain,
		Approval:        c.Approval,
		ApprovalCreated: c.ApprovalCreated,
		ArgsBytes:       c.ArgsBytes,
		ArgsFP:          hex.EncodeToString(c.ArgsFP),
		ResultFP:        hex.EncodeToString(c.ResultFP),
	}

	if c.Duration != nil {
		ms := c.Duration.Milliseconds()
		call.DurationMS = &ms
	}

	// A round or a count of 0 is left out, as an unknown one is: neither
	// carries a marker. The size of the arguments is not, since the pointer
	// says whether the daemon has a value: a 0 means the call sent none.
	if c.Round != nil {
		call.Round = *c.Round
	}

	call.Repeats = c.Repeats

	return call
}

// callDetail serves GET /admin/calls/{id}: the call, as the list renders a
// row, with the rounds of its chain, oldest first. An id the user has no
// call under is 404, whether it is another user's or none at all.
func (a api) callDetail(w http.ResponseWriter, r *http.Request) {
	// Keep decrypted payloads out of HTTP caches, including private ones.
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")

	c, err := a.Store.GetCall(r.Context(), a.UserID, id)

	if errors.Is(err, store.ErrNotFound) {
		// %.64q bounds the echoed id.
		http.Error(w, fmt.Sprintf("no call %.64q in the call log: it was pruned, or never existed", id), http.StatusNotFound)

		return
	}

	if err != nil {
		a.Logger.Error().Err(err).Str("call_id", id).Msg("admin call detail")
		http.Error(w, msgCallsUnavailable, http.StatusInternalServerError)

		return
	}

	res := CallDetail{Call: callRow(c)}

	// A call logged before chains has no rounds to list but itself.
	res.Rounds = []Call{res.Call}

	if c.Chain != "" {
		rows, err := a.Store.ListCalls(r.Context(), store.CallFilter{
			UserID: a.UserID,
			Chain:  c.Chain,
			Limit:  allRounds,
		})

		if err != nil {
			a.Logger.Error().Err(err).Str("call_id", id).Msg("admin call detail")
			http.Error(w, msgCallsUnavailable, http.StatusInternalServerError)

			return
		}

		// The listing is newest first; a chain reads oldest first. The count
		// of matching requests belongs to the listing that made it, so the
		// one this listing counts is dropped.
		res.Rounds = make([]Call, 0, len(rows))

		for i := len(rows) - 1; i >= 0; i-- {
			rows[i].Repeats = 0
			res.Rounds = append(res.Rounds, callRow(rows[i]))
		}
	}

	// What the row's hash resolves to (ADR 0027): the definition the call
	// ran under, that no version of the user's holds it, or none to
	// resolve. A store error here is the route's 500: half an answer could
	// read "missing" for a definition the store merely failed to read.
	definition, err := a.callDefinition(r.Context(), c)

	if err != nil {
		a.Logger.Error().Err(err).Str("call_id", id).Msg("admin call detail")
		http.Error(w, msgCallsUnavailable, http.StatusInternalServerError)

		return
	}

	res.Definition = definition

	// Only the requested row carries its capture (ADR 0026): the rounds, as
	// the listing, stay metadata-only. The cut flags are the row's, kept
	// even after its payloads were pruned.
	res.ArgsCut, res.ResultCut = c.ArgsCut, c.ResultCut

	switch {
	case !c.Captured:
		res.Capture = CaptureOff
	case c.ArgsSealed == nil && c.ResultSealed == nil:
		// Captured outlives the payloads: a captured row with both clear
		// has had them pruned.
		res.Capture = CaptureExpired
	default:
		res.Capture = CaptureOn

		payload, ok := a.openPayload(w, id, c)

		if !ok {
			return
		}

		res.Payload = payload
	}

	writeJSON(w, res)
}

// callDefinition resolves the definition a call ran under: the version of
// the user's that its hash holds, looked up by user, connector, and hash
// and never by the row's tool, which the call log clipped for display. A
// row with no hash resolves to none, and a hash no version of the user's
// holds — one replaced before the history began, or another user's — to
// missing, where the row's own hash is all the response says of it (ADR
// 0027). A version a retained call names is never pruned, so a prune is
// never why. A store error is the caller's to answer.
func (a api) callDefinition(ctx context.Context, c store.Call) (CallDefinition, error) {
	if len(c.DefinitionHash) == 0 {
		return CallDefinition{State: DefinitionNone}, nil
	}

	v, err := a.Store.GetToolVersion(ctx, a.UserID, c.Connector, c.DefinitionHash)

	if errors.Is(err, store.ErrNotFound) {
		return CallDefinition{State: DefinitionMissing, DefinitionHash: hex.EncodeToString(c.DefinitionHash)}, nil
	}

	if err != nil {
		return CallDefinition{}, err
	}

	def := CallDefinition{
		State:     DefinitionAvailable,
		Class:     string(v.Class),
		Name:      v.Name,
		FirstSeen: v.FirstSeen.UTC(),
		LastSeen:  v.LastSeen.UTC(),
		Text:      string(v.Definition),
	}

	if v.RetiredAt != nil {
		retired := v.RetiredAt.UTC()
		def.RetiredAt = &retired
	}

	return def, nil
}

// PayloadOpenReason says why a captured call's payload failed to open. The
// set is closed on purpose: the daemon log carries a reason where it must
// not carry an error's text, since an opener could fill that with anything,
// a payload included (ADR 0026). A string type cannot keep an opener to
// the set, so payloadOpenReason does: the log carries a Reason only when
// it equals one of the constants here, and PayloadOpenFailed for any other
// value an opener wrote. Callers match on the value, never on error text.
type PayloadOpenReason string

const (
	// PayloadOpenTampered means the blob failed to authenticate. It was
	// altered or truncated, or it was sealed under another master key.
	PayloadOpenTampered PayloadOpenReason = "tampered"
	// PayloadOpenUnknownFormat means the blob's version byte is one this
	// build can't open.
	PayloadOpenUnknownFormat PayloadOpenReason = "unknown_format"
	// PayloadOpenFailed means any other failure. It is also what an error
	// that is not a *PayloadOpenError, or one whose Reason is empty or not
	// one of this set, is logged with, so the log's reason is always from
	// this set, whatever the opener wrote.
	PayloadOpenFailed PayloadOpenReason = "open_failed"
)

// PayloadOpenError is an error from Options.OpenPayloads that names its
// reason. Reason is the opener's word for why: the daemon log carries it
// only when it is one of the constants above, and carries
// PayloadOpenFailed for anything else it says. Err is the cause, which
// errors.Is and errors.As reach through Unwrap; its text is the opener's,
// and is never logged (ADR 0026).
type PayloadOpenError struct {
	Reason PayloadOpenReason
	Err    error
}

// Error is technical text for a caller that handles the failure: the
// reason, then the cause's text when there is a cause. The daemon log
// never carries it, only the reason payloadOpenReason picked from the set.
func (e *PayloadOpenError) Error() string {
	if e.Err == nil {
		return "open call payloads: " + string(e.Reason)
	}

	return "open call payloads: " + string(e.Reason) + ": " + e.Err.Error()
}

// Unwrap is the cause.
func (e *PayloadOpenError) Unwrap() error { return e.Err }

// payloadOpenReason is all the daemon log may carry of err, a failed
// Options.OpenPayloads: the member of the closed set that the Reason of
// the *PayloadOpenError in err's chain equals, and PayloadOpenFailed for
// anything else — a Reason the opener filled with its own words, none at
// all, a nil *PayloadOpenError, or an error of another kind. This package,
// not the opener, decides what the log carries, so the reason is always
// from the closed set (ADR 0026). The switch lists every constant, so the
// set cannot grow without this mapping growing with it.
func payloadOpenReason(err error) PayloadOpenReason {
	poe := (*PayloadOpenError)(nil)

	// A typed nil, as an opener can return it, names no reason.
	if errors.As(err, &poe) && poe != nil {
		switch poe.Reason {
		case PayloadOpenTampered:
			return PayloadOpenTampered
		case PayloadOpenUnknownFormat:
			return PayloadOpenUnknownFormat
		case PayloadOpenFailed:
			return PayloadOpenFailed
		default:
			return PayloadOpenFailed
		}
	}

	return PayloadOpenFailed
}

// openPayload opens a captured call's payloads for its detail. It returns
// false after answering 500, when no opener is wired or one failed: neither
// the error's text, which could quote what the agent sent, nor a payload
// goes to the client or to the daemon log, which gets the call's id and,
// when the opener failed, a PayloadOpenReason this package picked from the
// closed set, one of the constants above whatever the opener wrote in its
// error (ADR 0026). A field of the payload is left out when the call
// stored none of it.
func (a api) openPayload(w http.ResponseWriter, id string, c store.Call) (*Payload, bool) {
	if a.OpenPayloads == nil {
		a.Logger.Error().Str("call_id", id).Msg("captured call, but no opener is wired")
		http.Error(w, msgPayloadsUnavailable, http.StatusInternalServerError)

		return nil, false
	}

	arguments, result, err := a.OpenPayloads(c)

	if err != nil {
		// The reason alone, never .Err(err): an owner told to see the
		// daemon log finds there why the payload failed to open.
		a.Logger.Error().Str("call_id", id).Str("reason", string(payloadOpenReason(err))).Msg("open call payloads failed")
		http.Error(w, msgPayloadsUnavailable, http.StatusInternalServerError)

		return nil, false
	}

	p := &Payload{}

	if len(arguments) > 0 {
		p.Arguments = string(arguments)
	}

	if len(result) > 0 {
		p.Result = string(result)
	}

	return p, true
}

// parseCallsQuery reads GET /admin/calls's query; msg says what is wrong
// with it, or is empty.
func parseCallsQuery(v url.Values) (q CallsQuery, msg string) {
	q.Connectors = v["connector"]
	q.Tokens = v["token"]
	q.Tools = v["tool"]
	q.Classes = v["class"]
	q.Chain = v.Get("chain")
	q.Limit = DefaultCallsLimit

	for _, tool := range q.Tools {
		if !strings.Contains(tool, ".") {
			return q, "tool must be a qualified name, <connector>.<tool>"
		}
	}

	for _, class := range q.Classes {
		if !isClass(class) {
			return q, "class must be read, write, or destructive"
		}
	}

	if q.Since, msg = parseSince(v); msg != "" {
		return q, msg
	}

	if s := v.Get("errors"); s != "" {
		b, err := strconv.ParseBool(s)

		if err != nil {
			return q, "errors must be true or false"
		}

		q.ErrorsOnly = b
	}

	if s := v.Get("repeats"); s != "" {
		b, err := strconv.ParseBool(s)

		if err != nil {
			return q, "repeats must be true or false"
		}

		q.Repeats = b
	}

	if q.Limit, msg = parseLimit(v); msg != "" {
		return q, msg
	}

	return q, ""
}

// parseSince reads an RFC 3339 time from a query; zero when it names none.
// msg says what is wrong with it, or is empty.
func parseSince(v url.Values) (time.Time, string) {
	if s := v.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)

		if err != nil {
			return time.Time{}, "since must be an RFC 3339 time"
		}

		return t, ""
	}

	return time.Time{}, ""
}

// parseLimit reads a limit from a query: 1 to MaxCallsLimit, or
// DefaultCallsLimit when it names none. msg says what is wrong with it, or
// is empty.
func parseLimit(v url.Values) (int, string) {
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)

		if err != nil || n < 1 || n > MaxCallsLimit {
			return 0, "limit must be a whole number from 1 to " + strconv.Itoa(MaxCallsLimit)
		}

		return n, ""
	}

	return DefaultCallsLimit, ""
}

// isClass reports whether s is a tool class (GLOSSARY: Tool class).
func isClass(s string) bool {
	switch config.ToolClass(s) {
	case config.ClassRead, config.ClassWrite, config.ClassDestructive:
		return true
	}

	return false
}

// Calls calls GET /admin/calls: the calls matching q, newest first, and
// the call log's retention.
func (c *Client) Calls(ctx context.Context, q CallsQuery) (Calls, error) {
	v := url.Values{}

	for _, name := range q.Connectors {
		v.Add("connector", name)
	}

	for _, name := range q.Tokens {
		v.Add("token", name)
	}

	for _, name := range q.Tools {
		v.Add("tool", name)
	}

	for _, name := range q.Classes {
		v.Add("class", name)
	}

	if q.Chain != "" {
		v.Set("chain", q.Chain)
	}

	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}

	if q.ErrorsOnly {
		v.Set("errors", "true")
	}

	if q.Repeats {
		v.Set("repeats", "true")
	}

	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}

	path := pathCalls

	if len(v) > 0 {
		path += "?" + v.Encode()
	}

	var res Calls
	err := c.do(ctx, http.MethodGet, path, nil, &res)

	return res, err
}

// ErrNoCall means the call log has no call with the id for the user: it
// never existed, was pruned, or is not theirs to read.
var ErrNoCall = errors.New("no such call")

// noCall is the daemon's 404 of GET /admin/calls/{id} as Client returns it:
// ErrNoCall to errors.Is, and the *APIError it is to errors.As, keeping the
// daemon's sentence as its text.
type noCall struct{ err error } // the *APIError

func (e *noCall) Error() string { return e.err.Error() }

func (e *noCall) Is(target error) bool { return target == ErrNoCall }

func (e *noCall) Unwrap() error { return e.err }

// CallDetail calls GET /admin/calls/{id}: the call and the rounds of its
// chain. An id the daemon answers 404 is an error that errors.Is sees as
// ErrNoCall, as the daemon's message says.
func (c *Client) CallDetail(ctx context.Context, id string) (CallDetail, error) {
	var res CallDetail
	err := c.do(ctx, http.MethodGet, pathCalls+"/"+url.PathEscape(id), nil, &res)

	if ae := (*APIError)(nil); errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return CallDetail{}, &noCall{err}
	}

	return res, err
}

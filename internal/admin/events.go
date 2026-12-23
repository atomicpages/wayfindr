package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// msgEventsUnavailable is what GET /admin/events answers when the store
// fails: the reason goes to the daemon log.
const msgEventsUnavailable = "event log unavailable; see the daemon log"

// EventsQuery selects the events GET /admin/events lists. Every filter that
// is set applies, together with the others.
type EventsQuery struct {
	// Connectors keeps only events about these connectors; empty keeps all.
	Connectors []string
	// Kinds keeps only events of these kinds (GLOSSARY: Event log); empty
	// keeps all.
	Kinds []string
	// Since keeps only events that happened at or after it; zero keeps all.
	Since time.Time
	// Limit is the most events listed, newest first: 1 to MaxCallsLimit,
	// or 0 for DefaultCallsLimit.
	Limit int
}

// Events is the body of GET /admin/events.
type Events struct {
	// Retention is events.retention as a Go duration, such as
	// "2160h0m0s". "0s" means the event log is off: nothing is recorded.
	Retention string `json:"retention"`
	// Events are the matching events, newest first. Always an array.
	Events []Event `json:"events"`
}

// Event is one row of the event log (GLOSSARY: Event log): what changed
// around the calls. It carries names, ids, hashes, classes, and timestamps,
// and never a secret value, a token value, or an argument (ADR 0027).
type Event struct {
	// ID is the event's id in the log, a UUIDv7 the store minted. Always
	// present.
	ID string `json:"id"`
	// At is when the change happened, in UTC.
	At time.Time `json:"at"`
	// Kind says what changed, from the event log's closed set of kinds
	// (store.EventKind). It is typed, as a call's Result is, so that
	// whatever renders an event can switch on it exhaustively, and a new
	// kind fails to compile there rather than arriving unnamed.
	Kind store.EventKind `json:"kind"`
	// Connector is the connector the change is about; empty for a change
	// that is no connector's.
	Connector string `json:"connector"`
	// Subject is the tool, connector, token or grant, secret, or approval
	// id, as the kind says.
	Subject string `json:"subject"`
	// DefinitionHash identifies the definition the event is about, and
	// PreviousDefinitionHash the one a change replaced, each the SHA-256
	// of the stored definition as lowercase hex. Absent when the kind has
	// neither to name.
	DefinitionHash         string `json:"definition_hash,omitempty"`
	PreviousDefinitionHash string `json:"previous_definition_hash,omitempty"`
	// Detail is what the kind has to say beyond its columns: the stored
	// JSON object, passed through as it was stored. Absent when the row
	// has none.
	Detail json.RawMessage `json:"detail,omitempty"`
}

// events serves GET /admin/events?connector=&kind=&since=&limit=. connector
// and kind may repeat; since is an RFC 3339 time.
func (a api) events(w http.ResponseWriter, r *http.Request) {
	q, msg := parseEventsQuery(r.URL.Query())

	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)

		return
	}

	// parseEventsQuery has checked every kind against the set, so the
	// conversion cannot make one up.
	var kinds []store.EventKind

	for _, kind := range q.Kinds {
		kinds = append(kinds, store.EventKind(kind))
	}

	rows, err := a.Store.ListEvents(r.Context(), store.EventFilter{
		UserID:     a.UserID,
		Connectors: q.Connectors,
		Kinds:      kinds,
		Since:      q.Since,
		Limit:      q.Limit,
	})

	if err != nil {
		a.Logger.Error().Err(err).Msg("admin events")
		http.Error(w, msgEventsUnavailable, http.StatusInternalServerError)

		return
	}

	var retention time.Duration

	if a.EventRetention != nil {
		retention = a.EventRetention()
	}

	res := Events{Retention: retention.String(), Events: make([]Event, 0, len(rows))}

	for _, e := range rows {
		res.Events = append(res.Events, eventRow(e))
	}

	writeJSON(w, res)
}

// eventRow is a stored event as the event log route renders it. The detail
// is the stored text as it is: a row the store accepted is a JSON object
// already, and decoding and re-encoding it could only reorder what the
// writer wrote.
func eventRow(e store.Event) Event {
	return Event{
		ID:                     e.ID,
		At:                     e.At.UTC(),
		Kind:                   e.Kind,
		Connector:              e.Connector,
		Subject:                e.Subject,
		DefinitionHash:         hex.EncodeToString(e.DefinitionHash),
		PreviousDefinitionHash: hex.EncodeToString(e.PreviousDefinitionHash),
		Detail:                 rawDetail(e.Detail),
	}
}

// rawDetail passes a stored event detail through as raw JSON; nil when the
// row has none.
func rawDetail(detail string) json.RawMessage {
	if detail == "" {
		return nil
	}

	return json.RawMessage(detail)
}

// parseEventsQuery reads GET /admin/events's query; msg says what is wrong
// with it, or is empty.
func parseEventsQuery(v url.Values) (q EventsQuery, msg string) {
	q.Connectors = v["connector"]
	q.Kinds = v["kind"]

	for _, kind := range q.Kinds {
		if !store.EventKind(kind).Valid() {
			return q, "kind must be a known event kind"
		}
	}

	if q.Since, msg = parseSince(v); msg != "" {
		return q, msg
	}

	if q.Limit, msg = parseLimit(v); msg != "" {
		return q, msg
	}

	return q, ""
}

// Events calls GET /admin/events: the events matching q, newest first, and
// the event log's retention.
func (c *Client) Events(ctx context.Context, q EventsQuery) (Events, error) {
	v := url.Values{}

	for _, name := range q.Connectors {
		v.Add("connector", name)
	}

	for _, kind := range q.Kinds {
		v.Add("kind", kind)
	}

	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}

	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}

	path := pathEvents

	if len(v) > 0 {
		path += "?" + v.Encode()
	}

	var res Events
	err := c.do(ctx, http.MethodGet, path, nil, &res)

	return res, err
}

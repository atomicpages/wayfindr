package webui

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/store"
)

const (
	// eventsLimit is how many events the events page lists: the calls
	// page's own limit, since the two pages read the one audit trail
	// (ADR 0027).
	eventsLimit = 100
	// eventsPath is the Events page.
	eventsPath = "/ui/events"
)

// The detail of each kind of event, as the daemon builds it (ADR 0027).
// The console may not import the daemon (design §2), so it reads the
// stored JSON through its own structs; and Postgres keeps a JSON object's
// keys in its own order, so a detail is decoded, never matched by text.

// classDetail is the detail of a tool's addition or removal: the class of
// the definition the event names.
type classDetail struct {
	Class string `json:"class"`
}

// changeDetail is the detail of a tool's change: the new definition's
// class, the one it replaced, and the fields that differed, the store's
// Change constants in the diff's order.
type changeDetail struct {
	Class         string   `json:"class"`
	PreviousClass string   `json:"previous_class"`
	Changed       []string `json:"changed"`
}

// connectorDetail is the detail of a connector's change: whether the
// connector's url changed, which re-binds its tokens.
type connectorDetail struct {
	URLChanged bool `json:"url_changed"`
}

// tokenDetail is the detail of a token event: which of the three kinds the
// client token or OAuth grant is, the connectors it allows, and when it
// was created, which tells a name used again apart from its last holder.
type tokenDetail struct {
	Kind       string   `json:"kind"`
	Connectors []string `json:"connectors"`
	Created    string   `json:"created"`
}

// credentialDetail is the detail of a credential event: the kind of grant
// the credential came from. A revoke of a stored credential carries none.
type credentialDetail struct {
	Grant string `json:"grant"`
}

// approvalDetail is the detail of an approval event: what joins the
// owner's answer to the calls its entry held. Never the arguments.
type approvalDetail struct {
	Created             string `json:"created"`
	Tool                string `json:"tool"`
	ClientToken         string `json:"client_token"`
	ArgumentFingerprint string `json:"argument_fingerprint"`
}

// decodeDetail decodes an event's detail into d. A row the store accepted
// carries the JSON object its kind builds; anything else — a detail the
// kind has none of, or one this console cannot read — leaves d zero, and
// the words it would have said are left unsaid rather than shown wrong.
func decodeDetail(raw json.RawMessage, d any) {
	if len(raw) == 0 {
		return
	}

	_ = json.Unmarshal(raw, d)
}

// classOf is a tool event's detail: the class of the definition the event
// names.
func classOf(raw json.RawMessage) string {
	var d classDetail
	decodeDetail(raw, &d)

	return d.Class
}

// toolChangeOf is a tool change's detail.
func toolChangeOf(raw json.RawMessage) changeDetail {
	var d changeDetail
	decodeDetail(raw, &d)

	return d
}

// connectorChangeOf is a connector change's detail.
func connectorChangeOf(raw json.RawMessage) connectorDetail {
	var d connectorDetail
	decodeDetail(raw, &d)

	return d
}

// tokenOf is a token event's detail.
func tokenOf(raw json.RawMessage) tokenDetail {
	var d tokenDetail
	decodeDetail(raw, &d)

	return d
}

// approvalOf is an approval event's detail.
func approvalOf(raw json.RawMessage) approvalDetail {
	var d approvalDetail
	decodeDetail(raw, &d)

	return d
}

// eventsView is the events page's data.
type eventsView struct {
	Rows       []eventRow
	Off        bool
	Retention  string
	Connectors []string
	// Connector and Kind are the filters the form chose, and what the
	// empty state tells apart.
	Connector string
	Kind      string
	// Kinds are the kind filter's choices, "any" first.
	Kinds []kindOption
}

// kindOption is one choice of the kind filter: the kind as the admin API
// spells it, and it in words as the rows say it.
type kindOption struct {
	Kind   string
	Label  string
	Chosen bool
}

// eventRow is one event as the events page lists it (GLOSSARY: Event).
// The connector, the subject, the class, and the detail are names someone
// else wrote, so each passes through redact.Visible before the template
// escapes it: the template escapes markup, but not a character that would
// reorder the text or that the owner could not see.
type eventRow struct {
	// When is when the change happened, as the calls page words its
	// times.
	When string
	// Change is what the kind is called in words.
	Change string
	Logo   logo
	// Connector is the connector the change is about; empty for a change
	// that is no connector's. Subject is the tool, connector, token or
	// grant, secret, or approval id, as the kind names it.
	Connector string
	Subject   string
	// Class is a tool's class, shown as the class badges do; empty for
	// the other kinds.
	Class string
	// Detail is what the kind says beyond its columns, in words; empty
	// when the kind's detail is empty.
	Detail string
	// Hash is the definition hash a tool event names, and PreviousHash
	// the one a change replaced, each as its first 12 hex characters,
	// with the whole hash in HashFull and PreviousFull for the title.
	Hash, HashFull             string
	PreviousHash, PreviousFull string
	// Fingerprint is the argument fingerprint an approval event repeats
	// (GLOSSARY: Fingerprint), shown as a hash is: its first 12 hex
	// characters, with the whole value in FingerprintFull for the title.
	// Empty for the other kinds.
	Fingerprint, FingerprintFull string
}

// events serves GET /ui/events?connector=&kind=: the event log (ADR 0027),
// newest first, with the retention beside it.
func (c *console) events(w http.ResponseWriter, r *http.Request, s sess) {
	v, st, err := c.base(r, s, "events", "Events")

	if err != nil {
		c.failErr(w, r, s, err)

		return
	}

	q := r.URL.Query()
	body := eventsView{Connector: q.Get("connector"), Kind: q.Get("kind")}

	for _, cn := range st.Connectors {
		body.Connectors = append(body.Connectors, cn.Name)
	}

	body.Kinds = kindOptions(body.Kind, c.Now())
	eq := admin.EventsQuery{Limit: eventsLimit}

	if body.Connector != "" {
		eq.Connectors = []string{body.Connector}
	}

	if body.Kind != "" {
		eq.Kinds = []string{body.Kind}
	}

	list, err := c.Admin.Events(r.Context(), eq)

	if err != nil {
		c.failErr(w, r, s, err)

		return
	}

	retention, _ := time.ParseDuration(list.Retention)
	body.Off = retention == 0
	body.Retention = days(retention)
	body.Rows = c.eventRows(c.Now(), list.Events)

	v.Body = body
	c.render(w, http.StatusOK, "events", v)
}

// kindOptions is the kind filter's choices: "any" first, then every kind,
// each labelled with the words its events use, and the chosen one marked.
func kindOptions(chosen string, now time.Time) []kindOption {
	options := []kindOption{{Label: "Any kind", Chosen: chosen == ""}}

	for _, k := range store.EventKinds() {
		label, _, _, _ := eventWords(now, admin.Event{Kind: k})
		options = append(options, kindOption{Kind: string(k), Label: label, Chosen: chosen == string(k)})
	}

	return options
}

// eventRows words events for the table, relative to now.
func (c *console) eventRows(now time.Time, events []admin.Event) []eventRow {
	rows := make([]eventRow, 0, len(events))

	for _, e := range events {
		rows = append(rows, c.eventRow(now, e))
	}

	return rows
}

// eventRow words one event for the table, relative to now. The connector,
// the subject, the class, and the detail pass through redact.Visible, as
// the approvals page's client and tool do (approvalRows): each is a name
// someone else wrote, such as a tool an upstream published, which the
// store keeps unclipped. The detail is made visible whole, which covers
// every name its words hold, an approval's tool and a token's connectors
// among them. The logo's letter is the connector's first character, so
// it is read from the name made visible too.
func (c *console) eventRow(now time.Time, e admin.Event) eventRow {
	change, class, detail, fingerprint := eventWords(now, e)
	hash, hashFull := shortHash(e.DefinitionHash)
	previous, previousFull := shortHash(e.PreviousDefinitionHash)
	fingerprint, fingerprintFull := shortHash(fingerprint)
	connector := redact.Visible(e.Connector)

	return eventRow{
		When:            clock(now, e.At),
		Change:          change,
		Logo:            c.brands.logo(connector),
		Connector:       connector,
		Subject:         redact.Visible(e.Subject),
		Class:           redact.Visible(class),
		Detail:          redact.Visible(detail),
		Hash:            hash,
		HashFull:        hashFull,
		PreviousHash:    previous,
		PreviousFull:    previousFull,
		Fingerprint:     fingerprint,
		FingerprintFull: fingerprintFull,
	}
}

// eventWords is what an event says in words: what its kind is called
// (change), the class a tool event shows beside it (class), what its
// detail holds (detail), read against now, and the argument fingerprint
// an approval event repeats (fingerprint), as the daemon sent it. The
// page shows the fingerprint apart from the words, as it shows a
// definition hash (eventRow.Fingerprint). One exhaustive switch on the
// kind builds them together, so a kind added to the set fails to compile
// here rather than rendering wrongly (GLOSSARY: Event); the kind filter's
// labels are the same words, read off a bare event of the kind.
func eventWords(now time.Time, e admin.Event) (change, class, detail, fingerprint string) {
	switch e.Kind {
	case store.EventToolAdded:
		return "tool added", classOf(e.Detail), "", ""
	case store.EventToolChanged:
		d := toolChangeOf(e.Detail)

		return "tool changed", d.Class, strings.Join(slices.DeleteFunc(
			[]string{wasClass(d.PreviousClass), changedFields(d.Changed)},
			func(s string) bool { return s == "" },
		), " · "), ""
	case store.EventToolRemoved:
		return "tool removed", classOf(e.Detail), "", ""
	case store.EventConnectorAdded:
		return "connector added", "", "", ""
	case store.EventConnectorRemoved:
		return "connector removed", "", "", ""
	case store.EventConnectorChanged:
		return "connector changed", "", urlWords(connectorChangeOf(e.Detail)), ""
	case store.EventTokenCreated:
		return "token created", "", tokenWords(now, tokenOf(e.Detail)), ""
	case store.EventTokenRevoked:
		return "token revoked", "", tokenWords(now, tokenOf(e.Detail)), ""
	case store.EventSecretSet:
		return "secret set", "", "", ""
	case store.EventSecretDeleted:
		return "secret deleted", "", "", ""
	case store.EventCredentialStored:
		return "credential stored", "", grantWords(e.Detail), ""
	case store.EventCredentialRevoked:
		return "credential revoked", "", grantWords(e.Detail), ""
	case store.EventApprovalGranted:
		words, fingerprint := approvalWords(approvalOf(e.Detail))

		return "approval granted", "", words, fingerprint
	case store.EventApprovalDenied:
		words, fingerprint := approvalWords(approvalOf(e.Detail))

		return "approval denied", "", words, fingerprint
	}

	return string(e.Kind), "", "", "" // not reached: the set is closed
}

// shortHash is a definition hash or an argument fingerprint as the page
// shows it, as `wayfindr events` shows both: its first 12 hex characters,
// with the whole value for a title. A value that is shorter — none should
// be — shows whole.
func shortHash(hash string) (short, full string) {
	if len(hash) <= 12 {
		return hash, hash
	}

	return hash[:12], hash
}

// wasClass words the class a change replaced: "was read". Empty when the
// detail named none.
func wasClass(class string) string {
	if class == "" {
		return ""
	}

	return "was " + class
}

// changedFields words the fields a change differed in: "title,
// input_schema changed". Empty when the change differed in none of the
// named fields, where the hashes alone say it.
func changedFields(changed []string) string {
	if len(changed) == 0 {
		return ""
	}

	return strings.Join(changed, ", ") + " changed"
}

// urlWords says whether a connector's change changed its url.
func urlWords(d connectorDetail) string {
	if d.URLChanged {
		return "the url changed"
	}

	return "the url did not change"
}

// tokenWords is a token event's detail in words: which of the three kinds
// the client token or OAuth grant is, the connectors it allows, and when
// it was created.
func tokenWords(now time.Time, d tokenDetail) string {
	return strings.Join(slices.DeleteFunc([]string{
		tokenKind(d.Kind), connectorsWords(d.Connectors), createdWords(now, d.Created),
	}, func(s string) bool { return s == "" }), " · ")
}

// tokenKind words what a token detail says the token is: the three words
// of ADR 0027, as the glossary spells them; anything else as it was
// stored.
func tokenKind(kind string) string {
	switch kind {
	case "scoped":
		return "scoped client token"
	case "remote":
		return "remote client token"
	case "grant":
		return "OAuth grant"
	}

	return kind
}

// connectorsWords lists the connectors a token allows: "github, linear";
// "no connectors" when it allows none.
func connectorsWords(connectors []string) string {
	if len(connectors) == 0 {
		return "no connectors"
	}

	return strings.Join(connectors, ", ")
}

// createdWords words an instant a detail carries, in now's zone:
// "created Nov 12, 2026, 09:00:00 UTC". Empty when it is absent or not an
// instant, where nothing reads better than a wrong date.
func createdWords(now time.Time, created string) string {
	t, err := time.Parse(time.RFC3339Nano, created)

	if err != nil {
		return ""
	}

	return "created " + stamp(now, t)
}

// grantWords is a credential event's detail in words: the kind of grant
// the credential came from, as the connector's [auth] table spells it.
// Empty when the detail is absent, as a revoke of a stored credential's
// is (ADR 0027).
func grantWords(raw json.RawMessage) string {
	var d credentialDetail
	decodeDetail(raw, &d)

	if d.Grant == "" {
		return ""
	}

	return d.Grant + " grant"
}

// approvalWords is an approval event's detail: in words, the tool the
// approval held and the client token instance its call came with; and
// apart from them, the keyed fingerprint of the arguments, which reveals
// nothing (ADR 0027), as the daemon sent it. The page shows the
// fingerprint as it shows a definition hash, with the whole value in a
// title, so it does not go into the words.
func approvalWords(d approvalDetail) (words, fingerprint string) {
	words = strings.Join(slices.DeleteFunc([]string{d.Tool, d.ClientToken},
		func(s string) bool { return s == "" }), " · ")

	return words, d.ArgumentFingerprint
}

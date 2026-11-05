package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// MaxSecretBody bounds the body of PUT /admin/secrets/{name}: a secret is
// a token or a key, never a file.
const MaxSecretBody = 64 << 10

// SecretValue is the body of PUT /admin/secrets/{name}.
type SecretValue struct {
	Value string `json:"value"`
}

// SecretBodySize is the size of the body Client.PutSecret sends for value,
// which the daemon holds to MaxSecretBody. It is more than len(value): the
// {"value":"…"} wrapper adds 12 bytes, and JSON escaping grows a quote or
// a backslash to two bytes and a control character, `<`, `>`, or `&` to
// six. The CLI compares it with MaxSecretBody to refuse a value the daemon
// would answer 413 before sending it.
func SecretBodySize(value string) int {
	// A SecretValue always marshals.
	b, _ := json.Marshal(SecretValue{Value: value})
	return len(b)
}

// SecretSet is the response to PUT /admin/secrets/{name}.
type SecretSet struct {
	// Name is the secret's name.
	Name string `json:"name"`
	// Retried are the connectors that were waiting on the secret
	// (upstream.Manager.SecretChanged), sorted by name, each in the state
	// its reconnect left it in. Always an array.
	Retried []Connector `json:"retried"`
}

// putSecret serves PUT /admin/secrets/{name}. It seals and stores the
// value, then has the manager reconnect every connector waiting on the
// secret, and reports how each came out. Once the value is stored the set
// has succeeded: it answers 200 even when a row's store reads fail.
// Connectors that already resolved an older value pick the new one up on
// their next connect (design §4). It never logs the value or the request
// body (design §9).
func (a api) putSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !config.ValidSecretName(name) {
		// %.64q bounds the echoed name.
		http.Error(w, fmt.Sprintf("secret name %.64q must match %s", name, config.SecretNameGrammar), http.StatusBadRequest)
		return
	}
	var body SecretValue
	if err := readJSON(w, r, MaxSecretBody, &body); err != nil {
		if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
			http.Error(w, "secret value is too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, `body must be {"value": "…"}`, http.StatusBadRequest)
		return
	}
	if body.Value == "" {
		http.Error(w, "secret value is empty", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if err := a.Store.PutSecret(ctx, a.UserID, name, a.Seal(name, []byte(body.Value))); err != nil {
		a.Logger.Error().Err(err).Str("secret", name).Msg("store secret")
		http.Error(w, "storing the secret failed; see the daemon log", http.StatusInternalServerError)
		return
	}
	a.Logger.Info().Str("secret", name).Msg("secret set")
	writeJSON(w, SecretSet{Name: name, Retried: a.rows(ctx, a.Upstreams.SecretChanged(ctx, name))})
}

// rows are the rows of statuses, in order, built as far as the store
// allows: the secret is stored by the time they are read, so a failed read
// is logged and its field left empty, never turned into a failed set.
func (a api) rows(ctx context.Context, statuses []upstream.ConnectorStatus) []Connector {
	rows := []Connector{}
	if len(statuses) == 0 {
		return rows
	}
	counts, err := a.Store.ToolCounts(ctx, a.UserID)
	if err != nil {
		a.Logger.Error().Err(err).Msg("read tool counts of retried connectors")
	}
	for _, cs := range statuses {
		c, err := a.connector(ctx, cs, counts)
		if err != nil {
			a.Logger.Error().Err(err).Str("connector", cs.Connector).Msg("read last sync of retried connector")
		}
		rows = append(rows, c)
	}
	return rows
}

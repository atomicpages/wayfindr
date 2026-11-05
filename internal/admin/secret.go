package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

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

// SecretSet is the response to PUT /admin/secrets/{name}.
type SecretSet struct {
	// Name is the secret's name.
	Name string `json:"name"`
	// Retried are the connectors that were waiting on the secret
	// (missing_value on "secret:<name>"), sorted by name, each in the state
	// its reconnect left it in. Always an array.
	Retried []Connector `json:"retried"`
}

// putSecret serves PUT /admin/secrets/{name}. It seals
// and stores the value, then reconnects every connector waiting on the
// secret and reports how each came out. Connectors that already resolved
// an older value pick the new one up on their next connect (design §4).
// It never logs the value or the request body (design §9).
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
	retried, err := a.retryWaiting(ctx, name)
	if err != nil {
		a.Logger.Error().Err(err).Str("secret", name).Msg("read retried connectors")
		http.Error(w, "the secret is set, but reading the connectors that waited on it failed; see the daemon log", http.StatusInternalServerError)
		return
	}
	writeJSON(w, SecretSet{Name: name, Retried: retried})
}

// retryWaiting reconnects, in parallel, the connectors waiting on secret
// name, and returns their rows once each connect has settled. The waiting
// connectors are found by upstream's status (missing_value on the secret's
// Ref), which the rows leave out.
func (a api) retryWaiting(ctx context.Context, name string) ([]Connector, error) {
	ref := string(config.RefSecret) + ":" + name
	var waiting []string
	for _, cs := range a.Upstreams.Status() {
		if cs.Kind == upstream.KindMissingValue && cs.Ref == ref {
			waiting = append(waiting, cs.Connector)
		}
	}
	var wg sync.WaitGroup
	for _, c := range waiting {
		wg.Go(func() {
			// The outcome is read back from Status below, which also holds
			// the advice for a connector that is still failing.
			if err := a.Upstreams.Retry(ctx, c); err != nil {
				a.Logger.Debug().Err(err).Str("connector", c).Msg("connector still failing after secret set")
			}
		})
	}
	wg.Wait()

	retried := []Connector{}
	if len(waiting) == 0 {
		return retried, nil
	}
	counts, err := a.Store.ToolCounts(ctx, a.UserID)
	if err != nil {
		return nil, err
	}
	for _, cs := range a.Upstreams.Status() {
		if !slices.Contains(waiting, cs.Connector) {
			continue
		}
		c, err := a.connector(ctx, cs, counts)
		if err != nil {
			return nil, err
		}
		retried = append(retried, c)
	}
	slices.SortFunc(retried, func(a, b Connector) int { return strings.Compare(a.Name, b.Name) })
	return retried, nil
}

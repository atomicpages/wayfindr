package admin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// retrier is upstreams that never expects a retry.
type retrier struct{ upstreams }

func (retrier) Retry(context.Context, string) error { return errors.New("unexpected retry") }

func TestSecretHandlerRejectsABadNameOrValueAndStoresNothing(t *testing.T) {
	for _, tt := range []struct {
		name, secret, body string
		wantCode           int
	}{
		{"name outside the grammar", "-tok", `{"value":"v"}`, http.StatusBadRequest},
		{"name with a slash", "a%2Fb", `{"value":"v"}`, http.StatusBadRequest},
		{"empty value", "tok", `{"value":""}`, http.StatusBadRequest},
		{"not JSON", "tok", `v`, http.StatusBadRequest},
		{"value over the limit", "tok", `{"value":"` + strings.Repeat("x", admin.MaxSecretBody) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, user := newStore(t)
			h := admin.NewSecretHandler(admin.SecretOptions{
				Upstreams: retrier{upstreams{{Connector: "linear", State: upstream.StateAuthError, Kind: upstream.KindMissingValue, Ref: "secret:tok"}}},
				Store:     st,
				UserID:    user,
				Seal:      func(_ string, v []byte) []byte { return v },
				AuthURL:   func(c string) string { return "http://127.0.0.1:7777/auth/" + c },
				Logger:    zerolog.Nop(),
			})
			mux := http.NewServeMux()
			mux.Handle("PUT /admin/secrets/{name}", h)
			rec := httptest.NewRecorder()

			mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/admin/secrets/"+tt.secret, strings.NewReader(tt.body)))

			if rec.Code != tt.wantCode {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantCode, rec.Body)
			}
			if _, err := st.GetSecret(t.Context(), user, "tok"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetSecret after a rejected set: %v, want not found", err)
			}
		})
	}
}

// Package httpd owns the daemon's HTTP listener, its route table, and the
// Host, Origin, and bearer guards in front of every route (design §7.7).
//
// The handlers behind the routes belong to other packages (gateway, auth,
// the admin API) and are injected through Handlers; httpd decides only who
// may reach them.
package httpd

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog"
)

// Handlers are the route handlers other packages provide. Each runs only
// after its route's guards pass, and can read its path values with
// r.PathValue. A nil handler answers 501 Not Implemented (still behind its
// guards), so the daemon can wire routes as their packages land.
type Handlers struct {
	// MCP serves POST, GET, and DELETE /mcp: the gateway.
	MCP http.Handler
	// AuthConfirm serves GET /auth/{connector}: the "Continue" page.
	AuthConfirm http.Handler
	// AuthStart serves POST /auth/{connector}: starts the flow. httpd
	// checks the same-origin Origin; the handler checks the form nonce.
	AuthStart http.Handler
	// OAuthCallback serves GET /oauth/callback: Broker.HandleCallback.
	OAuthCallback http.Handler
	// AdminStartAuth serves POST /admin/auth/{connector}.
	AdminStartAuth http.Handler
	// AdminFlow serves GET /admin/auth/flows/{id}.
	AdminFlow http.Handler
	// AdminRevoke serves DELETE /admin/credentials/{connector}.
	AdminRevoke http.Handler
	// AdminPutSecret serves PUT /admin/secrets/{name}.
	AdminPutSecret http.Handler
	// AdminStatus serves GET /admin/status.
	AdminStatus http.Handler
}

// Config is what NewHandler needs.
type Config struct {
	// Port is the port the daemon listens on. A Host header names a loopback
	// address only with this port. NewServer fills it from the listener.
	Port int
	// Token is the client token clients present as a bearer. Read it with
	// clienttoken.Read. It must not be empty.
	Token string
	// Version is reported by /healthz.
	Version string
	// Logger receives rejected-request events.
	Logger zerolog.Logger
	// Handlers are the injected route handlers.
	Handlers Handlers
}

// NewHandler returns the guarded route table.
func NewHandler(cfg Config) (http.Handler, error) {
	if cfg.Token == "" {
		return nil, errors.New("httpd: empty client token")
	}
	h := cfg.Handlers
	// The route table of design §7.7. Every route but the callback also
	// requires a loopback Host; that check wraps the whole mux below.
	loopback := guard{origin: true}
	bearer := guard{origin: true, bearer: true}
	routes := []struct {
		pattern string
		guard   guard
		handler http.Handler
	}{
		{"GET /healthz", loopback, healthz(cfg.Version)},
		{"POST /mcp", bearer, h.MCP},
		{"GET /mcp", bearer, h.MCP},
		{"DELETE /mcp", bearer, h.MCP},
		{"GET /auth/{connector}", loopback, h.AuthConfirm},
		{"POST /auth/{connector}", guard{origin: true, sameOrigin: true}, h.AuthStart},
		{"GET " + callbackPath, guard{}, h.OAuthCallback},
		{"POST /admin/auth/{connector}", bearer, h.AdminStartAuth},
		{"GET /admin/auth/flows/{id}", bearer, h.AdminFlow},
		{"DELETE /admin/credentials/{connector}", bearer, h.AdminRevoke},
		{"PUT /admin/secrets/{name}", bearer, h.AdminPutSecret},
		{"GET /admin/status", bearer, h.AdminStatus},
	}
	gs := guards{port: cfg.Port, tokenSum: sha256.Sum256([]byte(cfg.Token)), log: cfg.Logger}
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.Handle(rt.pattern, gs.wrap(rt.guard, orNotImplemented(rt.handler)))
	}
	return gs.host(mux), nil
}

func healthz(version string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Version string `json:"version"`
		}{version})
	})
}

func orNotImplemented(h http.Handler) http.Handler {
	if h != nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not implemented", http.StatusNotImplemented)
	})
}

package httpd

import (
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rs/zerolog"
)

// callbackPath is the only path served on a non-loopback Host: the
// authorization server redirects the browser there, possibly by another
// name for this machine (ADR 0007).
const callbackPath = "/oauth/callback"

// guards holds what every guard needs.
type guards struct {
	port int
	// tokenSum is the SHA-256 of the client token. Comparing digests keeps
	// the comparison constant-time in the token's length too.
	tokenSum [sha256.Size]byte
	log      zerolog.Logger
}

// host is the outermost guard. It runs before routing, so a foreign Host
// gets 404 for every path and method (never a 405 or a path-cleaning
// redirect), and a rebinding page learns nothing about which routes exist.
func (gs guards) host(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != callbackPath && !isLoopbackHostPort(r.Host, gs.port) {
			gs.reject(r, "host")
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// guard is the per-route part of design §7.7's guard column. The loopback
// Host check is not here: it runs before routing (see host).
type guard struct {
	// origin forbids a present, non-loopback Origin.
	origin bool
	// sameOrigin requires Origin to be exactly http://<Host>. A browser
	// always sends Origin on a form POST, so a missing one is refused.
	sameOrigin bool
	// bearer requires the client token.
	bearer bool
}

// wrap returns next behind the checks in g, run in table order.
func (gs guards) wrap(g guard, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.origin {
			if o, ok := r.Header["Origin"]; ok && (len(o) != 1 || !isLoopbackOrigin(o[0])) {
				gs.reject(r, "origin")
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		if g.sameOrigin {
			if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != "http://"+r.Host {
				gs.reject(r, "same_origin")
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		if g.bearer && !gs.validBearer(r) {
			gs.reject(r, "bearer")
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// validBearer reports whether r carries exactly one Authorization header
// that is "Bearer <client token>". The scheme is case-insensitive.
func (gs guards) validBearer(r *http.Request) bool {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], gs.tokenSum[:]) == 1
}

// isLoopbackOrigin reports whether origin is http(s) on a loopback name, on
// any port. A missing port is allowed: the scheme default is still loopback.
func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return isLoopbackName(u.Hostname())
}

// reject logs a refused request. Only the method, the path (never the query),
// and which guard refused it are logged; header values never are (design §9).
func (gs guards) reject(r *http.Request, guard string) {
	gs.log.Debug().Str("method", r.Method).Str("path", r.URL.Path).
		Str("guard", guard).Msg("request rejected")
}

// isLoopbackHostPort reports whether hostport is 127.0.0.1, localhost, or
// [::1] with exactly the given port.
func isLoopbackHostPort(hostport string, port int) bool {
	host, p, err := net.SplitHostPort(hostport)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	return isLoopbackName(host)
}

// isLoopbackName reports whether host is one of the three loopback names the
// design allows. It compares names, never resolving them: resolving is what
// DNS rebinding exploits.
func isLoopbackName(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

package upstream

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
)

// dialed is an SDK transport for one connector, built from its config with
// every template resolved.
type dialed struct {
	transport mcp.Transport
	// fallback is the HTTP+SSE transport to retry with when transport is
	// Streamable HTTP and the upstream turns it away (see fallsBack). Nil
	// for stdio and for a connector already on SSE.
	fallback mcp.Transport
	// probe watches the Streamable transport's first POST. Nil when
	// fallback is.
	probe *probeTransport
}

// fallsBack reports whether a failed Streamable connect should be retried
// over HTTP+SSE: its first POST got a 4xx other than 401 or 403, which is
// how a legacy SSE server answers (design §7.2). 401 and 403 are auth
// failures, which SSE would meet too.
func (d dialed) fallsBack() bool {
	if d.fallback == nil {
		return false
	}
	st := d.probe.firstPOSTStatus()
	return st >= 400 && st < 500 && st != http.StatusUnauthorized && st != http.StatusForbidden
}

// dial builds the transport for a connector, resolving its templates through
// the manager's Resolver. It runs on every connect, so a changed environment
// variable or secret takes effect without a reload. A resolve failure is
// returned as the *config.ResolveError naming the reference. sse says a
// url connector has fallen back to HTTP+SSE.
func (m *Manager) dial(ctx context.Context, name string, c config.Connector, sse bool) (dialed, error) {
	if c.IsStdio() {
		return m.dialStdio(ctx, name, c)
	}
	return m.dialHTTP(ctx, name, c, sse)
}

func (m *Manager) dialStdio(ctx context.Context, name string, c config.Connector) (dialed, error) {
	var d dialed
	args := make([]string, 0, len(c.Args))
	for i, a := range c.Args {
		v, err := a.Resolve(ctx, m.resolver)
		if err != nil {
			return d, fmt.Errorf("connector %s: args[%d]: %w", name, i, err)
		}
		args = append(args, v)
	}
	env := inheritedEnv(os.Environ())
	for _, k := range slices.Sorted(maps.Keys(c.Env)) {
		v, err := c.Env[k].Resolve(ctx, m.resolver)
		if err != nil {
			return d, fmt.Errorf("connector %s: env %s: %w", name, k, err)
		}
		env = append(env, k+"="+v)
	}
	// The child must outlive the connect that started it, so its context is
	// never cancelled; closing the session stops it.
	//nolint:gosec // G204: running the configured command is the point.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), c.Command, args...)
	cmd.Env = env
	log := m.log.With().Str("connector", name).Logger()
	cmd.Stderr = stderrLog{log: log}
	// Wait (and so closing the session) waits for stderr to be drained. A
	// grandchild that keeps the pipe open must not hang Close forever.
	cmd.WaitDelay = stderrWaitDelay
	d.transport = &stdioTransport{cmd: cmd, log: log}
	return d, nil
}

// stderrWaitDelay bounds how long closing a stdio upstream waits for its
// stderr after the child has exited.
const stderrWaitDelay = 2 * time.Second

// wayfindrEnvPrefix starts the names of Wayfindr's own environment
// variables, such as WAYFINDR_SECRET_KEY and WAYFINDR_CLIENT_TOKEN.
const wayfindrEnvPrefix = "WAYFINDR_"

// inheritedEnv is the part of the daemon's environment a stdio child gets:
// all of it (the child usually needs PATH, HOME, and the like) except
// Wayfindr's own variables, which hold the daemon's secrets (design §9).
// The connector's configured env goes on top, and may set any name.
func inheritedEnv(environ []string) []string {
	return slices.DeleteFunc(environ, func(kv string) bool {
		return len(kv) >= len(wayfindrEnvPrefix) && strings.EqualFold(kv[:len(wayfindrEnvPrefix)], wayfindrEnvPrefix)
	})
}

// stderrLog is a stdio child's stderr. It logs each line at debug level,
// tagged with the connector. exec copies the child's stderr to it from one
// goroutine, so it needs no lock.
type stderrLog struct {
	log zerolog.Logger
}

// Write logs p line by line. A line split across two writes is logged as
// two entries, which keeps stderrLog stateless.
func (w stderrLog) Write(p []byte) (int, error) {
	for line := range strings.Lines(string(p)) {
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			w.log.Debug().Str("stderr", redact.URLQueries(line)).Msg("stdio stderr")
		}
	}
	return len(p), nil
}

// dialHTTP builds a url connector's transport. Its http.Client wraps the
// base transport with, in order, the header injector and the auth hook
// (design §7.2).
//
// sse says to use HTTP+SSE: the config forces it, or an earlier connect fell
// back to it. Otherwise the transport is Streamable HTTP, with an SSE
// fallback for connect to try if the Streamable connect fails after the
// first POST got a 4xx other than 401 or 403.
func (m *Manager) dialHTTP(ctx context.Context, name string, c config.Connector, sse bool) (dialed, error) {
	var d dialed
	endpoint, err := c.URL.Resolve(ctx, m.resolver)
	if err != nil {
		return d, fmt.Errorf("connector %s: url: %w", name, err)
	}
	headers := make(http.Header, len(c.Headers))
	for _, k := range slices.Sorted(maps.Keys(c.Headers)) {
		v, err := c.Headers[k].Resolve(ctx, m.resolver)
		if err != nil {
			return d, fmt.Errorf("connector %s: headers %s: %w", name, k, err)
		}
		headers.Set(k, v)
	}
	var rt http.RoundTripper = &headerTransport{base: http.DefaultTransport, headers: headers}
	if m.authTransport != nil {
		rt = m.authTransport(name, rt)
	}
	if sse || c.Transport == config.TransportSSE {
		d.transport = &mcp.SSEClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: rt}}
		return d, nil
	}
	d.probe = &probeTransport{base: rt}
	d.transport = &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: d.probe}}
	d.fallback = &mcp.SSEClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: rt}}
	return d, nil
}

// headerTransport adds a connector's resolved headers to every request.
type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(t.headers) == 0 {
		return t.base.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	for k, v := range t.headers {
		req.Header[k] = v
	}
	return t.base.RoundTrip(req)
}

// probeTransport records the status of the first POST, which is how a
// legacy HTTP+SSE server shows it doesn't speak Streamable HTTP.
type probeTransport struct {
	base http.RoundTripper

	mu     sync.Mutex
	probed bool
	status int // 0 if the first POST got no response
}

func (t *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if req.Method == http.MethodPost {
		t.mu.Lock()
		if !t.probed {
			t.probed = true
			if err == nil {
				t.status = resp.StatusCode
			}
		}
		t.mu.Unlock()
	}
	return resp, err
}

// firstPOSTStatus is the status of the first POST, or 0 if there was no
// response.
func (t *probeTransport) firstPOSTStatus() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

package upstream

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
)

// dialed is an SDK transport for one connector, built from its config with
// every template resolved.
type dialed struct {
	transport mcp.Transport
	// redact removes resolved values that the transport may echo in its
	// errors (the url's query string) from s.
	redact func(s string) string
}

// dial builds the transport for a connector, resolving its templates through
// the manager's Resolver. It runs on every connect, so a changed environment
// variable or secret takes effect without a reload. A resolve failure is
// returned as the *config.ResolveError naming the reference.
//
// This is the seam the transport beads fill in: stdio details and the idle
// reaper (wayfindr-4th), headers and SSE fallback (wayfindr-st1), and the
// auth RoundTripper (wayfindr-x2g). For now it builds the SDK's own
// transports directly.
func (m *Manager) dial(ctx context.Context, name string, c config.Connector) (dialed, error) {
	if c.IsStdio() {
		return m.dialStdio(ctx, name, c)
	}
	return m.dialHTTP(ctx, name, c)
}

func (m *Manager) dialStdio(ctx context.Context, name string, c config.Connector) (dialed, error) {
	d := dialed{redact: noRedact}
	args := make([]string, 0, len(c.Args))
	for i, a := range c.Args {
		v, err := a.Resolve(ctx, m.resolver)
		if err != nil {
			return d, fmt.Errorf("connector %s: args[%d]: %w", name, i, err)
		}
		args = append(args, v)
	}
	// The child inherits the daemon's environment (it usually needs PATH),
	// with the connector's env on top.
	env := os.Environ()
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
	d.transport = &mcp.CommandTransport{Command: cmd}
	return d, nil
}

func (m *Manager) dialHTTP(ctx context.Context, name string, c config.Connector) (dialed, error) {
	d := dialed{redact: noRedact}
	endpoint, err := c.URL.Resolve(ctx, m.resolver)
	if err != nil {
		return d, fmt.Errorf("connector %s: url: %w", name, err)
	}
	if u, err := url.Parse(endpoint); err == nil && u.RawQuery != "" {
		d.redact = func(s string) string { return strings.ReplaceAll(s, u.RawQuery, "REDACTED") }
	}
	headers := make(http.Header, len(c.Headers))
	for _, k := range slices.Sorted(maps.Keys(c.Headers)) {
		v, err := c.Headers[k].Resolve(ctx, m.resolver)
		if err != nil {
			return d, fmt.Errorf("connector %s: headers %s: %w", name, k, err)
		}
		headers.Set(k, v)
	}
	client := &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: headers}}
	if c.Transport == config.TransportSSE {
		d.transport = &mcp.SSEClientTransport{Endpoint: endpoint, HTTPClient: client}
	} else {
		d.transport = &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}
	}
	return d, nil
}

func noRedact(s string) string { return s }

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

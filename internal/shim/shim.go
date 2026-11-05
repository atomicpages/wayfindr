// Package shim is `wayfindr stdio`: a stateless forwarder for clients that
// only speak stdio (design §7.9, ADR 0003). It serves MCP on a transport the
// CLI gives it and forwards tools/list and tools/call to the daemon's /mcp,
// starting the daemon first when it isn't running.
//
// The shim is an SDK server toward the client and an SDK client toward the
// daemon, so each hop negotiates its own protocol version and the shim never
// parses raw JSON-RPC.
package shim

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/paths"
	"github.com/atomicpages/wayfindr/internal/toolsonly"
)

// Options is what the shim reads from the host.
type Options struct {
	// Env is the process environment and home directory: where the config
	// and data directory are, and the client token variable. A daemon the
	// shim starts inherits the real process environment.
	Env    paths.Env
	Logger zerolog.Logger
	// Version is sent to the client and the daemon.
	Version string
}

// Run serves MCP on t until the client disconnects or ctx ends. Before it
// serves, it makes sure the daemon is running (starting it if need be) and
// connects to it, so a missing `wayfindr init` or a daemon that will not
// start fails here, on stderr, rather than on the first call.
func Run(ctx context.Context, t mcp.Transport, opts Options) error {
	p, err := paths.Resolve(opts.Env)
	if err != nil {
		return err
	}
	token, err := clienttoken.Read(ctx, opts.Env, p)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("client token: %w: run `wayfindr init` first", err)
	}
	if err != nil {
		return fmt.Errorf("client token: %w", err)
	}
	// Only the listen address: a daemon keeps running its last good config
	// when the file goes bad, and the shim must still reach it.
	listen, err := config.ListenAddress(p.ConfigFile)
	if err != nil {
		return err
	}

	f := &forwarder{
		daemon: daemon{
			base:    "http://" + listen,
			logFile: filepath.Join(p.DataDir, logFileName),
			http:    &http.Client{},
			log:     opts.Logger,
		},
		token:   token,
		version: opts.Version,
	}
	defer f.close()
	if _, err := f.session(ctx); err != nil {
		return err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "wayfindr", Version: opts.Version}, &mcp.ServerOptions{
		// Tools are forwarded, never registered, so the capability is
		// declared rather than inferred. The daemon sends no list_changed.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	// The shim declares only tools, as the gateway does, so it refuses the
	// other capabilities with the same -32601 /mcp gives (design §7.9).
	server.AddReceivingMiddleware(toolsonly.Middleware, f.intercept)
	if err := server.Run(ctx, t); err != nil && ctx.Err() == nil {
		return fmt.Errorf("serve stdio: %w", err)
	}
	return nil
}

// forwarder holds the one client session to the daemon. A session that
// fails in transport is dropped, and the next request reconnects, starting
// the daemon again if it is gone.
type forwarder struct {
	daemon  daemon
	token   string
	version string

	mu sync.Mutex
	cs *mcp.ClientSession
}

// intercept answers tools/list and tools/call from the daemon. Everything
// else (initialize, ping, …) is the shim's own server's to answer.
func (f *forwarder) intercept(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch r := req.(type) {
		case *mcp.ListToolsRequest:
			return f.listTools(ctx, r.Params)
		case *mcp.CallToolRequest:
			return f.callTool(ctx, r.Params)
		}
		return next(ctx, method, req)
	}
}

// listTools forwards the listing. tools/list has no isError result, so
// failing to reach the daemon is a JSON-RPC error carrying the same advice
// as callTool's.
func (f *forwarder) listTools(ctx context.Context, p *mcp.ListToolsParams) (mcp.Result, error) {
	cs, err := f.session(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w\n%s", err, unreachableAdvice)
	}
	var params mcp.ListToolsParams
	if p != nil {
		params.Cursor = p.Cursor
	}
	res, err := cs.ListTools(ctx, &params)
	if err != nil {
		err = f.failed(ctx, cs, err)
		if errors.Is(err, errUnreachable) {
			return nil, fmt.Errorf("%w\n%s", err, unreachableAdvice)
		}
		return nil, err
	}
	return res, nil
}

// callTool forwards the call and returns the daemon's result unchanged,
// isError results included. A JSON-RPC error from the daemon is passed on
// as one; failing to reach the daemon becomes an isError result, as every
// gateway-side failure is (design §7.6).
func (f *forwarder) callTool(ctx context.Context, p *mcp.CallToolParamsRaw) (mcp.Result, error) {
	cs, err := f.session(ctx)
	if err != nil {
		return errorResult(err), nil
	}
	params := &mcp.CallToolParams{Name: p.Name}
	if len(p.Arguments) > 0 {
		params.Arguments = p.Arguments
	}
	res, err := cs.CallTool(ctx, params)
	if err != nil {
		err = f.failed(ctx, cs, err)
		if errors.Is(err, errUnreachable) {
			return errorResult(err), nil
		}
		return nil, err
	}
	return res, nil
}

// errUnreachable marks a failure to reach the daemon, as opposed to an
// error the daemon answered with.
var errUnreachable = errors.New("wayfindr daemon unreachable")

// unreachableAdvice follows errUnreachable to the client.
const unreachableAdvice = "To fix: run `wayfindr status` to check the daemon. The next call starts it again if it is not running."

// codeRejected is the code of the SDK's jsonrpc2.ErrRejected, which is
// internal to it: the Streamable client transport wraps a request that
// never reached the server (connection refused, say) in it.
const codeRejected = -32005

// failed sorts an error from the daemon session. A JSON-RPC error the
// daemon answered with is returned as is. Anything else means the daemon
// could not be reached: the session is dropped, so the next request
// reconnects and, if the daemon is gone, starts it again. The error is the
// caller's to hand to the client; failed does not log it.
func (f *forwarder) failed(ctx context.Context, cs *mcp.ClientSession, err error) error {
	if ctx.Err() != nil {
		// The client cancelled the request; the session is fine.
		return err
	}
	// The daemon's own error comes first in the chain even when the
	// transport also marks the request rejected (a non-2xx response).
	if wire, ok := errors.AsType[*jsonrpc.Error](err); ok && wire.Code != codeRejected {
		return wire
	}
	f.mu.Lock()
	if f.cs == cs {
		f.cs = nil
	}
	f.mu.Unlock()
	_ = cs.Close()
	return fmt.Errorf("%w at %s: %w", errUnreachable, f.daemon.base, err)
}

func errorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error() + "\n" + unreachableAdvice}},
	}
}

// session returns the session to the daemon, connecting first (and starting
// the daemon if it is not running) when there is none.
func (f *forwarder) session(ctx context.Context) (*mcp.ClientSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cs != nil {
		return f.cs, nil
	}
	if err := f.daemon.ensure(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "wayfindr-stdio", Version: f.version}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   f.daemon.base + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token: f.token, next: http.DefaultTransport}},
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: connect to %s/mcp: %w", errUnreachable, f.daemon.base, err)
	}
	f.cs = cs
	return cs, nil
}

func (f *forwarder) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cs != nil {
		_ = f.cs.Close()
		f.cs = nil
	}
}

// bearer presents the client token on every request to the daemon.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

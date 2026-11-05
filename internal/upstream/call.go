package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
)

// Call calls tool on the connector called name with args, a JSON object (nil means {}), and
// returns the upstream's result unchanged, isError results included.
//
// The connector's timeout (default 120s) bounds the whole call, connecting
// included. Calls run concurrently over one session. A result that needs
// input, or an upstream elicitation or sampling request during the call,
// becomes a KindInteractiveInput error. Every failure is an *Error.
func (m *Manager) Call(ctx context.Context, name, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	var arguments any = map[string]any{}
	if len(args) > 0 {
		arguments = args
	}
	var res *mcp.CallToolResult
	err := m.use(ctx, name, func(ctx context.Context, s *mcp.ClientSession) (bool, error) {
		var err error
		res, err = s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
		declined := err == nil && res.NeedsInput() || asksForInput(err) || declinedInResult(res)
		return declined, err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// codeInputDeclined is the JSON-RPC error code Wayfindr answers an
// upstream's elicitation or sampling request with. It sits in the range
// MCP leaves to implementations (-32000 to -32019), clear of the codes the
// SDK uses itself. An upstream that fails a call because the request was
// declined usually passes the code on (the Go SDK keeps a wrapped error's
// code), so the decline is told apart per call, from that call's own error.
const codeInputDeclined = -32010

// declineMessage is the message of Wayfindr's decline, which a tool that
// turns the decline into its result quotes.
const declineMessage = "this tool requires interactive input, which Wayfindr does not support yet"

// asksForInput reports whether err is an upstream's refusal to run a tool
// because the client can't answer elicitation or sampling: either it
// carries codeInputDeclined, or it is the upstream's own refusal. Go SDK
// servers check the client's (empty) capabilities before eliciting and
// fail the call with "client does not support elicitation", a plain error
// with no code, so the request never reaches declineInput.
func asksForInput(err error) bool {
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) {
		return false
	}
	if werr.Code == codeInputDeclined {
		return true
	}
	msg := strings.ToLower(werr.Message)
	return strings.Contains(msg, "does not support elicitation") ||
		strings.Contains(msg, "does not support sampling")
}

// declinedInResult reports whether res is a tool's isError result that
// quotes Wayfindr's decline. A tool that asks for input itself, and turns
// the error into its result (as the Go SDK's typed handlers do), drops the
// code but keeps the message; the message is Wayfindr's own, so it can't
// be another call's failure.
func declinedInResult(res *mcp.CallToolResult) bool {
	if res == nil || !res.IsError {
		return false
	}
	return slices.ContainsFunc(res.Content, func(c mcp.Content) bool {
		t, ok := c.(*mcp.TextContent)
		return ok && strings.Contains(t.Text, declineMessage)
	})
}

// ListTools returns every tool the connector called name serves, following pagination
// cursors to the last page. The connector's timeout bounds the whole list.
// Every failure is an *Error. A successful list records its cache hint in
// the connector's status (ConnectorStatus.ToolsTTL).
//
// It pages with ClientSession.ListTools rather than the Tools iterator,
// which yields only the tools and drops each page's ttlMs.
func (m *Manager) ListTools(ctx context.Context, name string) ([]*mcp.Tool, error) {
	var (
		tools []*mcp.Tool
		ttl   time.Duration
	)
	err := m.use(ctx, name, func(ctx context.Context, s *mcp.ClientSession) (bool, error) {
		params := &mcp.ListToolsParams{}
		for first := true; ; first = false {
			res, err := s.ListTools(ctx, params)
			if err != nil {
				return false, err
			}
			tools = append(tools, res.Tools...)
			// The list is fresh only as long as its stalest page; a page
			// without a hint (0) leaves the whole list without one.
			page := time.Duration(max(res.TTLMs, 0)) * time.Millisecond
			if first || page < ttl {
				ttl = page
			}
			if res.NextCursor == "" {
				return false, nil
			}
			params.Cursor = res.NextCursor
		}
	})
	if err != nil {
		return nil, err
	}
	if c := m.lookup(name); c != nil {
		c.stateMu.Lock()
		c.toolsTTL = ttl
		c.stateMu.Unlock()
	}
	return tools, nil
}

// use runs f over the session of the connector called name under the
// connector's timeout, judges the outcome, and applies the verdict. f
// reports whether its call asked for input that Wayfindr declined.
func (m *Manager) use(ctx context.Context, name string, f func(context.Context, *mcp.ClientSession) (declined bool, err error)) error {
	c := m.lookup(name)
	if c == nil {
		return &Error{Connector: name, Kind: KindUnknownConnector}
	}
	// Deferred first, so it runs last: once the use holds no lock.
	defer m.notify(c)
	c.mu.Lock()
	timeout := callTimeout(c.cfg)
	c.mu.Unlock()
	// The cause tells the connector's timeout from the caller's deadline.
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errUseTimeout)
	defer cancel()

	l, err := m.acquire(ctx, c)
	if err != nil {
		// A failed connect has already applied its verdict.
		return err
	}
	defer l.release()

	declined, err := f(ctx, l.session)
	v := judge(contextOutcome(ctx, outcome{connector: name, phase: phaseUse, err: err, declined: declined}))
	return m.apply(c, l, v)
}

// callTimeout is the connector's timeout, or the default for a connector
// built without config defaults.
func callTimeout(cfg config.Connector) time.Duration {
	if cfg.Timeout.Duration > 0 {
		return cfg.Timeout.Duration
	}
	return config.DefaultConnectorTimeout
}

// apply applies a use's verdict to c, over whose leased session the use
// ran, and returns the error the use returns. A connector removed during
// the use is left alone, and the use reads as unknown_connector. Whether a
// success clears needs_auth or auth_error depends on when the session was
// opened, which judge doesn't see; record decides it from the lease.
func (m *Manager) apply(c *connector, l lease, v verdict) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return &Error{Connector: c.name, Kind: KindUnknownConnector}
	}
	if v.closeSession && c.session == l.session {
		if cerr := c.closeSession(); cerr != nil {
			m.log.Debug().Str("connector", c.name).Err(redactErr(cerr)).Msg("close failed upstream session")
		}
	}
	if v.event != 0 {
		m.record(c, v.event, v.reason, v.err, l.epoch)
	}
	return v.err
}

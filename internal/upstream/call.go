package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
)

// Errors that Call and ListTools return, wrapped in an *Error or a
// *NeedsAuthError. The gateway branches on them with errors.Is (design
// §7.2) and renders them as isError results (ADR 0001).
var (
	// ErrUnknownConnector: no connector has the name, or it was removed.
	ErrUnknownConnector = errors.New("unknown connector")
	// ErrNeedsAuth: the connector has no valid credential. The error is a
	// *NeedsAuthError carrying the link that starts the auth flow.
	ErrNeedsAuth = errors.New("needs authorization")
	// ErrAuthConfig: auth can't proceed as configured; the user must change
	// config or set a missing secret.
	ErrAuthConfig = errors.New("auth configuration error")
	// ErrUnreachable: a transport-level failure (spawn failed, connection
	// refused, connect timed out). The next use reconnects.
	ErrUnreachable = errors.New("unreachable")
	// ErrTimeout: the call outlasted the connector's timeout.
	ErrTimeout = errors.New("timed out")
	// ErrInteractiveInput: the upstream asked for input (input_required,
	// elicitation, or sampling), which Wayfindr can't put to the user.
	ErrInteractiveInput = errors.New("this tool requires interactive input, which Wayfindr does not support yet")
)

// Error is a failed Call or ListTools. errors.Is matches Kind, one of the
// sentinels above, and reaches Err, the cause.
type Error struct {
	Connector string
	Kind      error
	Err       error
}

// Error never contains a URL query: the cause may echo the resolved url,
// whose query can hold a secret (design §9).
func (e *Error) Error() string {
	s := "connector " + e.Connector + ": " + e.Kind.Error()
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return redact.URLQueries(s)
}

func (e *Error) Unwrap() []error {
	if e.Err == nil {
		return []error{e.Kind}
	}
	return []error{e.Kind, e.Err}
}

// redactErr returns err with URL queries redacted from its text, for an
// error that is logged or returned and may quote the resolved url: net/http
// puts it in a *url.Error, and an upstream may put one in its error message
// (design §9). errors.Is and errors.As still reach err.
func redactErr(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{err}
}

// redactedError is an error whose text has URL queries redacted.
type redactedError struct{ err error }

func (e redactedError) Error() string { return redact.URLQueries(e.err.Error()) }

func (e redactedError) Unwrap() error { return e.err }

// NeedsAuthError is a use refused for want of a credential. errors.Is
// matches ErrNeedsAuth.
type NeedsAuthError struct {
	Connector string
	// Link starts the auth flow (the daemon's /auth/<connector>). Empty if
	// the cause didn't carry one.
	Link string
	// StepUp says the credential lacks scopes the upstream asked for.
	StepUp bool
	Err    error
}

func (e *NeedsAuthError) Error() string {
	s := "connector " + e.Connector + " needs authorization"
	if e.StepUp {
		s += " with more scopes"
	}
	if e.Link != "" {
		s += "; open " + e.Link
	} else {
		s += "; run `wayfindr auth " + e.Connector + "`"
	}
	return s
}

func (e *NeedsAuthError) Unwrap() []error {
	if e.Err == nil {
		return []error{ErrNeedsAuth}
	}
	return []error{ErrNeedsAuth, e.Err}
}

// needsAuther is implemented by the errors the auth RoundTripper returns
// when a request can't go out without the user authorizing (design §7.3).
// upstream can't import auth (design §2), so it matches the behavior.
type needsAuther interface {
	NeedsAuth() (link string, stepUp bool)
}

// authConfiger is implemented by the auth RoundTripper's errors for a
// config that can't work (no PKCE, no client_id and no DCR, issuer
// mismatch).
type authConfiger interface {
	AuthConfig() bool
}

// Call calls tool on the connector called name with args, a JSON object (nil means {}), and
// returns the upstream's result unchanged, isError results included.
//
// The connector's timeout (default 120s) bounds the whole call, connecting
// included. Calls run concurrently over one session. A result that needs
// input, or an upstream elicitation or sampling request during the call,
// becomes ErrInteractiveInput.
func (m *Manager) Call(ctx context.Context, name, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	var arguments any = map[string]any{}
	if len(args) > 0 {
		arguments = args
	}
	var res *mcp.CallToolResult
	err := m.use(ctx, name, func(ctx context.Context, _ *connector, s *mcp.ClientSession) error {
		var err error
		res, err = s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
		switch {
		case err == nil && res.NeedsInput(), asksForInput(err), declinedInResult(res):
			return errInputRequired
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// errInputRequired marks an upstream that answered but wants input.
var errInputRequired = errors.New("input required")

// codeInputDeclined is the JSON-RPC error code Wayfindr answers an
// upstream's elicitation or sampling request with. It sits in the range
// MCP leaves to implementations (-32000 to -32019), clear of the codes the
// SDK uses itself. An upstream that fails a call because the request was
// declined usually passes the code on (the Go SDK keeps a wrapped error's
// code), so the decline is told apart per call, from that call's own error.
const codeInputDeclined = -32010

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
		return ok && strings.Contains(t.Text, ErrInteractiveInput.Error())
	})
}

// ListTools returns every tool the connector called name serves, following pagination
// cursors to the last page. The connector's timeout bounds the whole list.
func (m *Manager) ListTools(ctx context.Context, name string) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	err := m.use(ctx, name, func(ctx context.Context, _ *connector, s *mcp.ClientSession) error {
		for tool, err := range s.Tools(ctx, nil) {
			if err != nil {
				return err
			}
			tools = append(tools, tool)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tools, nil
}

// use runs f over the session of the connector called name under the connector's timeout,
// records what the outcome says about the upstream in the connector's
// state, and maps a failure to the package's typed errors.
func (m *Manager) use(ctx context.Context, name string, f func(context.Context, *connector, *mcp.ClientSession) error) error {
	c := m.lookup(name)
	if c == nil {
		return &Error{Connector: name, Kind: ErrUnknownConnector}
	}
	c.mu.Lock()
	timeout := callTimeout(c.cfg)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	s, release, err := m.acquire(ctx, c)
	if err != nil {
		// A failed connect has already recorded its state.
		return useError(ctx, name, err)
	}
	defer release()

	err = f(ctx, c, s)
	if removed := m.settle(ctx, c, s, err); removed {
		err = errRemoved
	}
	return useError(ctx, name, err)
}

// callTimeout is the connector's timeout, or the default for a connector
// built without config defaults.
func callTimeout(cfg config.Connector) time.Duration {
	if cfg.Timeout.Duration > 0 {
		return cfg.Timeout.Duration
	}
	return config.DefaultConnectorTimeout
}

// settle records in c's state what a use's outcome says about the
// upstream. A use that failed below the protocol closes the session, so
// the next use reconnects: the SDK doesn't close a session whose request
// was refused.
//
// settle reports whether c was removed during the use, in which case it
// records nothing: the connector is gone.
func (m *Manager) settle(ctx context.Context, c *connector, s *mcp.ClientSession, err error) (removed bool) {
	var event Event
	var reason string
	switch {
	case err == nil, errors.Is(err, errInputRequired):
		event = EventSynced
	case isAuthError(err):
		event, reason = classify(err)
	case ctx.Err() != nil:
		// The call ran out of time or was cancelled: a slow tool says
		// nothing about the upstream.
		return false
	case isProtocolError(err):
		// The upstream answered, with an error.
		event = EventSynced
	default:
		event, reason = classify(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return true
	}
	if event != EventSynced && c.session == s {
		if cerr := c.closeSession(); cerr != nil {
			m.log.Debug().Str("connector", c.name).Err(redactErr(cerr)).Msg("close failed upstream session")
		}
	}
	m.transition(c, event, redact.URLQueries(reason))
	return false
}

// isAuthError reports whether err comes from the auth RoundTripper. Check
// it before anything else: net/http wraps it in a *url.Error, and the SDK
// in a transport rejection, either of which would otherwise read as
// unreachable.
func isAuthError(err error) bool {
	var na needsAuther
	var ac authConfiger
	return errors.As(err, &na) || errors.As(err, &ac) && ac.AuthConfig()
}

// sdkLocalCodes are the JSON-RPC codes the SDK puts on errors it makes up
// itself for a request that never got an answer: the transport rejected
// it, or the connection is closing.
func sdkLocalCodes() []int64 { return []int64{-32005, -32004, -32003} }

// isProtocolError reports whether err is a JSON-RPC error the upstream
// sent, as opposed to a failure to reach it.
func isProtocolError(err error) bool {
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || errors.Is(err, mcp.ErrConnectionClosed) {
		return false
	}
	return !slices.Contains(sdkLocalCodes(), werr.Code)
}

// useError maps a use's error to the typed errors Call and ListTools
// return.
func useError(ctx context.Context, name string, err error) error {
	if err == nil {
		return nil
	}
	var na needsAuther
	var ac authConfiger
	var rerr *config.ResolveError
	var terr *config.TemplateError
	switch {
	case errors.Is(err, errRemoved):
		return &Error{Connector: name, Kind: ErrUnknownConnector}
	case errors.Is(err, errInputRequired):
		return &Error{Connector: name, Kind: ErrInteractiveInput}
	case errors.As(err, &na):
		link, stepUp := na.NeedsAuth()
		return &NeedsAuthError{Connector: name, Link: link, StepUp: stepUp, Err: err}
	case errors.As(err, &ac) && ac.AuthConfig(),
		errors.As(err, &rerr) && errors.Is(err, config.ErrNotFound),
		errors.As(err, &terr):
		return &Error{Connector: name, Kind: ErrAuthConfig, Err: err}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &Error{Connector: name, Kind: ErrTimeout, Err: err}
	case ctx.Err() != nil:
		return fmt.Errorf("connector %s: %w", name, ctx.Err())
	case isProtocolError(err):
		// The upstream refused the request (unknown tool, bad arguments).
		return fmt.Errorf("connector %s: %w", name, redactErr(err))
	default:
		return &Error{Connector: name, Kind: ErrUnreachable, Err: err}
	}
}

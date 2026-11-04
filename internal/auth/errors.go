package auth

import (
	"errors"
	"fmt"
)

// ErrNeedsAuth matches every [*NeedsAuthError] with errors.Is.
var ErrNeedsAuth = errors.New("connector needs authorization")

// NeedsAuthError means the connector has no usable credential and belongs
// in needs_auth until the user runs the auth flow at AuthURL: there is no
// token, the refresh failed, the token is bound to another URL, the
// upstream rejected a refreshed token, or it asked for more scopes
// (StepUp). call_tool shows the error text, which carries AuthURL.
//
// upstream detects it without importing auth through
// NeedsAuth() (link string, stepUp bool), which errors.As finds even when
// net/http wraps the error in a *url.Error.
type NeedsAuthError struct {
	Connector string
	// AuthURL is http://<listen>/auth/<connector>, the daemon page that
	// starts the auth flow.
	AuthURL string
	// StepUp is set when the upstream answered 403 insufficient_scope; the
	// larger scope set is already merged into requested_scopes.
	StepUp bool
	// Reason says why, for the error text. It never holds a token.
	Reason string
	// Err is the underlying cause, if any.
	Err error
}

func (e *NeedsAuthError) Error() string {
	what := "needs authorization"
	if e.StepUp {
		what = "needs authorization with more scopes"
	}
	return fmt.Sprintf("connector %q %s (%s); open %s to authorize it", e.Connector, what, e.Reason, e.AuthURL)
}

// Unwrap returns the underlying cause.
func (e *NeedsAuthError) Unwrap() error { return e.Err }

// Is makes every NeedsAuthError match [ErrNeedsAuth].
func (e *NeedsAuthError) Is(target error) bool { return target == ErrNeedsAuth }

// NeedsAuth returns the link that starts the auth flow and whether this is
// a step-up.
func (e *NeedsAuthError) NeedsAuth() (link string, stepUp bool) { return e.AuthURL, e.StepUp }

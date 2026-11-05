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
	// Case is the finer reason, when a token response caused the error.
	Case Case
	// ProviderCode is the sanitised error code the authorization server
	// returned, if any.
	ProviderCode string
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

// Case is the finer reason for an auth failure (GLOSSARY: Case). It is a
// closed set: callers branch on these constants, never on error text.
//
// For now only token-endpoint outcomes set it; wayfindr-zgp.4 gives every
// auth error a Kind and a Case.
type Case string

// Cases.
const (
	// CaseTokenRevoked: the authorization server rejected the grant
	// (invalid_grant and its provider aliases). The user authorizes again.
	CaseTokenRevoked Case = "token_revoked"
	// CaseClientRejected: the authorization server rejected the OAuth
	// client (invalid_client and its aliases). The config has to change.
	CaseClientRejected Case = "client_rejected"
	// CaseProviderError: the authorization server returned an error code
	// Wayfindr does not know. The raw code is kept as the provider code.
	CaseProviderError Case = "provider_error"
	// CaseMalformedResponse: a token response that is neither a token nor
	// an error.
	CaseMalformedResponse Case = "malformed_response"
	// CaseUnexpectedStatus: a non-2xx token response with no error code,
	// such as a proxy's 502 page.
	CaseUnexpectedStatus Case = "unexpected_status"
)

// ConfigError is an [ErrAuthConfig] that carries the [Case] and the
// provider code, for an authorization server that rejected the configured
// client. It matches [ErrAuthConfig] with errors.Is.
type ConfigError struct {
	Case Case
	// ProviderCode is the sanitised error code the server returned.
	ProviderCode string
	// Reason says why, for the error text. It never holds a token.
	Reason string
}

func (e *ConfigError) Error() string { return ErrAuthConfig.Error() + ": " + e.Reason }

// Is makes an ConfigError match [ErrAuthConfig].
func (e *ConfigError) Is(target error) bool { return target == ErrAuthConfig }

// AuthConfig marks the error as an auth_error condition.
func (e *ConfigError) AuthConfig() bool { return true }

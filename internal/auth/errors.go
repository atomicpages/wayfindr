package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/atomicpages/wayfindr/internal/redact"
)

// Kind is the coarse class of an auth failure (GLOSSARY: Kind). It is a
// closed set: callers branch on these constants, never on error text.
type Kind string

// Kinds.
const (
	// KindNeedsAuth: the connector has no usable credential and belongs in
	// needs_auth until the user runs the auth flow at the error's Link.
	KindNeedsAuth Kind = "needs_auth"
	// KindConfig: auth cannot proceed as configured; the connector belongs
	// in auth_error until the user changes its config.
	KindConfig Kind = "config"
	// KindUnreachable: the authorization server could not be reached. It
	// reads as unreachable and is retried.
	KindUnreachable Kind = "unreachable"
	// KindMalformed: the authorization server answered, but with nothing
	// usable: a malformed response, or an unexpected status.
	KindMalformed Kind = "malformed"
	// KindInternal: Wayfindr's own side failed (the store, or a request
	// that cannot be replayed).
	KindInternal Kind = "internal"
)

// Case is the finer reason for an auth failure (GLOSSARY: Case). It is a
// closed set, and each Case belongs to exactly one [Kind].
type Case string

// Cases of [KindNeedsAuth].
const (
	// CaseNoCredential: the connector was never authorized.
	CaseNoCredential Case = "no_credential" //nolint:gosec // G101: a Case name, not a credential
	// CaseURLChanged: the token is bound to another connector URL; it is
	// never sent to the new one.
	CaseURLChanged Case = "url_changed"
	// CaseCredentialUnreadable: the stored token or OAuth client cannot be
	// opened or decoded (for example after a key change).
	CaseCredentialUnreadable Case = "credential_unreadable" //nolint:gosec // G101: a Case name, not a credential
	// CaseRefreshFailed: the token expired and cannot be refreshed: there
	// is no refresh token or no client to spend it with.
	CaseRefreshFailed Case = "refresh_failed"
	// CaseTokenRevoked: the authorization server rejected the grant
	// (invalid_grant and its provider aliases).
	CaseTokenRevoked Case = "token_revoked"
	// CaseProviderError: the authorization server returned an error code
	// Wayfindr does not know. The raw code is kept as the provider code.
	CaseProviderError Case = "provider_error"
	// CaseTokenRejected: the upstream answered 401 to a freshly refreshed
	// token.
	CaseTokenRejected Case = "token_rejected"
	// CaseStepUp: the upstream answered 403 insufficient_scope; the larger
	// scope set is already merged into requested_scopes.
	CaseStepUp Case = "step_up"
	// CaseRegistrationExpired: the authorization server rejected a client
	// Wayfindr registered through DCR (invalid_client and its aliases). The
	// stored client has been cleared, so the auth flow registers a new one.
	// A rejected config client_id is [CaseClientRejected] instead.
	CaseRegistrationExpired Case = "registration_expired"
	// CaseAuthorizationDenied: the authorization server answered the auth
	// flow's authorization request with an error, such as access_denied
	// when the user declined. The code is kept as the provider code.
	CaseAuthorizationDenied Case = "authorization_denied"
	// CaseFlowExpired: the auth flow was not completed within its
	// 10-minute lifetime.
	CaseFlowExpired Case = "flow_expired"
	// CaseFlowCancelled: the auth flow was cancelled before its callback
	// stored a token, because the connector's credential was revoked, its
	// url changed, or it was removed from the config.
	CaseFlowCancelled Case = "flow_cancelled"
)

// Cases of [KindConfig].
const (
	// CaseClientRejected: the authorization server rejected the OAuth
	// client (invalid_client and its aliases). A rejected DCR client is
	// [CaseRegistrationExpired] instead: no config change can fix it.
	CaseClientRejected Case = "client_rejected"
	// CaseIssuerMismatch: authorization server metadata names another
	// issuer than the one it was discovered for (RFC 8414 §3.3).
	CaseIssuerMismatch Case = "issuer_mismatch"
	// CaseNoRegistration: no client_id, and the server supports neither
	// CIMD nor dynamic client registration.
	CaseNoRegistration Case = "no_registration"
	// CaseRegistrationRejected: dynamic client registration was rejected
	// (RFC 7591 §3.2.2).
	CaseRegistrationRejected Case = "registration_rejected"
	// CaseUnresolvedValue: a ${…} reference in the connector's url or
	// client_secret cannot be resolved.
	CaseUnresolvedValue Case = "unresolved_value"
	// CaseInvalidURL: a configured or discovered URL is unusable (not
	// absolute).
	CaseInvalidURL Case = "invalid_url"
	// CaseNoAuthorizationServer: the protected resource metadata lists no
	// authorization server.
	CaseNoAuthorizationServer Case = "no_authorization_server"
	// CaseNoMetadata: the authorization server publishes no metadata and
	// config names no endpoints.
	CaseNoMetadata Case = "no_metadata"
	// CasePKCEUnsupported: a connector with no client_id whose
	// authorization server does not advertise PKCE S256 (ADR 0007).
	CasePKCEUnsupported Case = "pkce_unsupported"
)

// Cases of [KindUnreachable].
const (
	// CaseTransport: a request to the authorization server failed in
	// transport (connection refused, DNS, TLS, timeout).
	CaseTransport Case = "transport"
	// CaseProviderUnavailable: the authorization server answered with a
	// known transient code (rate limited, temporarily_unavailable,
	// server_error). The grant may still be good, so this is retried, not
	// sent back through the auth flow. The code is kept as the provider
	// code.
	CaseProviderUnavailable Case = "provider_unavailable"
)

// Cases of [KindMalformed].
const (
	// CaseMalformedResponse: a response that is neither a result nor an
	// error the protocol defines.
	CaseMalformedResponse Case = "malformed_response"
	// CaseUnexpectedStatus: a non-2xx response with no error code, such as
	// a proxy's 502 page.
	CaseUnexpectedStatus Case = "unexpected_status"
)

// Cases of [KindInternal].
const (
	// CaseStore: reading or writing the store failed.
	CaseStore Case = "store"
	// CaseNotReplayable: the upstream answered 401 and the request body
	// cannot be sent again; the token was refreshed for the next call.
	CaseNotReplayable Case = "not_replayable"
)

// kindOf is the one table from a [Case] to its [Kind].
func kindOf(c Case) Kind {
	switch c {
	case CaseNoCredential, CaseURLChanged, CaseCredentialUnreadable, CaseRefreshFailed,
		CaseTokenRevoked, CaseProviderError, CaseTokenRejected, CaseStepUp, CaseRegistrationExpired,
		CaseAuthorizationDenied, CaseFlowExpired, CaseFlowCancelled:
		return KindNeedsAuth
	case CaseClientRejected, CaseIssuerMismatch, CaseNoRegistration, CaseRegistrationRejected,
		CaseUnresolvedValue, CaseInvalidURL, CaseNoAuthorizationServer, CaseNoMetadata,
		CasePKCEUnsupported:
		return KindConfig
	case CaseTransport, CaseProviderUnavailable:
		return KindUnreachable
	case CaseMalformedResponse, CaseUnexpectedStatus:
		return KindMalformed
	case CaseStore, CaseNotReplayable:
		return KindInternal
	}
	return KindInternal // not a Case constant
}

// Error is every error auth returns at its seam (CODING_STANDARDS: Errors).
// It is always returned as error; narrow it with [AsError].
//
// upstream cannot import auth (design §2), so it matches by behaviour
// instead, through errors.As, which also sees through the *url.Error that
// net/http wraps around a RoundTripper's error:
//
//   - every Error has AuthCase() string, the Case;
//   - a [KindNeedsAuth] error has NeedsAuth() (link string, stepUp bool);
//   - every Error has AuthConfig() bool, true for [KindConfig].
//   - every Error has AuthProviderCode() string, the sanitised provider
//     code, empty if the authorization server returned none.
//
// A transport failure of the upstream itself, and the caller's own
// cancellation, are not auth errors: the Transport returns them unchanged.
type Error struct {
	Kind Kind
	Case Case
	// Connector is the connector the error is about, if known.
	Connector string
	// Link is http://<listen>/auth/<connector>, the daemon page that starts
	// the auth flow. Set on [KindNeedsAuth] errors only.
	Link string
	// ProviderCode is the sanitised error code the authorization server
	// returned, if any (GLOSSARY: Provider code).
	ProviderCode string
	// Detail is technical context for logs and status. It never holds a
	// token; URLs in it are redacted by Error.
	Detail string
	// Err is the underlying cause, if any.
	Err error
}

// newError returns an Error of c's Kind.
func newError(c Case, connector, detail string, cause error) *Error {
	return &Error{Kind: kindOf(c), Case: c, Connector: connector, Detail: detail, Err: cause}
}

// fail returns a new Error as the error a seam returns.
func fail(c Case, connector, detail string, cause error) error {
	return newError(c, connector, detail, cause).seam()
}

// seam returns e as the error auth's seam returns: a needs_auth error
// inside [needsAuthError], so that it, and only it, has NeedsAuth().
func (e *Error) seam() error {
	if e.Kind == KindNeedsAuth {
		return needsAuthError{e}
	}
	return e
}

// Error is technical text for logs and status, with URLs redacted. What it
// means to the user comes from [Advise].
func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "auth %s (%s)", e.Kind, e.Case)
	if e.Connector != "" {
		fmt.Fprintf(&b, " for connector %q", e.Connector)
	}
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	if e.ProviderCode != "" {
		b.WriteString(" [provider code " + e.ProviderCode + "]")
	}
	if e.Err != nil {
		b.WriteString(": " + e.Err.Error())
	}
	if e.Link != "" {
		b.WriteString("; authorize at " + e.Link)
	}
	return redact.URLQueries(b.String())
}

// Unwrap returns the underlying cause.
func (e *Error) Unwrap() error { return e.Err }

// AuthCase returns the Case, for packages that match auth errors by
// behaviour.
func (e *Error) AuthCase() string { return string(e.Case) }

// AuthConfig reports whether the error is a [KindConfig] (auth_error)
// condition.
func (e *Error) AuthConfig() bool { return e.Kind == KindConfig }

// AuthProviderCode returns the sanitised provider code, if any, for
// packages that match auth errors by behaviour.
func (e *Error) AuthProviderCode() string { return e.ProviderCode }

// needsAuthError is how a [KindNeedsAuth] [*Error] leaves the seam. It adds
// NeedsAuth(), which upstream matches by method set: on *Error itself it
// would make every auth error read as needs_auth.
type needsAuthError struct{ e *Error }

func (n needsAuthError) Error() string { return n.e.Error() }

// Unwrap returns the *Error, so [AsError] and AuthCase() reach it.
func (n needsAuthError) Unwrap() error { return n.e }

// AuthProviderCode returns the wrapped *Error's provider code.
func (n needsAuthError) AuthProviderCode() string { return n.e.AuthProviderCode() }

// NeedsAuth returns the link that starts the auth flow and whether this is
// a step-up.
func (n needsAuthError) NeedsAuth() (link string, stepUp bool) {
	return n.e.Link, n.e.Case == CaseStepUp
}

// AsError narrows err to the auth [*Error] it carries, if any.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

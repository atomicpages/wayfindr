package upstream

import (
	"context"
	"errors"
	"slices"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/secrets"
)

// phase is the part of a use an outcome comes from.
type phase int

const (
	// phaseConnect: opening the session (spawn or dial, and initialize).
	phaseConnect phase = iota + 1
	// phaseUse: a call or a sync over an open session.
	phaseUse
)

// outcome is everything judge needs to know about how a connect or a use
// ended.
type outcome struct {
	connector string
	phase     phase
	// err is the connect's or the use's error; nil if it succeeded.
	err error
	// declined says this call asked for input that Wayfindr declined (see
	// Call).
	declined bool
	// ctxErr is the use's context error when the outcome was taken.
	ctxErr error
	// timedOut says the context ended because the connector's timeout
	// passed (its cause is errUseTimeout), not because the caller gave up.
	timedOut bool
}

// verdict is what an outcome means (GLOSSARY: Verdict). The Manager
// applies it and decides nothing itself.
type verdict struct {
	// event is the connector state event; zero leaves the state alone.
	event Event
	// reason is the state reason, already redacted.
	reason string
	// closeSession says the session failed below the protocol and must be
	// closed, so the next use reconnects: the SDK doesn't close a session
	// whose request was refused.
	closeSession bool
	// err is what Call or ListTools returns: nil or an *Error.
	err error
}

// errUseTimeout is the cause a use's context carries when the connector's
// timeout ends it, which tells it apart from the caller's own deadline.
var errUseTimeout = errors.New("connector timeout")

// errConnectTimeout marks a connect that outlasted the connect timeout.
var errConnectTimeout = errors.New("connect timed out")

// errSpawn marks a stdio child that could not be started.
var errSpawn = errors.New("start stdio child")

// judge decides what an outcome means. The rules are tried in order, and
// the first that matches decides (design §7.2):
//
//  1. success: synced.
//  2. needs_auth: the auth RoundTripper wants the user to authorize.
//  3. auth_config: auth can't work as configured, a ${…} is malformed, or
//     a ${secret:…} names a stored secret that can't be decrypted.
//  4. missing_value: a ${secret:…} or ${env:…} names nothing.
//  5. interactive_input: this call asked for input; the upstream answered,
//     so synced.
//  6. timeout or canceled, in the use phase only: the state is untouched,
//     since a slow tool or a caller giving up says nothing about the
//     upstream.
//  7. rejected, in the use phase only: the upstream answered with a
//     JSON-RPC error, so synced.
//  8. unreachable: everything else, including a connect given up on,
//     which must not leave the connector in starting.
//
// Rules 2–4 and 8 close the session; 5–7 don't.
func judge(o outcome) verdict {
	if o.err == nil && !o.declined {
		return verdict{event: EventSynced}
	}
	e := &Error{Connector: o.connector, Err: o.err}
	var v verdict
	var na needsAuther
	var ac authConfiger
	var rerr *config.ResolveError
	var terr *config.TemplateError
	switch {
	case errors.As(o.err, &na):
		var stepUp bool
		e.Kind = KindNeedsAuth
		e.Link, stepUp = na.NeedsAuth()
		e.Case = authCase(o.err)
		if e.Case == "" && stepUp {
			e.Case = CaseStepUp
		}
		v = verdict{event: EventAuthRequired, closeSession: true}
	case errors.As(o.err, &ac) && ac.AuthConfig():
		e.Kind, e.Case = KindAuthConfig, authCase(o.err)
		v = verdict{event: EventAuthConfigError, closeSession: true}
	case errors.As(o.err, &terr):
		e.Kind, e.Case = KindAuthConfig, CaseInvalidTemplate
		v = verdict{event: EventAuthConfigError, closeSession: true}
	case errors.As(o.err, &rerr) && secretUnreadable(o.err):
		e.Kind, e.Case, e.Ref = KindAuthConfig, CaseSecretUnreadable, refName(rerr.Ref)
		v = verdict{event: EventAuthConfigError, closeSession: true}
	case errors.As(o.err, &rerr) && errors.Is(o.err, config.ErrNotFound):
		e.Kind, e.Ref = KindMissingValue, refName(rerr.Ref)
		switch rerr.Ref.Kind {
		case config.RefSecret:
			e.Case = CaseSecret
		case config.RefEnv:
			e.Case = CaseEnv
		}
		v = verdict{event: EventAuthConfigError, closeSession: true}
	case o.declined:
		e.Kind = KindInteractiveInput
		v = verdict{event: EventSynced}
	case o.phase == phaseUse && o.ctxErr != nil && o.timedOut:
		e.Kind = KindTimeout
		v = verdict{}
	case o.phase == phaseUse && o.ctxErr != nil:
		// The caller's context error, so errors.Is(err, context.Canceled)
		// holds.
		e.Kind, e.Err = KindCanceled, o.ctxErr
		v = verdict{}
	case o.phase == phaseUse && isProtocolError(o.err):
		e.Kind = KindRejected
		v = verdict{event: EventSynced}
	default:
		e.Kind, e.Case = KindUnreachable, unreachableCase(o)
		v = verdict{event: EventTransportError, closeSession: true}
	}
	if p, ok := asProviderCoder(o.err); ok {
		e.ProviderCode = p.AuthProviderCode()
	}
	v.err, v.reason = e, e.detail()
	return v
}

// secretUnreadable reports whether err says a stored secret exists but
// can't be opened (wrong master key, tampered row, or a sealed format this
// build doesn't know). Retrying can't help; the user must store the secret
// again. upstream may import secrets (design §2), so it matches the
// sentinels the resolver wraps.
func secretUnreadable(err error) bool {
	return errors.Is(err, secrets.ErrOpen) || errors.Is(err, secrets.ErrUnknownVersion)
}

// refName is a reference as Error.Ref holds it: "<kind>:<name>".
func refName(r config.Ref) string { return string(r.Kind) + ":" + r.Name }

// unreachableCase is the Case of an unreachable outcome.
func unreachableCase(o outcome) Case {
	if c := authCase(o.err); c != "" {
		return c
	}
	switch {
	case errors.Is(o.err, errConnectTimeout):
		return CaseConnectTimeout
	case errors.Is(o.err, errSpawn):
		return CaseSpawnFailed
	case errors.Is(o.err, syscall.ECONNREFUSED):
		return CaseConnectRefused
	case o.phase == phaseConnect && o.ctxErr != nil && o.timedOut:
		return CaseConnectTimeout
	case o.phase == phaseConnect && o.ctxErr != nil:
		return CaseConnectCanceled
	}
	return ""
}

// authCaser is implemented by every error auth returns at its seam; the
// value is auth's Case. upstream can't import auth (design §2), so it
// matches the behaviour, which errors.As finds through net/http's
// *url.Error.
type authCaser interface {
	AuthCase() string
}

// needsAuther is implemented by auth's needs_auth errors only.
type needsAuther interface {
	NeedsAuth() (link string, stepUp bool)
}

// authConfiger is implemented by every auth error; it is true for auth's
// config errors.
type authConfiger interface {
	AuthConfig() bool
}

// providerCoder is implemented by auth errors that pass on the
// authorization server's raw error code.
type providerCoder interface {
	AuthProviderCode() string
}

func asProviderCoder(err error) (providerCoder, bool) {
	var p providerCoder
	ok := errors.As(err, &p)
	return p, ok
}

// authCase translates the AuthCase() of an auth error in err's chain into
// upstream's vocabulary. Every value auth defines is listed. Auth's
// transport and malformed cases become CaseAuthServer, and its internal
// cases CaseAuthInternal. A value this table doesn't know, or an error
// without AuthCase(), gives the empty Case.
func authCase(err error) Case {
	var ac authCaser
	if !errors.As(err, &ac) {
		return ""
	}
	switch ac.AuthCase() {
	// needs_auth
	case "no_credential":
		return CaseNoCredential
	case "url_changed":
		return CaseURLChanged
	case "credential_unreadable":
		return CaseCredentialUnreadable
	case "refresh_failed":
		return CaseRefreshFailed
	case "token_revoked":
		return CaseTokenRevoked
	case "provider_error":
		return CaseProviderError
	case "token_rejected":
		return CaseTokenRejected
	case "step_up":
		return CaseStepUp
	case "registration_expired":
		return CaseRegistrationExpired
	// config
	case "client_rejected":
		return CaseClientRejected
	case "issuer_mismatch":
		return CaseIssuerMismatch
	case "no_registration":
		return CaseNoRegistration
	case "registration_rejected":
		return CaseRegistrationRejected
	case "unresolved_value":
		return CaseUnresolvedValue
	case "invalid_url":
		return CaseInvalidURL
	case "no_authorization_server":
		return CaseNoAuthorizationServer
	case "no_metadata":
		return CaseNoMetadata
	// unreachable, malformed
	case "transport", "malformed_response", "unexpected_status":
		return CaseAuthServer
	case "provider_unavailable":
		return CaseProviderUnavailable
	// internal
	case "store", "not_replayable":
		return CaseAuthInternal
	}
	return ""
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

// contextOutcome fills in o's context fields from ctx, the context the
// connect or use ran under.
func contextOutcome(ctx context.Context, o outcome) outcome {
	o.ctxErr = ctx.Err()
	o.timedOut = o.ctxErr != nil && errors.Is(context.Cause(ctx), errUseTimeout)
	return o
}

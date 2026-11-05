package upstream

import (
	"cmp"
	"strings"

	"github.com/atomicpages/wayfindr/internal/config"
)

// Advice is upstream's user-facing reading of one of its errors (GLOSSARY:
// Advice): what went wrong, the action that fixes it, and the link that
// starts the auth flow when there is one. Presenters render it as is.
type Advice struct {
	Summary string
	Action  string
	Link    string
}

// Advise says what e means to the user and how to fix it. The advice for
// e's Kind applies unless e's Case has its own. Both switches are
// exhaustive (the exhaustive linter enforces it), so a new Kind or Case
// cannot ship without advice.
func Advise(e *Error) Advice {
	if e == nil {
		return Advice{}
	}
	a := Advice{Link: e.Link}
	a.Summary, a.Action = kindAdvice(e)
	if s, act := caseAdvice(e); s != "" {
		a.Summary, a.Action = s, act
	}
	return a
}

// Advice says what s's state means to the user and how to fix it. It is
// the only reading of a connector's state: the status a user reads and the
// search results an agent reads both render it as is.
//
// A ready connector has none. A connector put in its state by an error
// gets that error's advice, Link included. A state entered without one
// reads as the Kind that state stands for (needs_auth, auth_config,
// unreachable), and starting has its own wording. It never shows Reason,
// which is for logs.
func (s ConnectorStatus) Advice() Advice {
	kind := s.Kind
	switch s.State {
	case StateReady:
		return Advice{}
	case StateStarting:
		return Advice{Summary: "The connector is still connecting.", Action: "Try again in a moment."}
	case StateNeedsAuth:
		kind = cmp.Or(kind, KindNeedsAuth)
	case StateAuthError:
		kind = cmp.Or(kind, KindAuthConfig)
	case StateUnreachable:
		kind = cmp.Or(kind, KindUnreachable)
	}
	return Advise(&Error{
		Connector: s.Connector, Kind: kind, Case: s.Case, Ref: s.Ref,
		ProviderCode: s.ProviderCode, Link: s.Link,
	})
}

const (
	adviseReauth = "Open the link to authorize the connector again."
	adviseRetry  = "Wayfindr reconnects on the next call."
)

// kindAdvice is the advice every error of e's Kind gets.
func kindAdvice(e *Error) (summary, action string) {
	switch e.Kind {
	case KindUnknownConnector:
		return "No connector is called " + e.Connector + ", or it was just removed.",
			"Check the connector name with `wayfindr status`."
	case KindNeedsAuth:
		return "The connector needs to be authorized.", "Open the link to authorize it."
	case KindAuthConfig:
		return "The connector's auth cannot work as configured.", "Fix the connector's config; the daemon log has the details."
	case KindMissingValue:
		return "The connector's config refers to " + e.Ref + ", which is not set.",
			"Set it, or fix the reference in the connector's config."
	case KindInteractiveInput:
		return "This tool requires interactive input, which Wayfindr does not support yet.",
			"Use another tool, or run this one in a client connected to the upstream directly."
	case KindTimeout:
		return "The call outlasted the connector's timeout.",
			"Try again, or raise timeout in the connector's config if the tool is slow."
	case KindCanceled:
		return "The call was cancelled before the upstream answered.", "Try again."
	case KindRejected:
		return "The upstream refused the request.", "Check the tool name and its arguments against the tool's schema."
	case KindUnreachable:
		return "The upstream cannot be reached.", "Check that it is running and the network. " + adviseRetry
	}
	return "", "" // not a Kind constant
}

// caseAdvice is the advice for e's Case where it says more than its
// Kind's; empty when it doesn't.
func caseAdvice(e *Error) (summary, action string) {
	switch e.Case {
	case CaseNoCredential:
		return "The connector has not been authorized yet.", "Open the link to authorize it."
	case CaseURLChanged:
		return "The connector's URL changed since it was authorized, so its token is not sent to the new URL.",
			"Open the link to authorize it for the new URL."
	case CaseCredentialUnreadable:
		return "The stored credential cannot be read, for example because the master key changed.", adviseReauth
	case CaseRefreshFailed:
		return "The connector's token expired and cannot be refreshed.", adviseReauth
	case CaseTokenRevoked:
		return "The authorization server revoked or expired the connector's grant" + e.providerCode() + ".", adviseReauth
	case CaseProviderError:
		return "The authorization server refused the token with an error Wayfindr does not recognise" + e.providerCode() + ".",
			adviseReauth + " If that fails too, look the provider code up in the provider's documentation."
	case CaseTokenRejected:
		return "The upstream rejected a freshly refreshed token.", adviseReauth
	case CaseStepUp:
		return "The upstream needs scopes the connector was not granted.",
			"Open the link to authorize the connector with the larger set of scopes."
	case CaseRegistrationExpired:
		return "The authorization server no longer accepts Wayfindr's registered OAuth client.",
			"Open the link to authorize the connector again; Wayfindr registers a new client."
	case CaseClientRejected:
		return "The authorization server rejected the configured OAuth client" + e.providerCode() + ".",
			"Check client_id and client_secret in the connector's [auth] table."
	case CaseIssuerMismatch:
		return "The authorization server's metadata names a different issuer than the one it was found for.",
			"Check authorization_server in the connector's [auth] table."
	case CaseNoRegistration, CaseRegistrationRejected:
		return "Wayfindr has no OAuth client to authorize with" + e.providerCode() + ".",
			"Register an app with the provider and set client_id (and client_secret) in the connector's [auth] table."
	case CaseUnresolvedValue:
		return "A ${…} reference in the connector's auth setup cannot be resolved.",
			"Set the missing secret or environment variable, or fix the reference."
	case CaseInvalidURL:
		return "A URL in the connector's auth setup is not an absolute URL.",
			"Fix url, authorization_server, or token_endpoint in the connector's config."
	case CaseNoAuthorizationServer, CaseNoMetadata:
		return "Wayfindr cannot find the connector's authorization server endpoints.",
			"Set authorization_endpoint and token_endpoint in the connector's [auth] table."
	case CaseInvalidTemplate:
		return "A ${…} reference in the connector's config is malformed.",
			"Write references as ${secret:name} or ${env:NAME}."
	case CaseSecretUnreadable:
		return "The connector's config refers to " + e.Ref + ", but the stored secret cannot be decrypted, likely because the master key changed.",
			"Store it again with `wayfindr secret set " + strings.TrimPrefix(e.Ref, string(config.RefSecret)+":") + "`."
	case CaseSecret:
		return "The connector's config refers to " + e.Ref + ", but no such secret is stored.",
			"Store the secret, or fix the reference in the connector's config."
	case CaseEnv:
		return "The connector's config refers to " + e.Ref + ", but the daemon's environment does not set it.",
			"Set the variable in the daemon's environment and restart it, or fix the reference."
	case CaseConnectRefused:
		return "The upstream refused the connection.", "Check that the server is running at the connector's url. " + adviseRetry
	case CaseConnectTimeout:
		return "The upstream did not answer the connect in time.", "Check that it is up and not overloaded. " + adviseRetry
	case CaseConnectCanceled:
		return "The call was cancelled while Wayfindr was still connecting to the upstream.", "Try again."
	case CaseSpawnFailed:
		return "The connector's command could not be started.",
			"Check command in the connector's config: it must exist and be executable on the daemon's PATH."
	case CaseAuthServer:
		return "The connector's authorization server cannot be reached or sent an unusable answer.",
			"Check the network and the provider's status. " + adviseRetry
	case CaseProviderUnavailable:
		return "The authorization server is temporarily unavailable or rate limiting" + e.providerCode() + ".",
			"Wait a moment and try again."
	case CaseAuthInternal:
		return "Wayfindr's credential handling failed for this call.", "Try again; if it persists, check the daemon log."
	}
	return "", "" // no Case, or not a Case constant
}

// providerCode is " (provider code X)", or "" when there is none.
func (e *Error) providerCode() string {
	if e.ProviderCode == "" {
		return ""
	}
	return " (provider code " + e.ProviderCode + ")"
}

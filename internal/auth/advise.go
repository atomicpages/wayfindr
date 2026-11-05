package auth

// Advice is auth's user-facing reading of one of its errors (GLOSSARY:
// Advice): what went wrong, the action that fixes it, and the link that
// starts the auth flow when there is one. Presenters render it as is.
type Advice struct {
	Summary string
	Action  string
	Link    string
}

// Advise says what e means to the user and how to fix it. Its switch on
// [Case] is exhaustive (the exhaustive linter enforces it), so a new Case
// cannot ship without advice.
func Advise(e *Error) Advice {
	if e == nil {
		return Advice{}
	}
	const (
		reauth   = "Open the link to authorize the connector again."
		register = "Register an app with the provider and set client_id (and client_secret) in the connector's [auth] table."
		retry    = "Wayfindr tries again on the next call."
	)
	a := Advice{Link: e.Link}
	switch e.Case {
	case CaseNoCredential:
		a.Summary, a.Action = "The connector has not been authorized yet.", "Open the link to authorize it."
	case CaseURLChanged:
		a.Summary = "The connector's URL changed since it was authorized, so its token is not sent to the new URL."
		a.Action = "Open the link to authorize it for the new URL."
	case CaseCredentialUnreadable:
		a.Summary, a.Action = "The stored credential cannot be read, for example because the master key changed.", reauth
	case CaseRefreshFailed:
		a.Summary, a.Action = "The connector's token expired and cannot be refreshed.", reauth
	case CaseTokenRevoked:
		a.Summary, a.Action = "The authorization server revoked or expired the connector's grant"+e.providerCode()+".", reauth
	case CaseProviderError:
		a.Summary = "The authorization server refused the token with an error Wayfindr does not recognise" + e.providerCode() + "."
		a.Action = reauth + " If that fails too, look the provider code up in the provider's documentation."
	case CaseTokenRejected:
		a.Summary, a.Action = "The upstream rejected a freshly refreshed token.", reauth
	case CaseStepUp:
		a.Summary = "The upstream needs scopes the connector was not granted."
		a.Action = "Open the link to authorize the connector with the larger set of scopes."
	case CaseRegistrationExpired:
		a.Summary = "The authorization server no longer accepts the OAuth client Wayfindr registered for this connector" +
			e.providerCode() + "."
		a.Action = reauth + " Wayfindr registers a new client."
	case CaseAuthorizationDenied:
		a.Summary = "The authorization was not granted" + e.providerCode() + "."
		a.Action = "Open the link to try again, and allow access on the provider's page."
	case CaseFlowExpired:
		a.Summary = "The authorization expired: it was not completed within 10 minutes."
		a.Action = "Open the link to start it again."
	case CaseFlowCancelled:
		a.Summary = "The authorization was cancelled: the connector's credential was revoked, " +
			"or its URL changed or it was removed from the config, while it was in progress."
		a.Action = "Open the link to start it again."
	case CaseClientRejected:
		a.Summary = "The authorization server rejected the configured OAuth client" + e.providerCode() + "."
		a.Action = "Check client_id and client_secret in the connector's [auth] table."
	case CaseIssuerMismatch:
		a.Summary = "The authorization server's metadata names a different issuer than the one it was found for."
		a.Action = "Check authorization_server in the connector's [auth] table. " +
			"Set validate_issuer = false only if you trust this server."
	case CaseNoRegistration:
		a.Summary = "There is no OAuth client to authorize with: no client_id is configured, and the authorization server " +
			"supports neither client ID metadata documents nor dynamic client registration."
		a.Action = register
	case CaseRegistrationRejected:
		a.Summary = "The authorization server rejected dynamic client registration" + e.providerCode() + "."
		a.Action = register
	case CaseUnresolvedValue:
		a.Summary = "A ${…} reference in the connector's url or client_secret cannot be resolved."
		a.Action = "Set the missing secret or environment variable, or fix the reference."
	case CaseInvalidURL:
		a.Summary = "A URL in the connector's auth setup is not an absolute URL."
		a.Action = "Fix url, authorization_server, or token_endpoint in the connector's config."
	case CaseNoAuthorizationServer:
		a.Summary = "The connector's protected resource metadata names no authorization server."
		a.Action = "Set authorization_server, or authorization_endpoint and token_endpoint, in the connector's [auth] table."
	case CaseNoMetadata:
		a.Summary = "The authorization server publishes no metadata."
		a.Action = "Set authorization_endpoint and token_endpoint in the connector's [auth] table."
	case CasePKCEUnsupported:
		a.Summary = "The authorization server does not advertise PKCE (S256), which Wayfindr requires " +
			"for a connector without a client_id."
		a.Action = register
	case CaseTransport:
		a.Summary, a.Action = "The authorization server cannot be reached.", "Check the network. "+retry
	case CaseProviderUnavailable:
		a.Summary = "The authorization server is temporarily unavailable or rate limiting Wayfindr" + e.providerCode() + "."
		a.Action = "Try again later. " + retry
	case CaseMalformedResponse:
		a.Summary = "The authorization server sent a response Wayfindr cannot read."
		a.Action = retry + " If it persists, report it with the daemon log."
	case CaseUnexpectedStatus:
		a.Summary = "The authorization server answered with an unexpected HTTP status."
		a.Action = retry + " If it persists, check the provider's status."
	case CaseStore:
		a.Summary = "Wayfindr could not read or write its credential store."
		a.Action = "Check the daemon log and the disk the store is on."
	case CaseNotReplayable:
		a.Summary = "The upstream rejected the token and the request could not be sent again. The token has been refreshed."
		a.Action = "Retry the call."
	}
	return a
}

// providerCode is " (provider code X)", or "" when there is none.
func (e *Error) providerCode() string {
	if e.ProviderCode == "" {
		return ""
	}
	return " (provider code " + e.ProviderCode + ")"
}

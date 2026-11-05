package fakeas

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// oauthError is an RFC 6749 §5.2 error response.
type oauthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// slackError is a Slack Web API error response, sent with HTTP 200.
type slackError struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func newSecret(prefix string) string { return prefix + "-" + rand.Text() }

func (s *Server) servePRM(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Resource               string   `json:"resource"`
		AuthorizationServers   []string `json:"authorization_servers"`
		ScopesSupported        []string `json:"scopes_supported,omitempty"`
		BearerMethodsSupported []string `json:"bearer_methods_supported"`
	}{s.ResourceURL, []string{s.Issuer}, s.cfg.scopesSupported, []string{"header"}})
}

func (s *Server) serveMetadata(w http.ResponseWriter, _ *http.Request) {
	meta := struct {
		Issuer                 string   `json:"issuer"`
		AuthorizationEndpoint  string   `json:"authorization_endpoint"`
		TokenEndpoint          string   `json:"token_endpoint"`
		RegistrationEndpoint   string   `json:"registration_endpoint,omitempty"`
		ScopesSupported        []string `json:"scopes_supported,omitempty"`
		ResponseTypesSupported []string `json:"response_types_supported"`
		GrantTypesSupported    []string `json:"grant_types_supported"`
		TokenAuthMethods       []string `json:"token_endpoint_auth_methods_supported"`
		CodeChallengeMethods   []string `json:"code_challenge_methods_supported,omitempty"`
		CIMDSupported          bool     `json:"client_id_metadata_document_supported,omitempty"`
		IssParameterSupported  bool     `json:"authorization_response_iss_parameter_supported"`
	}{
		Issuer:                 s.MetadataIssuer,
		AuthorizationEndpoint:  s.AuthorizationEndpoint,
		TokenEndpoint:          s.TokenEndpoint,
		RegistrationEndpoint:   s.RegistrationEndpoint,
		ScopesSupported:        s.cfg.scopesSupported,
		ResponseTypesSupported: []string{"code"},
		GrantTypesSupported:    []string{"authorization_code", "refresh_token"},
		TokenAuthMethods:       []string{"client_secret_basic", "client_secret_post", "none"},
		CIMDSupported:          s.cfg.cimd,
		IssParameterSupported:  true,
	}
	if !s.cfg.noPKCE {
		meta.CodeChallengeMethods = []string{"S256"}
	}
	writeJSON(w, http.StatusOK, meta)
}

// serveRegister is RFC 7591 DCR.
func (s *Server) serveRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
		GrantTypes              []string `json:"grant_types,omitempty"`
		ResponseTypes           []string `json:"response_types,omitempty"`
		ClientName              string   `json:"client_name,omitempty"`
		Scope                   string   `json:"scope,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, oauthError{"invalid_client_metadata", "body is not JSON"})
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, oauthError{"invalid_redirect_uri", "redirect_uris is required"})
		return
	}
	if req.TokenEndpointAuthMethod == "" {
		req.TokenEndpointAuthMethod = "client_secret_basic"
	}
	c := Client{ID: newSecret("client"), RedirectURIs: req.RedirectURIs, Name: req.ClientName}
	if req.TokenEndpointAuthMethod != "none" {
		c.Secret = newSecret("secret")
	}
	s.mu.Lock()
	s.addClient(c)
	s.mu.Unlock()

	resp := map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        time.Now().Unix(),
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": req.TokenEndpointAuthMethod,
	}
	if c.Secret != "" {
		resp["client_secret"] = c.Secret
		resp["client_secret_expires_at"] = 0
	}
	for k, v := range map[string]string{"client_name": req.ClientName, "scope": req.Scope} {
		if v != "" {
			resp[k] = v
		}
	}
	if len(req.GrantTypes) > 0 {
		resp["grant_types"] = req.GrantTypes
	}
	if len(req.ResponseTypes) > 0 {
		resp["response_types"] = req.ResponseTypes
	}
	writeJSON(w, http.StatusCreated, resp)
}

// lookupClient finds a registered client, or with CIMD on, treats an https
// URL as a public client. s.mu must be held.
func (s *Server) lookupClient(id string) (Client, bool) {
	if c, ok := s.clients[id]; ok {
		return *c, true
	}
	if s.cfg.cimd && strings.HasPrefix(id, "https://") {
		return Client{ID: id}, true
	}
	return Client{}, false
}

// serveAuthorize validates an authorization request and redirects straight
// back, as if the user consented.
func (s *Server) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.lookupClient(q.Get("client_id"))
	if !ok {
		http.Error(w, "invalid_client: unknown client_id", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(c.RedirectURIs) == 1 {
		redirect = c.RedirectURIs[0]
	}
	// A CIMD client's redirect URIs live in a document the fake doesn't fetch.
	if redirect == "" || (len(c.RedirectURIs) > 0 && !slices.Contains(c.RedirectURIs, redirect)) {
		http.Error(w, "invalid_request: redirect_uri is not registered", http.StatusBadRequest)
		return
	}
	target, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "invalid_request: bad redirect_uri", http.StatusBadRequest)
		return
	}

	a := Authorization{
		ClientID:            c.ID,
		RedirectURI:         redirect,
		Scope:               q.Get("scope"),
		Resource:            q.Get("resource"),
		State:               q.Get("state"),
		CodeChallengeMethod: q.Get("code_challenge_method"),
	}
	challenge := q.Get("code_challenge")
	switch {
	case q.Get("response_type") != "code":
		a.Error = "unsupported_response_type"
	case challenge == "" && !s.cfg.noPKCE:
		a.Error = "invalid_request" // PKCE required
	case challenge != "" && a.CodeChallengeMethod != "S256":
		a.Error = "invalid_request" // only S256 is supported
	case a.Resource != "" && a.Resource != s.ResourceURL:
		a.Error = "invalid_target"
	}
	s.authorizations = append(s.authorizations, a)

	params := target.Query()
	if a.Error != "" {
		params.Set("error", a.Error)
	} else {
		code := newSecret("code")
		s.codes[code] = &grant{
			clientID: c.ID, redirectURI: redirect, scope: a.Scope,
			resource: a.Resource, challenge: challenge,
		}
		params.Set("code", code)
	}
	if a.State != "" {
		params.Set("state", a.State)
	}
	params.Set("iss", s.MetadataIssuer)
	target.RawQuery = params.Encode()
	// The target is a redirect URI registered for the client, checked above.
	http.Redirect(w, r, target.String(), http.StatusFound) //nolint:gosec // G710: see above

}

// clientAuth authenticates the token request with client_secret_basic,
// client_secret_post, or none.
func (s *Server) clientAuth(r *http.Request) (Client, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 §2.3.1: both are form-urlencoded inside Basic.
		var err1, err2 error
		id, err1 = url.QueryUnescape(id)
		secret, err2 = url.QueryUnescape(secret)
		if err1 != nil || err2 != nil {
			return Client{}, false
		}
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	c, ok := s.lookupClient(id)
	if !ok || c.Secret != secret {
		return Client{ID: id}, false
	}
	return c, true
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Server) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, oauthError{"invalid_request", "bad form body"})
		return
	}
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()

	tr := TokenRequest{GrantType: f.Get("grant_type"), Resource: f.Get("resource"), Scope: f.Get("scope")}
	fail := func(status int, code, desc string) {
		tr.Error = code
		s.tokenRequests = append(s.tokenRequests, tr)
		switch {
		case s.cfg.slackErrors:
			writeJSON(w, http.StatusOK, slackError{OK: false, Error: code})
		case s.cfg.tokenErrorStatus != 0:
			writeJSON(w, s.cfg.tokenErrorStatus, oauthError{code, desc})
		default:
			writeJSON(w, status, oauthError{code, desc})
		}
	}
	c, ok := s.clientAuth(r)
	tr.ClientID = c.ID
	if s.failCode != "" {
		fail(http.StatusBadRequest, s.failCode, "")
		return
	}
	if !ok {
		fail(http.StatusUnauthorized, "invalid_client", "client authentication failed")
		return
	}
	if tr.Resource != "" && tr.Resource != s.ResourceURL {
		fail(http.StatusBadRequest, "invalid_target", "unknown resource")
		return
	}

	var g *grant
	refreshToken := ""
	switch tr.GrantType {
	case "authorization_code":
		code := f.Get("code")
		g = s.codes[code]
		delete(s.codes, code) // single use, even on failure
		switch {
		case g == nil || g.clientID != c.ID:
			fail(http.StatusBadRequest, "invalid_grant", "unknown or used code")
			return
		case f.Get("redirect_uri") != g.redirectURI:
			fail(http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
			return
		case g.challenge != "" && s256(f.Get("code_verifier")) != g.challenge:
			fail(http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
			return
		}
		refreshToken = newSecret("rt")
		s.refresh[refreshToken] = g
	case "refresh_token":
		refreshToken = f.Get("refresh_token")
		g = s.refresh[refreshToken]
		if g == nil || g.clientID != c.ID {
			fail(http.StatusBadRequest, "invalid_grant", "unknown, rotated, or revoked refresh token")
			return
		}
		if s.cfg.rotateRefresh {
			delete(s.refresh, refreshToken)
			refreshToken = newSecret("rt")
			s.refresh[refreshToken] = g
		}
	default:
		fail(http.StatusBadRequest, "unsupported_grant_type", "")
		return
	}

	s.tokenRequests = append(s.tokenRequests, tr)
	at := newSecret("at")
	s.access[at] = &accessToken{scope: g.scope, expiry: time.Now().Add(s.cfg.lifetime)}
	resp := map[string]any{
		"access_token":  at,
		"token_type":    "Bearer",
		"expires_in":    int(s.cfg.lifetime.Seconds()),
		"refresh_token": refreshToken,
	}
	if g.scope != "" {
		resp["scope"] = g.scope
	}
	if s.cfg.slackErrors {
		resp["ok"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// serveResource is the protected fake MCP resource.
func (s *Server) serveResource(w http.ResponseWriter, r *http.Request) {
	token, hasToken := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	at, ok := s.access[token]
	valid := hasToken && ok && time.Now().Before(at.expiry)
	var granted []string
	if valid {
		granted = strings.Fields(at.scope)
	}
	s.mu.Unlock()

	if !valid {
		var params [][2]string
		if hasToken {
			params = append(params, [2]string{"error", "invalid_token"})
		}
		if len(s.cfg.challengeScope) > 0 {
			params = append(params, [2]string{"scope", strings.Join(s.cfg.challengeScope, " ")})
		}
		s.challenge(w, http.StatusUnauthorized, params)
		return
	}
	for _, need := range s.cfg.requiredScopes {
		if !slices.Contains(granted, need) {
			s.challenge(w, http.StatusForbidden, [][2]string{
				{"error", "insufficient_scope"},
				{"scope", strings.Join(s.cfg.requiredScopes, " ")},
			})
			return
		}
	}
	s.cfg.resource.ServeHTTP(w, r)
}

// challenge writes status with a Bearer WWW-Authenticate challenge (RFC 6750
// §3, RFC 9728 §5.1).
func (s *Server) challenge(w http.ResponseWriter, status int, params [][2]string) {
	if s.cfg.challengeMetadata && s.PRMURL != "" {
		params = append(params, [2]string{"resource_metadata", s.PRMURL})
	}
	h := "Bearer"
	for i, p := range params {
		sep := ", "
		if i == 0 {
			sep = " "
		}
		h += sep + p[0] + `="` + p[1] + `"`
	}
	w.Header().Set("WWW-Authenticate", h)
	http.Error(w, http.StatusText(status), status)
}

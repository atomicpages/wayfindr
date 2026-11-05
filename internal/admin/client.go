package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxErrorBody bounds how much of an error response Client reads to show.
const maxErrorBody = 4 << 10

// Client calls the admin API: one method per endpoint, so its callers never
// build a path or a body.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient returns a Client for the daemon at baseURL (such as
// "http://127.0.0.1:7777") that presents token as a bearer; an empty token
// sends none. hc nil means http.DefaultClient.
func NewClient(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{base: strings.TrimSuffix(baseURL, "/"), token: token, http: hc}
}

// Status calls GET /admin/status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, pathStatus, nil, &s)
	return s, err
}

// PutSecret calls PUT /admin/secrets/{name}: it stores value as secret name
// and reports the connectors that were waiting on it. It returns once each
// of their reconnects has settled.
func (c *Client) PutSecret(ctx context.Context, name, value string) (SecretSet, error) {
	var res SecretSet
	err := c.do(ctx, http.MethodPut, pathSecrets+url.PathEscape(name), SecretValue{Value: value}, &res)
	return res, err
}

// StartAuth calls POST /admin/auth/{connector}: it starts the connector's
// auth flow and returns the URL to open.
func (c *Client) StartAuth(ctx context.Context, connector string) (AuthFlow, error) {
	var f AuthFlow
	err := c.do(ctx, http.MethodPost, pathAuth+url.PathEscape(connector), nil, &f)
	return f, err
}

// WaitAuth calls GET /admin/auth/flows/{id}?wait=: it reports the flow once
// it has ended, or as pending after wait (at most MaxFlowWait).
func (c *Client) WaitAuth(ctx context.Context, id string, wait time.Duration) (AuthFlowStatus, error) {
	var s AuthFlowStatus
	err := c.do(ctx, http.MethodGet, pathFlows+url.PathEscape(id)+"?wait="+wait.String(), nil, &s)
	return s, err
}

// Revoke calls DELETE /admin/credentials/{connector}: it deletes the
// connector's stored credential and returns once the connector has
// settled in needs_auth. A connector with no credential is an error with
// status 404.
func (c *Client) Revoke(ctx context.Context, connector string) (Revoked, error) {
	var r Revoked
	err := c.do(ctx, http.MethodDelete, pathCreds+url.PathEscape(connector), nil, &r)
	return r, err
}

// do sends method path with in, if not nil, as its JSON body, and decodes a
// 2xx response's JSON body into out. A transport error is wrapped, so a
// caller can tell a failed dial (*net.OpError) from the rest. A non-2xx
// response becomes an error with the status and the daemon's message. ctx
// bounds the whole call, long polls included.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("admin API %s %s: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("admin API %s %s: %w", method, path, err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("admin API %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return fmt.Errorf("admin API %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("admin API %s %s: decode response: %w", method, path, err)
	}
	return nil
}

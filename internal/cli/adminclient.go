package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/paths"
)

// maxErrorBody bounds how much of an error response the CLI reads to show.
const maxErrorBody = 4 << 10

// adminClient calls the running daemon's admin API (design §7.7): it
// addresses the daemon at the config's listen address and presents the
// client token as a bearer. Every command that talks to the admin API
// builds one with newAdminClient.
type adminClient struct {
	listen string
	token  string
	http   *http.Client
}

// newAdminClient reads the config and the client token from host.
func newAdminClient(ctx context.Context, host Host) (*adminClient, error) {
	p, err := paths.Resolve(host.Env)
	if err != nil {
		return nil, err
	}
	// Only the listen address: a config the daemon rejects must not stop
	// `wayfindr status` from showing why.
	listen, err := config.ListenAddress(p.ConfigFile)
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
		return nil, err
	}
	if err != nil {
		return nil, unreadableListen(ctx, host, p.ConfigFile, err)
	}
	token, err := clienttoken.Read(ctx, host.Env, p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("client token: %w: run `wayfindr init` first", err)
	}
	if err != nil {
		return nil, fmt.Errorf("client token: %w", err)
	}
	return &adminClient{listen: listen, token: token, http: &http.Client{}}, nil
}

// unreadableListen explains a config file whose listen address can't be
// read (a TOML syntax error, or a malformed [server].listen). A daemon may
// still be running its last good config, so when one answers /healthz on
// the default address, the error says so.
func unreadableListen(ctx context.Context, host Host, path string, err error) error {
	advice := "Fix the config file " + path + "."
	if daemonAnswers(ctx, host, config.DefaultListen) {
		advice = fmt.Sprintf("The daemon is still running on %s with its last good config. %s", config.DefaultListen, advice)
	}
	return fmt.Errorf("%w\n%s", err, advice)
}

// healthzTimeout bounds the /healthz probe.
const healthzTimeout = 2 * time.Second

// daemonAnswers reports whether something answers GET /healthz with 200 on
// listen, dialing through host.Dial when set.
func daemonAnswers(ctx context.Context, host Host, listen string) bool {
	ctx, cancel := context.WithTimeout(ctx, healthzTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listen+"/healthz", nil)
	if err != nil {
		return false
	}
	client := &http.Client{}
	if host.Dial != nil {
		client.Transport = &http.Transport{DialContext: host.Dial}
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// errDaemonNotRunning means nothing accepted a connection on the listen
// address.
var errDaemonNotRunning = errors.New("daemon is not running")

// do sends method path (such as "/admin/status") with body, if any, as
// JSON, and decodes a 2xx response's JSON body into out, unless out is nil.
// It returns an error wrapping errDaemonNotRunning when the daemon can't be
// reached, and one carrying the status and the daemon's message for a
// non-2xx response. ctx bounds the whole call, long polls included.
func (c *adminClient) do(ctx context.Context, method, path string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.listen+path, body)
	if err != nil {
		return fmt.Errorf("admin API %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("%w on %s: start it with `wayfindr serve`, or run it as a service with `wayfindr service install`",
			errDaemonNotRunning, c.listen)
	}
	if err != nil {
		return fmt.Errorf("admin API %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return fmt.Errorf("admin API %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("admin API %s %s: decode response: %w", method, path, err)
	}
	return nil
}

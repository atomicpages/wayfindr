package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/paths"
)

// adminDaemon is the running daemon as the CLI finds it: the admin client
// at the config's listen address, presenting the client token as a bearer
// (design §7.7). Every command that talks to the admin API finds it with
// findDaemon, calls a Client method, and passes the error to explain.
type adminDaemon struct {
	listen string
	*admin.Client
}

// findDaemon reads the config's listen address and the client token from
// host.
func findDaemon(ctx context.Context, host Host) (*adminDaemon, error) {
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
	return &adminDaemon{listen: listen, Client: admin.NewClient("http://"+listen, token, &http.Client{})}, nil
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

// explain turns a Client error from a failed dial into one wrapping
// errDaemonNotRunning that says how to start the daemon; other errors pass
// through.
func (d *adminDaemon) explain(err error) error {
	if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("%w on %s: start it with `wayfindr serve`, or run it as a service with `wayfindr service install`",
			errDaemonNotRunning, d.listen)
	}
	return err
}

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

const (
	// authStartTimeout bounds POST /admin/auth/{connector}: discovery and,
	// for a new connector, client registration.
	authStartTimeout = 60 * time.Second
	// authPollWait is the long-poll's ?wait=.
	authPollWait = 30 * time.Second
	// authGrace is how long past the flow's expiry the command keeps
	// polling: the daemon reports the expiry itself, and a done flow waits
	// for the connector's reconnect.
	authGrace = 90 * time.Second
	// revokeTimeout bounds DELETE /admin/credentials/{connector}, which
	// waits for the connector's reconnect.
	revokeTimeout = 90 * time.Second
)

func newAuthCmd(host Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth <connector>",
		Short: "Authorize an OAuth connector in the browser",
		Long: `Start the connector's OAuth authorization: print its URL, open it in the
browser, and wait until the browser comes back to the daemon, the token is
stored, and the connector has reconnected.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAuth(cmd.Context(), host, cmd.OutOrStdout(), cmd.ErrOrStderr(), args[0])
		},
	}
	cmd.AddCommand(newRevokeCmd(host))
	return cmd
}

func newRevokeCmd(host Host) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <connector>",
		Short: "Delete a connector's stored OAuth credential",
		Long: `Delete the connector's stored OAuth token and the client Wayfindr registered
for it, and cancel its authorizations in progress. The connector then needs
auth again. This also removes the orphaned credential of a connector no
longer in the config. Nothing is sent to the authorization server.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRevoke(cmd.Context(), host, cmd.OutOrStdout(), args[0])
		},
	}
}

func runRevoke(ctx context.Context, host Host, stdout io.Writer, connector string) error {
	d, err := findDaemon(ctx, host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, revokeTimeout)
	defer cancel()
	r, err := d.Revoke(ctx, connector)
	if err != nil {
		return d.explain(err)
	}
	var b bytes.Buffer
	if r.Result == nil {
		fmt.Fprintf(&b, "Revoked the credential of %s, which is no longer configured.\n", connector)
	} else {
		fmt.Fprintf(&b, "Revoked the credential of %s.\n", connector)
		renderConnector(&b, *r.Result)
	}
	_, err = stdout.Write(b.Bytes())
	return err
}

func runAuth(ctx context.Context, host Host, stdout, stderr io.Writer, connector string) error {
	d, err := findDaemon(ctx, host)
	if err != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, authStartTimeout)
	f, err := d.StartAuth(sctx, connector)
	cancel()
	if err != nil {
		return d.explain(err)
	}
	if _, err := fmt.Fprintf(stdout, "Open this URL to authorize %s:\n  %s\nWaiting for the browser (until %s)...\n",
		connector, f.AuthorizeURL, formatTime(f.ExpiresAt)); err != nil {
		return err
	}
	open := host.OpenURL
	if open == nil {
		open = openBrowser
	}
	if err := open(ctx, f.AuthorizeURL); err != nil {
		// The URL is printed; the user can open it by hand.
		_, _ = fmt.Fprintf(stderr, "Could not open a browser (%v); open the URL above yourself.\n", err)
	}

	wctx, cancel := context.WithDeadline(ctx, f.ExpiresAt.Add(authGrace))
	defer cancel()
	for {
		s, err := d.WaitAuth(wctx, f.FlowID, authPollWait)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("the authorization of %s did not finish in time; check `wayfindr status`", connector)
		}
		if err != nil {
			return d.explain(err)
		}
		var b bytes.Buffer
		switch s.State {
		case admin.FlowPending:
			continue
		case admin.FlowDone:
			writeAuthorized(&b, connector, s.Result)
			_, err := stdout.Write(b.Bytes())
			return err
		case admin.FlowFailed, admin.FlowExpired:
			fmt.Fprintf(&b, "%s was not authorized.\n", connector)
			if a := s.Advice; a != nil {
				renderConnector(&b, admin.Connector{Name: connector, Advice: a})
			}
			if _, err := stdout.Write(b.Bytes()); err != nil {
				return err
			}
			return fmt.Errorf("the authorization of %s %s", connector, s.State)
		}
		return fmt.Errorf("the daemon reported the authorization of %s as %q", connector, s.State)
	}
}

// writeAuthorized confirms the authorization and says how the connector
// came out of its reconnect: ready with its tools, or its advice.
func writeAuthorized(b *bytes.Buffer, connector string, c *admin.Connector) {
	fmt.Fprintf(b, "Authorized %s.\n", connector)
	switch {
	case c == nil:
	case c.State == upstream.StateReady:
		fmt.Fprintf(b, "%s is ready (%d tools).\n", c.Name, c.Tools)
	default:
		renderConnector(b, *c)
	}
}

// openBrowser opens u in the user's browser with the platform's opener
// (design §7.9). It refuses anything but an http(s) URL, so a daemon can
// never make it run a file or another scheme's handler.
func openBrowser(ctx context.Context, u string) error {
	if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") {
		return errors.New("refusing to open the URL: it is not an http(s) URL")
	}
	// u is checked above to be an http(s) URL; it is one argument, never
	// a shell string.
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", u) //nolint:gosec // G204: see above
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", u) //nolint:gosec // G204: see above
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", u) //nolint:gosec // G204: see above
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Some openers wait for the browser; the command doesn't.
	go func() { _ = cmd.Wait() }()
	return nil
}

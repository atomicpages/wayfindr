package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// secretSetTimeout bounds the request. The daemon reconnects the connectors
// waiting on the secret before it answers, in parallel, each within the
// 60s connect timeout.
const secretSetTimeout = 90 * time.Second

func newSecretCmd(host Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Manage the secrets ${secret:name} references resolve to",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "set <name>",
		Short: "Store a secret's value, read from stdin",
		Long: `Read a secret's value from stdin and store it, sealed, in the daemon.
On a terminal the value is prompted for without echo; when piped, one trailing
newline is dropped. Connectors whose config refers to ${secret:<name>} pick it
up on their next connect; the ones waiting on it reconnect now.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !config.ValidSecretName(name) {
				return fmt.Errorf("secret name %q must match %s", name, config.SecretNameGrammar)
			}
			value, err := readSecret(cmd.InOrStdin(), cmd.ErrOrStderr(), name)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), secretSetTimeout)
			defer cancel()
			c, err := newAdminClient(ctx, host)
			if err != nil {
				return err
			}
			body, err := json.Marshal(admin.SecretValue{Value: value})
			if err != nil {
				return err
			}
			var res admin.SecretSet
			if err := c.do(ctx, http.MethodPut, "/admin/secrets/"+url.PathEscape(name), bytes.NewReader(body), &res); err != nil {
				return err
			}
			return writeSecretSet(cmd.OutOrStdout(), res)
		},
	})
	return cmd
}

// readSecret reads a secret's value from in: without echo, after a prompt
// on prompt, when in is a terminal; otherwise all of it, less one trailing
// newline. It refuses an empty value and one over the daemon's limit.
func readSecret(in io.Reader, prompt io.Writer, name string) (string, error) {
	var value string
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		// The prompt is a courtesy; failing to write it is not an error.
		_, _ = fmt.Fprintf(prompt, "Value for secret %s: ", name)
		b, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(prompt)
		if err != nil {
			return "", fmt.Errorf("read secret value: %w", err)
		}
		value = string(b)
	} else {
		b, err := io.ReadAll(io.LimitReader(in, admin.MaxSecretBody+1))
		if err != nil {
			return "", fmt.Errorf("read secret value: %w", err)
		}
		value = string(b)
		if s, ok := strings.CutSuffix(value, "\n"); ok {
			value = strings.TrimSuffix(s, "\r")
		}
	}
	switch {
	case value == "":
		return "", errors.New("secret value is empty")
	case len(value) > admin.MaxSecretBody:
		return "", fmt.Errorf("secret value is over %d bytes", admin.MaxSecretBody)
	}
	return value, nil
}

// writeSecretSet confirms the set and says how each connector waiting on
// the secret came out: ready, or upstream's advice for its new problem.
func writeSecretSet(w io.Writer, res admin.SecretSet) error {
	var b bytes.Buffer
	if len(res.Retried) == 0 {
		fmt.Fprintf(&b, "Secret %s set. Connectors that use it pick it up on their next connect.\n", res.Name)
	} else {
		fmt.Fprintf(&b, "Secret %s set.\n", res.Name)
	}
	for _, c := range res.Retried {
		switch {
		case c.State == upstream.StateReady:
			fmt.Fprintf(&b, "%s is ready.\n", c.Name)
		case c.Advice != nil:
			fmt.Fprintf(&b, "%s: %s\n", c.Name, c.Advice.Summary)
			for _, l := range []string{c.Advice.Action, c.Advice.Link} {
				if l != "" {
					fmt.Fprintf(&b, "  %s\n", l)
				}
			}
		case c.Reason != "":
			fmt.Fprintf(&b, "%s is %s: %s\n", c.Name, c.State, c.Reason)
		default:
			fmt.Fprintf(&b, "%s is %s; see `wayfindr status`.\n", c.Name, c.State)
		}
	}
	_, err := w.Write(b.Bytes())
	return err
}

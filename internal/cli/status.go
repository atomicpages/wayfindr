package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// statusTimeout bounds the status request; the daemon answers from memory
// and the store.
const statusTimeout = 10 * time.Second

func newStatusCmd(host Host) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show each connector's state, tools, and last sync",
		Long: `Ask the running daemon for each connector's state and what to do about it,
its tool count and last sync, credentials left behind by removed connectors,
and the error of a config the daemon could not load.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), statusTimeout)
			defer cancel()
			c, err := newAdminClient(ctx, host)
			if err != nil {
				return err
			}
			var s admin.Status
			if err := c.do(ctx, http.MethodGet, "/admin/status", nil, &s); err != nil {
				return err
			}
			if asJSON {
				return writeStatusJSON(cmd.OutOrStdout(), s)
			}
			return writeStatusTable(cmd.OutOrStdout(), s)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the daemon's status as JSON")
	return cmd
}

func writeStatusJSON(w io.Writer, s admin.Status) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// writeStatusTable prints one row per connector, then what to do about each
// connector that needs attention, the orphaned credentials, and the config
// error. Times are UTC.
func writeStatusTable(w io.Writer, s admin.Status) error {
	var b bytes.Buffer
	if len(s.Connectors) == 0 {
		b.WriteString("No connectors are configured.\n")
	} else {
		writeConnectorTable(&b, s.Connectors)
	}
	for _, c := range s.Connectors {
		writeConnectorDetail(&b, c)
	}
	if len(s.OrphanedCredentials) > 0 {
		fmt.Fprintf(&b, "\nOrphaned credentials (connectors no longer in the config): %s\n", strings.Join(s.OrphanedCredentials, ", "))
		b.WriteString("  Remove each with `wayfindr auth revoke <connector>`.\n")
	}
	if s.ConfigError != "" {
		b.WriteString("\nConfig error: the daemon keeps running its last good config.\n")
		fmt.Fprintf(&b, "  %s\n", s.ConfigError)
	}
	_, err := w.Write(b.Bytes())
	return err
}

func writeConnectorTable(b *bytes.Buffer, cs []admin.Connector) {
	// The expiry column appears once some connector has a token expiry.
	expiry := slices.ContainsFunc(cs, func(c admin.Connector) bool { return c.TokenExpiresAt != nil })
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	header := "CONNECTOR\tSTATE\tTOOLS\tLAST SYNC"
	if expiry {
		header += "\tTOKEN EXPIRES"
	}
	rows := []string{header}
	for _, c := range cs {
		row := fmt.Sprintf("%s\t%s\t%d\t%s", c.Name, c.State, c.Tools, lastSync(c.LastSync))
		if expiry {
			exp := "-"
			if c.TokenExpiresAt != nil {
				exp = formatTime(*c.TokenExpiresAt)
			}
			row += "\t" + exp
		}
		rows = append(rows, row)
	}
	// A tabwriter over a bytes.Buffer cannot fail.
	_, _ = io.WriteString(tw, strings.Join(rows, "\n")+"\n")
	_ = tw.Flush()
}

// writeConnectorDetail explains a connector that is neither starting nor
// ready, or whose last sync failed: upstream's advice when an error put it
// in its state, otherwise its reason.
func writeConnectorDetail(b *bytes.Buffer, c admin.Connector) {
	failed := c.LastSync != nil && c.LastSync.Error != ""
	settled := c.State == upstream.StateReady || c.State == upstream.StateStarting
	if settled && !failed {
		return
	}
	headline, lines := c.Reason, []string(nil)
	if a := c.Advice; a != nil {
		headline = a.Summary
		lines = append(lines, a.Action, a.Link)
	}
	if failed {
		lines = append(lines, "Last sync failed: "+c.LastSync.Error)
	}
	if settled {
		headline = ""
	}
	fmt.Fprintf(b, "\n%s:", c.Name)
	if headline != "" {
		b.WriteString(" " + headline)
	}
	b.WriteString("\n")
	for _, l := range lines {
		if l != "" {
			fmt.Fprintf(b, "  %s\n", l)
		}
	}
}

func lastSync(s *admin.Sync) string {
	switch {
	case s == nil:
		return "never"
	case s.Error != "":
		return formatTime(s.At) + " (failed)"
	default:
		return formatTime(s.At)
	}
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

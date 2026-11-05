package cli

import (
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/shim"
)

func newStdioCmd(host Host) *cobra.Command {
	return &cobra.Command{
		Use:   "stdio",
		Short: "Serve MCP on stdin and stdout, forwarding to the daemon",
		Long: `Serve MCP on stdin and stdout for clients that only speak stdio, forwarding
tools/list and tools/call to the daemon. If the daemon is not running, start
it in the background first. Logs go to stderr; a daemon started this way logs
to wayfindr.log in the data directory.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return shim.Run(cmd.Context(), &mcp.IOTransport{
				Reader: io.NopCloser(cmd.InOrStdin()),
				Writer: nopWriteCloser{cmd.OutOrStdout()},
			}, shim.Options{
				Env:     host.Env,
				Logger:  *zerolog.Ctx(cmd.Context()),
				Version: version,
			})
		},
	}
}

// nopWriteCloser leaves closing stdout to the process.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

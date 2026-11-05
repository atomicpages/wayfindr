package cli

import (
	"fmt"
	"os"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/daemon"
	"github.com/atomicpages/wayfindr/internal/paths"
)

func newServeCmd(host Host) *cobra.Command {
	var logFile string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the daemon",
		Long: `Run the daemon: connect every configured connector, keep the catalog in
sync, and serve MCP clients on the configured loopback address until SIGINT
or SIGTERM. Run ` + "`wayfindr init`" + ` first.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			logger := *zerolog.Ctx(cmd.Context())
			if logFile != "" {
				f, err := os.OpenFile(logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, paths.SecretFileMode) //nolint:gosec // the path is the user's own flag
				if err != nil {
					return fmt.Errorf("open --log-file: %w", err)
				}
				defer func() { _ = f.Close() }()
				logger = logger.Output(f)
			}
			logger.Info().Str("version", version).Msg("daemon starting")
			return daemon.Run(cmd.Context(), daemon.Options{
				Env:       host.Env,
				LookupEnv: host.LookupEnv,
				Keychain:  host.Keychain,
				Logger:    logger,
				Version:   version,
			})
		},
	}
	cmd.Flags().StringVar(&logFile, "log-file", "", "append the JSON log to this file (mode 0600) instead of stderr")
	return cmd
}

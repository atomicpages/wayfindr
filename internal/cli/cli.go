// Package cli holds the cobra commands. Commands parse flags and delegate;
// they contain no domain logic.
package cli

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

// Set at build time with -ldflags "-X github.com/atomicpages/wayfindr/internal/cli.version=…".
// The one allowed kind of package-level mutable state (CODING_STANDARDS.md, State).
var (
	version = "dev"
	commit  = "unknown"
)

// Execute runs the CLI against the process's args and streams and exits.
func Execute() {
	os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
}

// Run executes the CLI with the given args and streams and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	root := newRootCmd()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := root.Execute(); err != nil {
		return 1
	}
	return 0
}

// Run the root's PersistentPreRunE even when a subcommand defines its own,
// so every command gets a validated --log-level and a logger. Cobra only
// offers this as a global switch (CODING_STANDARDS.md, State).
func init() {
	cobra.EnableTraverseRunHooks = true
}

// logLevels returns the accepted --log-level values, in order of verbosity.
func logLevels() []zerolog.Level {
	return []zerolog.Level{
		zerolog.TraceLevel, zerolog.DebugLevel, zerolog.InfoLevel, zerolog.WarnLevel,
		zerolog.ErrorLevel, zerolog.FatalLevel, zerolog.PanicLevel, zerolog.Disabled,
	}
}

// parseLogLevel accepts level names only; zerolog.ParseLevel would also accept numbers.
func parseLogLevel(name string) (zerolog.Level, bool) {
	for _, l := range logLevels() {
		if strings.EqualFold(name, l.String()) {
			return l, true
		}
	}
	return zerolog.NoLevel, false
}

func logLevelNames() string {
	levels := logLevels()
	names := make([]string, len(levels))
	for i, l := range levels {
		names[i] = l.String()
	}
	return strings.Join(names, ", ")
}

func newRootCmd() *cobra.Command {
	var logLevel string
	root := &cobra.Command{
		Use:          "wayfindr",
		Short:        "MCP gateway that holds credentials for many MCP servers",
		SilenceUsage: true,
		// Subcommands get the logger with zerolog.Ctx(cmd.Context()).
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			level, ok := parseLogLevel(logLevel)
			if !ok {
				return fmt.Errorf("invalid --log-level %q: want one of %s", logLevel, logLevelNames())
			}
			logger := zerolog.New(cmd.ErrOrStderr()).Level(level).With().Timestamp().Logger()
			cmd.SetContext(logger.WithContext(cmd.Context()))
			return nil
		},
	}
	root.PersistentFlags().StringVar(&logLevel, "log-level", zerolog.InfoLevel.String(), "log level: "+logLevelNames())
	root.AddCommand(newVersionCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version, commit, and Go version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "wayfindr %s (commit %s, %s)\n", version, commit, runtime.Version())
			return err
		},
	}
}

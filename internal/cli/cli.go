// Package cli holds the cobra commands. Commands parse flags and delegate;
// they contain no domain logic.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/paths"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/setup"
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

// Host is what commands read from the machine they run on. Run uses the
// real one; tests pass fakes to RunWith so they never touch the user's home,
// data, or keychain.
type Host struct {
	// Env is the process environment and home directory.
	Env paths.Env
	// LookupEnv resolves ${env:…} config references, with os.LookupEnv
	// semantics; nil means os.LookupEnv.
	LookupEnv func(key string) (string, bool)
	// Keychain is the OS keychain; nil means none is available.
	Keychain secrets.Keychain
	// Dial probes for a running daemon; nil means a plain TCP dial.
	Dial setup.Dialer
	// Stdin is what commands read input from, such as a secret's value;
	// nil means os.Stdin.
	Stdin io.Reader
	// OpenURL opens a URL in the user's browser (`wayfindr auth`); nil
	// means the platform's opener (open, xdg-open, or rundll32).
	OpenURL func(ctx context.Context, url string) error
}

// OSHost returns the Host backed by the real process environment and OS keychain.
func OSHost() Host {
	return Host{Env: paths.OS(), LookupEnv: os.LookupEnv, Keychain: secrets.OSKeychain{}}
}

// Run executes the CLI with the given args and streams and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	return RunWith(args, stdout, stderr, OSHost())
}

// RunWith is Run on the given host.
func RunWith(args []string, stdout, stderr io.Writer, host Host) int {
	root := newRootCmd(host)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if host.Stdin != nil {
		root.SetIn(host.Stdin)
	}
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

func newRootCmd(host Host) *cobra.Command {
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
	root.AddCommand(newVersionCmd(), newInitCmd(host), newServeCmd(host))
	root.AddCommand(newStatusCmd(host), newStdioCmd(host))
	root.AddCommand(newSecretCmd(host), newServiceCmd(host), newAuthCmd(host))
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

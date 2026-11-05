package cli

import (
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/atomicpages/wayfindr/internal/service"
)

func newServiceCmd(host Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Install or remove the login service that runs the daemon",
		Long: `Manage a user-level service that runs ` + "`wayfindr serve`" + ` at login and
restarts it when it fails: a launchd agent (` + service.Label + `) in
~/Library/LaunchAgents on macOS, or the systemd user unit ` + service.UnitName + `
on Linux. The daemon logs to <data>/wayfindr.log.`,
	}
	cmd.AddCommand(newServiceInstallCmd(host), newServiceUninstallCmd(host))
	return cmd
}

// serviceOptions is the real machine. The service package takes it
// injected so its tests never run launchctl or systemctl.
func serviceOptions(host Host) service.Options {
	return service.Options{
		GOOS: runtime.GOOS,
		UID:  os.Getuid(),
		Env:  host.Env,
		Run:  service.ExecRunner,
	}
}

func newServiceInstallCmd(host Host) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Install and start the login service",
		Long: `Write the launchd agent or systemd user unit for this binary and (re)start
it. Running it again replaces the unit, for example after moving the binary.

The unit passes PATH, WAYFINDR_CONFIG, WAYFINDR_DATA_DIR, XDG_CONFIG_HOME,
and XDG_DATA_HOME from this shell to the daemon. It never stores
WAYFINDR_SECRET_KEY or WAYFINDR_CLIENT_TOKEN: the service reads the master
key and client token from the keychain or the data directory.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts := serviceOptions(host)
			binary, err := service.Executable()
			if err != nil {
				return err
			}
			opts.Binary = binary
			res, err := service.Install(cmd.Context(), opts)
			if err != nil {
				return err
			}
			for _, w := range res.Warnings {
				if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+w); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Installed %s\nThe daemon is running and starts at login. Log: %s\n", res.UnitFile, res.LogFile)
			return err
		},
	}
}

func newServiceUninstallCmd(host Host) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the login service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := service.Uninstall(cmd.Context(), serviceOptions(host))
			if err != nil {
				return err
			}
			if !res.Removed {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "No service installed (%s not found); nothing to do.\n", res.UnitFile)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Stopped the daemon and removed %s\n", res.UnitFile)
			return err
		},
	}
}

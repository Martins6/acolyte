package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/martins6/acolyte/internal/paths"
	"github.com/martins6/acolyte/internal/service"
	"github.com/martins6/acolyte/internal/sidecar"
	"github.com/spf13/cobra"
)

var stopSystem bool

var stopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the running Acolyte service or sidecar",
	Long: `Stop the Acolyte background service or detached sidecar.

When an installed launchd/systemd unit is present, the unit is stopped/booted
out first so a KeepAlive/Restart policy cannot relaunch the daemon. Otherwise
the detached sidecar pid from $ACOLYTE_HOME/run/bridge.json is sent SIGTERM
and the bridge discovery record is cleaned up.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		out := cmd.OutOrStdout()
		home, err := paths.Home()
		if err != nil {
			return err
		}
		canonical, err := sidecar.CanonicalHome(home)
		if err != nil {
			return err
		}

		scope := service.ScopeUser
		if stopSystem {
			scope = service.ScopeSystem
		}
		if opts, err := buildServiceOptions(scope); err == nil {
			if plan, err := service.Render(opts); err == nil {
				if content, readErr := os.ReadFile(plan.Path); readErr == nil && strings.Contains(string(content), canonical) {
					args, err := service.StopArgs(opts)
					if err != nil {
						return err
					}
					fmt.Fprintf(out, "stopping service: %s\n", service.ShellJoin(args))
					if output, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
						// A unit that is not loaded (or already stopped) can
						// error; fall through to stopping the sidecar pid.
						fmt.Fprintf(out, "warning: service stop command failed: %v %s\n", err, strings.TrimSpace(string(output)))
					} else {
						deadline := time.Now().Add(5 * time.Second)
						for time.Now().Before(deadline) {
							if _, ok := sidecarRunning(canonical); !ok {
								fmt.Fprintln(out, "acolyte service stopped.")
								return nil
							}
							time.Sleep(100 * time.Millisecond)
						}
					}
				}
			}
		}

		stopped, err := sidecar.Stop(canonical, 5*time.Second)
		if err != nil {
			return err
		}
		if !stopped {
			fmt.Fprintln(out, "acolyte sidecar is not running.")
			return nil
		}
		fmt.Fprintln(out, "acolyte sidecar stopped.")
		return nil
	},
}

func init() {
	stopCmd.Flags().BoolVar(&stopSystem, "system", false, "Stop the system-scope service instead of the user-scope service")
	rootCmd.AddCommand(stopCmd)
}

func sidecarRunning(home string) (int, bool) {
	info, ok := sidecar.RunningBridge(home)
	if !ok {
		return 0, false
	}
	return info.PID, true
}

package cmd

import (
	"fmt"
	"os"
	"os/user"
	"runtime"

	"github.com/martins6/acolyte/internal/service"
	"github.com/martins6/acolyte/internal/sidecar"
	"github.com/spf13/cobra"
)

var (
	serviceUpgradeSystem bool
	serviceUpgradePrint  bool
)

var serviceCmd = &cobra.Command{
	Use:   "service",
	Short: "Manage the Acolyte background service",
}

var serviceUpgradeCmd = &cobra.Command{
	Use:   "upgrade",
	Short: "Migrate an installed service to the foreground sidecar (acolyte serve)",
	Long: `Migrate an installed Acolyte service to the new sidecar lifecycle.

The command rewrites the launchd plist or systemd unit to run 'acolyte serve'
instead of 'acolyte start', reloads the service manager, and writes the
$ACOLYTE_HOME/run/serve-mode.json migration marker. Legacy daemons must be
stopped first; the command fails with their PIDs if any remain.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		out := cmd.OutOrStdout()
		if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
			return fmt.Errorf("service upgrade is not supported on %s", runtime.GOOS)
		}
		scope := service.ScopeUser
		if serviceUpgradeSystem {
			scope = service.ScopeSystem
		}
		if scope == service.ScopeSystem && os.Geteuid() != 0 {
			return fmt.Errorf("system scope requires root; rerun with sudo")
		}
		if err := validateInstallScope(scope, os.Geteuid(), serviceUpgradePrint); err != nil {
			return err
		}
		opts, err := buildServiceOptions(scope)
		if err != nil {
			return err
		}
		plan, err := service.Render(opts)
		if err != nil {
			return err
		}
		if serviceUpgradePrint {
			fmt.Fprint(out, plan.Manual())
			fmt.Fprintf(out, "\n# Then write the migration marker: %s\n", sidecar.MarkerPath(opts.Home))
			return nil
		}

		userHome := opts.UserHome
		if u, err := user.Lookup(opts.UserName); err == nil && u.HomeDir != "" {
			userHome = u.HomeDir
		}
		if report := sidecar.DetectLegacy(opts.Home, runtime.GOOS, userHome); len(report.Processes) > 0 {
			return fmt.Errorf("sidecar: legacy `acolyte start` process(es) still running (pids %v); stop them before upgrading the service", report.Processes)
		}

		if err := prepareServiceDirs(opts); err != nil {
			return err
		}
		if err := service.WriteUnit(plan.Path, plan.Content); err != nil {
			return err
		}
		if err := runServiceCommands(plan); err != nil {
			return err
		}
		if err := sidecar.WriteMarker(opts.Home, versionValue); err != nil {
			return err
		}
		if report := sidecar.DetectLegacy(opts.Home, runtime.GOOS, userHome); len(report.Processes) > 0 {
			return fmt.Errorf("service unit upgraded, but legacy `acolyte start` process(es) remain (pids %v); stop them and rerun `acolyte service upgrade`", report.Processes)
		}
		fmt.Fprint(out, plan.Summary())
		fmt.Fprintf(out, "\nMigrated service to `acolyte serve`. Plugin auto-start is now safe to enable.\n")
		return nil
	},
}

func init() {
	serviceUpgradeCmd.Flags().BoolVar(&serviceUpgradeSystem, "system", false, "Upgrade the system-scope service (requires root)")
	serviceUpgradeCmd.Flags().BoolVar(&serviceUpgradePrint, "print", false, "Print the upgraded unit and commands without applying")
	serviceCmd.AddCommand(serviceUpgradeCmd)
	rootCmd.AddCommand(serviceCmd)
}

package cmd

import (
	"github.com/spf13/cobra"
)

var sidecarWorkspace string

var sidecarCmd = &cobra.Command{
	Use:        "sidecar",
	Short:      "Alias for `acolyte serve` (foreground sidecar bridge)",
	Deprecated: "use `acolyte serve` instead",
	Args:       cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runServe(cmd.OutOrStdout(), sidecarWorkspace, false, "")
	},
}

func init() {
	sidecarCmd.Flags().StringVar(&sidecarWorkspace, "workspace-folder", "",
		"Agent workspace folder (default: $ACOLYTE_WORKSPACE_PATH or cwd)")
	rootCmd.AddCommand(sidecarCmd)
}

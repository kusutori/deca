package cmd

import (
	"fmt"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// UpdateCmd updates one, several, or all configured packages.
var UpdateCmd = &cobra.Command{
	Use:   "update [name...]",
	Short: "Update packages to latest versions",
	Long: `Update installed packages to their desired/latest versions.

With no arguments, updates all configured packages.
With one or more names, updates only those specific packages.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		prereleaseFlag, _ := cmd.Flags().GetBool("prerelease")

		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		statePath := config.DefaultStatePath()
		state, err := config.LoadState(statePath)
		if err != nil {
			return fmt.Errorf("failed to load state: %w", err)
		}

		eng := newEngine(cfg, state, statePath)
		ctx := cmd.Context()
		if ctx == nil {
			ctx = getContext()
		}

		ui.Primary.Println("Updating packages...")
		fmt.Println()

		plan, err := eng.Plan(ctx, engine.PlanOptions{
			Only:            args,
			Prune:           false,
			ForcePrerelease: prereleaseFlag,
		})
		if err != nil {
			return err
		}

		report, err := eng.Execute(ctx, plan, engine.ExecOptions{
			DryRun:   dryRun,
			OnStatus: printStatus,
		})
		if err != nil {
			return err
		}

		printExecReport(report)

		if len(report.Applied) > 0 && !report.DryRun {
			ui.Success.Printf("Updated %d package(s)\n", len(report.Applied))
		}

		if len(report.Failed) > 0 {
			return fmt.Errorf("update finished with %d error(s)", len(report.Failed))
		}
		return nil
	},
}

func init() {
	UpdateCmd.Flags().Bool("prerelease", false, "Include pre-release versions when checking/updating packages")
	RootCmd.AddCommand(UpdateCmd)
}

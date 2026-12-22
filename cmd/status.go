package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// StatusCmd checks for available package updates and drift.
var StatusCmd = &cobra.Command{
	Use:   "status [name...]",
	Short: "Check for package updates",
	Long: `Check if installed packages have updates available or drifted from deca.toml.

This command queries GitHub Releases and compares them against your installed state.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		statePath := config.DefaultStatePath()
		state, err := config.LoadState(statePath)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to load state: %w", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		eng := newEngine(cfg, state, statePath)

		ui.Info.Println("Checking for updates...")
		fmt.Println()

		plan, err := eng.Plan(ctx, engine.PlanOptions{
			Only:  args,
			Prune: false,
		})
		if err != nil {
			return err
		}

		var updates []engine.PlanAction
		var reinstalls []engine.PlanAction
		for _, a := range plan.Actions {
			switch a.Kind {
			case engine.ActionUpgrade:
				updates = append(updates, a)
			case engine.ActionReinstall:
				reinstalls = append(reinstalls, a)
			}
		}

		if len(updates) > 0 {
			ui.UpdateAvail.Println("Updates available:")
			for _, a := range updates {
				ui.PackageName.Printf("  [→] %s (%s -> %s)\n", a.Name, a.CurrentVersion, a.TargetVersion)
			}
			fmt.Println()
			ui.Info.Printf("  Run 'deca update' to update all packages\n")
		} else {
			ui.Installed.Println("✓ All packages are up to date")
		}

		if len(reinstalls) > 0 {
			fmt.Println()
			ui.Warning.Println("Drift detected (run 'deca apply' to repair):")
			for _, a := range reinstalls {
				ui.PackageName.Printf("  [~] %s (%s)\n", a.Name, a.Reason)
			}
		}

		if len(plan.Errors) > 0 {
			fmt.Println()
			ui.Warning.Println("Errors:")
			for _, e := range plan.Errors {
				ui.Error.Printf("  - %v\n", e)
			}
		}

		return nil
	},
}

func init() {
	RootCmd.AddCommand(StatusCmd)
}

package cmd

import (
	"fmt"
	"os"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	decaerrors "github.com/kusutori/deca/internal/errors"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// ApplyCmd applies the declarative configuration.
var ApplyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Apply configuration and reconcile installed packages",
	Long: `Apply the configuration file to reconcile installed packages with deca.toml.

This command installs missing packages, upgrades outdated ones, reinstalls packages
whose configuration changed or whose binary is missing on disk, and prunes packages
removed from deca.toml (unless --no-prune is passed).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		prereleaseFlag, _ := cmd.Flags().GetBool("prerelease")
		noPrune, _ := cmd.Flags().GetBool("no-prune")

		cfg, err := loadConfig()
		if err != nil {
			return decaerrors.NewConfigNotFoundError(getConfigPath())
		}

		statePath := config.DefaultStatePath()
		state, err := config.LoadState(statePath)
		if err != nil {
			return decaerrors.NewDecaError(decaerrors.ErrCodeConfigInvalid, "failed to load state").WithParent(err)
		}

		eng := newEngine(cfg, state, statePath)
		ctx := cmd.Context()
		if ctx == nil {
			ctx = getContext()
		}

		plan, err := eng.Plan(ctx, engine.PlanOptions{
			Prune:           !noPrune,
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

		if !dryRun && eng.Installer != nil && !eng.Installer.BinDirInPATH() {
			ui.Warning.Printf("\nNote: %s is not in your PATH.\n", cfg.BinDir)
			ui.Info.Printf("Add it with: %s\n", eng.Installer.AddToPATHInstructions())
		}

		if len(report.Failed) > 0 {
			return fmt.Errorf("apply finished with %d error(s)", len(report.Failed))
		}
		return nil
	},
}

func init() {
	ApplyCmd.Flags().Bool("prerelease", false, "Include pre-release versions when selecting latest package versions")
	ApplyCmd.Flags().Bool("no-prune", false, "Do not remove installed packages that are absent from deca.toml")
	RootCmd.AddCommand(ApplyCmd)
}

func printExecReport(report *engine.ExecReport) {
	if report == nil {
		return
	}

	if report.DryRun {
		ui.Info.Println("Dry run — no changes were made:")
		fmt.Println()
	}

	if len(report.Applied) > 0 {
		if report.DryRun {
			ui.Primary.Println("Would Install/Update:")
		} else {
			ui.Primary.Println("Installed/Updated:")
		}
		for _, r := range report.Applied {
			ui.PackageName.Printf("  %s\n", r.Message)
		}
		fmt.Println()
	}

	if len(report.Removed) > 0 {
		if report.DryRun {
			ui.Warning.Println("Would Remove:")
		} else {
			ui.Warning.Println("Removed:")
		}
		for _, r := range report.Removed {
			ui.PackageName.Printf("  %s\n", r.Message)
		}
		fmt.Println()
	}

	if len(report.UpToDate) > 0 && (verbose || (len(report.Applied) == 0 && len(report.Removed) == 0 && len(report.Failed) == 0)) {
		ui.Installed.Printf("%d package(s) already up to date\n", len(report.UpToDate))
	}

	if len(report.Skipped) > 0 && verbose {
		for _, s := range report.Skipped {
			ui.Info.Printf("  %s: skipped (%s)\n", s.Name, s.Reason)
		}
	}

	if len(report.Failed) > 0 {
		ui.Error.Println("Errors:")
		errs := make([]error, len(report.Failed))
		for i, fe := range report.Failed {
			errs[i] = fe
		}
		ui.PrintMultipleErrors(errs)
		fmt.Println()
	}
}

func loadConfig() (*config.Config, error) {
	path := getConfigPath()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, decaerrors.NewConfigNotFoundError(path)
	}
	return config.Load(path)
}

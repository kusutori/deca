package cmd

import (
	"fmt"
	"strings"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// AddCmd adds one or more packages to deca.toml and installs them.
var AddCmd = &cobra.Command{
	Use:   "add <owner/repo> ... [--name <name>]",
	Short: "Add a package to the configuration",
	Long: `Add a package to the configuration and install it.

By default, os and arch are NOT hardcoded into deca.toml so your configuration
stays portable across Linux, macOS, and Windows. Pass --os or --arch explicitly
to constrain a package to a specific platform or expression.

Use --interactive to see all available assets and select one.
Use --asset to specify an anchored glob pattern for the asset filename.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		nameFlag, _ := cmd.Flags().GetString("name")
		assetFlag, _ := cmd.Flags().GetString("asset")
		versionFlag, _ := cmd.Flags().GetString("version")
		interactive, _ := cmd.Flags().GetBool("interactive")
		osFlag, _ := cmd.Flags().GetString("os")
		archFlag, _ := cmd.Flags().GetString("arch")
		installType, _ := cmd.Flags().GetString("install-type")
		binsFlag, _ := cmd.Flags().GetStringSlice("bins")
		noInstall, _ := cmd.Flags().GetBool("no-install")
		prereleaseFlag, _ := cmd.Flags().GetBool("prerelease")

		// Only persist os/arch constraints when explicitly provided by the user.
		explicitOS := ""
		if cmd.Flags().Changed("os") {
			explicitOS = strings.TrimSpace(osFlag)
		}
		explicitArch := ""
		if cmd.Flags().Changed("arch") {
			explicitArch = strings.TrimSpace(archFlag)
		}
		explicitInstallType := ""
		if cmd.Flags().Changed("install-type") && strings.TrimSpace(installType) != "" && installType != "auto" {
			explicitInstallType = strings.TrimSpace(installType)
		}
		var explicitBins []string
		if cmd.Flags().Changed("bins") {
			explicitBins = binsFlag
		}

		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}
		if cfg.Packages == nil {
			cfg.Packages = make(map[string]config.Package)
		}

		ghClient := newGitHubClientFunc(cfg)
		addedNames := make([]string, 0, len(args))

		for _, repo := range args {
			owner, repoName, err := github.ParseRepo(repo)
			if err != nil {
				return fmt.Errorf("invalid repo format %q: %w", repo, err)
			}

			pkgName := nameFlag
			if len(args) > 1 || pkgName == "" {
				pkgName = repoName
			}

			pkgAsset := assetFlag
			if interactive {
				selectedAsset, err := interactiveSelectAsset(ghClient, owner, repoName, prereleaseFlag)
				if err != nil {
					return fmt.Errorf("interactive selection failed for %s: %w", repo, err)
				}
				if selectedAsset != nil {
					pkgAsset = selectedAsset.Name
				}
			}

			pkg := config.Package{
				Repo:        repo,
				Asset:       pkgAsset,
				Version:     strings.TrimSpace(versionFlag),
				OS:          explicitOS,
				Arch:        explicitArch,
				InstallType: explicitInstallType,
				Bins:        explicitBins,
				Prerelease:  prereleaseFlag,
			}

			cfg.Packages[pkgName] = pkg
			addedNames = append(addedNames, pkgName)

			if dryRun {
				ui.Info.Printf("[dry-run] Would add %s -> %s\n", pkgName, repo)
				continue
			}

			if err := config.Save(cfg, getConfigPath()); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			ui.Success.Printf("Added %s -> %s\n", pkgName, repo)
			if pkgAsset != "" {
				ui.SearchMeta.Printf("  Asset: %s\n", pkgAsset)
			}
		}

		if noInstall || len(addedNames) == 0 {
			return nil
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

		plan, err := eng.Plan(ctx, engine.PlanOptions{
			Only:            addedNames,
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
		if len(report.Failed) > 0 {
			return report.Failed[0].Err
		}
		return nil
	},
}

func init() {
	AddCmd.Flags().StringP("name", "n", "", "Package name (defaults to repo name)")
	AddCmd.Flags().String("asset", "", "Anchored glob pattern to match asset filename (e.g. '*.deb', '*linux*')")
	AddCmd.Flags().String("version", "", "Pin a specific release tag (e.g. 'v1.2.3')")
	AddCmd.Flags().BoolP("interactive", "i", false, "Interactive asset selection")
	AddCmd.Flags().String("os", "", "Optional OS constraint or expression (default: portable across all OS)")
	AddCmd.Flags().String("arch", "", "Optional architecture constraint or expression (default: portable across all arch)")
	AddCmd.Flags().String("install-type", "auto", "Install strategy: auto, portable, msi, or installer")
	AddCmd.Flags().StringSlice("bins", nil, "Explicit binaries to expose (e.g. --bins rg or --bins bin/nvim:nvim)")
	AddCmd.Flags().Bool("no-install", false, "Add to config without installing immediately")
	AddCmd.Flags().Bool("prerelease", false, "Include pre-release versions when selecting the latest release")
	RootCmd.AddCommand(AddCmd)
}

func interactiveSelectAsset(ghClient *github.Client, owner, repoName string, includePrerelease bool) (*github.AssetInfo, error) {
	if ghClient == nil {
		ghClient = github.NewClient()
	}
	release, err := ghClient.GetLatestReleaseWithOptions(getContext(), owner, repoName, includePrerelease)
	if err != nil {
		return nil, fmt.Errorf("failed to get release: %w", err)
	}

	if !ui.IsTerminal() {
		ui.Info.Println("Non-interactive mode, using first asset")
		if len(release.Assets) > 0 {
			return &release.Assets[0], nil
		}
		return nil, nil
	}

	fullName := owner + "/" + repoName
	selected := ui.InteractiveSelectAssets(release.Assets, fullName)
	if selected != nil && selected.Name != "" {
		ui.Success.Printf("Selected: %s\n", selected.Name)
	}
	return selected, nil
}

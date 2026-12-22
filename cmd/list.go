package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/fatih/color"
	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/install"
	"github.com/kusutori/deca/internal/paths"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// ListCmd lists configured packages and their installation status.
var ListCmd = &cobra.Command{
	Use:   "list",
	Short: "List installed packages",
	Long:  `List configured packages along with their installation status and version.`,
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

		installer := install.NewInstallerWithOptions(cfg.BinDir, config.DefaultPackagesDir(), nil)
		expandedBinDir := paths.Expand(cfg.BinDir)

		ui.Primary.Println("Packages:")
		fmt.Println()

		if len(cfg.Packages) == 0 {
			ui.Warning.Println("  No packages configured")
			fmt.Println()
			ui.Info.Println("  Add packages with: deca add owner/repo")
			return nil
		}

		names := make([]string, 0, len(cfg.Packages))
		for name := range cfg.Packages {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			pkg := cfg.Packages[name]
			installed, exists := state.GetPackage(name)

			var statusStr string
			var statusColor *color.Color

			if exists {
				if installer.Verify(name, installed) {
					statusStr = "[✓]"
					statusColor = ui.Installed
				} else {
					statusStr = "[!]"
					statusColor = ui.Warning
				}
			} else {
				defaultBin := filepath.Join(expandedBinDir, name)
				if runtime.GOOS == "windows" {
					defaultBin += ".exe"
				}
				if _, err := os.Stat(defaultBin); err == nil {
					statusStr = "[?]"
					statusColor = ui.Warning
				} else {
					statusStr = "[ ]"
					statusColor = ui.NotInstalled
				}
			}

			statusColor.Print("  " + statusStr + " ")
			ui.PackageName.Println(name)
			ui.PackageRepo.Printf("    -> %s\n", pkg.Repo)

			if installed.Version == "" {
				ui.SearchMeta.Println("    Version: (not installed)")
			} else {
				ui.SearchMeta.Printf("    Version: %s\n", installed.Version)
			}

			if verbose {
				if pkg.Asset != "" {
					ui.SearchMeta.Printf("    Asset: %s\n", pkg.Asset)
				}
				if pkg.OS != "" || pkg.Arch != "" {
					osArch := pkg.OS
					if pkg.Arch != "" {
						if osArch != "" {
							osArch += "/"
						}
						osArch += pkg.Arch
					}
					ui.SearchMeta.Printf("    Platform: %s\n", osArch)
				}
				if installed.InstallRoot != "" {
					ui.SearchMeta.Printf("    Store: %s\n", installed.InstallRoot)
				}
			}
			fmt.Println()
		}

		return nil
	},
}

func init() {
	RootCmd.AddCommand(ListCmd)
}

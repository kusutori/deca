package cmd

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/install"
	"github.com/kusutori/deca/internal/paths"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// DoctorCmd runs health checks on the deca installation.
var DoctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Check installation health",
	Long: `Run health checks on the deca installation.

This command verifies that:
- Configuration file exists and is valid
- Binary directory exists and is in PATH
- Installed packages recorded in state exist on disk
- GitHub API is accessible`,
	RunE: func(cmd *cobra.Command, args []string) error {
		issues := make([]string, 0)
		checks := make([]string, 0)

		ui.Primary.Println("Deca Doctor")
		ui.Secondary.Println(strings.Repeat("=", 40))
		fmt.Println()

		ui.SearchMeta.Printf("Go Version: %s\n", runtime.Version())
		checks = append(checks, fmt.Sprintf("Go version: %s", runtime.Version()))

		ui.SearchMeta.Print("Config file: ")
		cfgPath := getConfigPath()
		var loadedCfg *config.Config
		if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
			ui.DoctorFail.Println("not found")
			issues = append(issues, fmt.Sprintf("Config file not found: %s", cfgPath))
		} else {
			cfg, err := config.Load(cfgPath)
			if err != nil {
				ui.DoctorFail.Println("error loading")
				issues = append(issues, fmt.Sprintf("Failed to load config: %v", err))
			} else {
				loadedCfg = cfg
				ui.DoctorOK.Println("OK")
				checks = append(checks, "Config file valid")

				ui.SearchMeta.Print("Bin directory: ")
				binDir := cfg.BinDir
				if binDir == "" {
					binDir = config.DefaultBinDir()
				}
				expandedBinDir := paths.Expand(binDir)

				if _, err := os.Stat(expandedBinDir); os.IsNotExist(err) {
					ui.DoctorFail.Println("not found")
					issues = append(issues, fmt.Sprintf("Bin directory not found: %s", expandedBinDir))
				} else {
					ui.DoctorOK.Println("OK")
					checks = append(checks, "Bin directory exists")

					installer := install.NewInstallerWithOptions(binDir, config.DefaultPackagesDir(), nil)
					ui.SearchMeta.Print("PATH entry: ")
					if installer.BinDirInPATH() {
						ui.DoctorOK.Println("OK")
						checks = append(checks, "Bin directory in PATH")
					} else {
						ui.DoctorFail.Println("missing")
						issues = append(issues, "Bin directory not in PATH")
					}

					ui.SearchMeta.Print("State file: ")
					statePath := config.DefaultStatePath()
					if _, err := os.Stat(statePath); os.IsNotExist(err) {
						ui.DoctorFail.Println("not found")
						issues = append(issues, fmt.Sprintf("State file not found: %s", statePath))
					} else {
						state, err := config.LoadState(statePath)
						if err != nil {
							ui.DoctorFail.Println("error loading")
							issues = append(issues, fmt.Sprintf("Failed to load state: %v", err))
						} else {
							ui.DoctorOK.Println("OK")
							snap := state.Snapshot()
							ui.SearchMeta.Printf("  Installed packages: %d\n", len(snap))
							checks = append(checks, fmt.Sprintf("State file valid (%d packages)", len(snap)))

							broken := 0
							for pkgName, instPkg := range snap {
								if !installer.Verify(pkgName, instPkg) {
									broken++
									issues = append(issues, fmt.Sprintf("Installed binary missing or broken symlink for %s (run 'deca apply' to repair)", pkgName))
								}
							}
							if broken == 0 && len(snap) > 0 {
								checks = append(checks, "All installed binaries verified on disk")
							}
						}
					}
				}
			}
		}

		ui.SearchMeta.Print("GitHub API: ")
		ghClient := newGitHubClientFunc(loadedCfg)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := ghClient.GetLatestRelease(ctx, "github", "hub")
		if err != nil {
			ui.DoctorFail.Println("error")
			issues = append(issues, fmt.Sprintf("GitHub API access failed: %v", err))
		} else {
			ui.DoctorOK.Println("OK")
			checks = append(checks, "GitHub API accessible")
		}

		fmt.Println()
		ui.Secondary.Println(strings.Repeat("=", 40))
		fmt.Println()

		if len(issues) > 0 {
			ui.DoctorFail.Println("Issues found:")
			for _, issue := range issues {
				ui.Error.Printf("  - %s\n", issue)
			}
			fmt.Println()
		} else {
			ui.DoctorOK.Println("All checks passed!")
		}

		if len(checks) > 0 {
			ui.SearchMeta.Println("Passed checks:")
			for _, check := range checks {
				ui.DoctorOK.Printf("  [OK] %s\n", check)
			}
		}

		if len(issues) > 0 {
			return fmt.Errorf("%d issues found", len(issues))
		}

		return nil
	},
}

func init() {
	RootCmd.AddCommand(DoctorCmd)
}

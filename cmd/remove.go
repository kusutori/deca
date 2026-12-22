package cmd

import (
	"fmt"
	"os"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/install"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// RemoveCmd removes one or more packages from config and uninstalls them.
var RemoveCmd = &cobra.Command{
	Use:   "remove <name> ...",
	Short: "Remove a package from configuration and uninstall",
	Long: `Remove a package from the configuration and uninstall it.

This command removes the specified package from deca.toml and uninstalls
its exposed binaries, store directory, system package, and desktop entry.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		statePath := config.DefaultStatePath()
		state, err := config.LoadState(statePath)
		if err != nil {
			return fmt.Errorf("failed to load state: %w", err)
		}

		keepInstalled, _ := cmd.Flags().GetBool("keep-installed")
		keepDesktop, _ := cmd.Flags().GetBool("keep-desktop")

		installer := install.NewInstallerWithOptions(cfg.BinDir, config.DefaultPackagesDir(), nil)
		configMutated := false
		stateMutated := false

		for _, name := range args {
			_, inConfig := cfg.Packages[name]
			if !inConfig {
				ui.Warning.Printf("Package %s not found in config, checking installed packages...\n", name)
			}

			installedPkg, installed := state.GetPackage(name)

			if dryRun {
				if inConfig {
					ui.Info.Printf("[dry-run] Would remove %s from config\n", name)
				}
				if !keepInstalled && installed {
					ui.Info.Printf("[dry-run] Would uninstall %s (%s)\n", name, installedPkg.Version)
				}
				continue
			}

			if inConfig {
				delete(cfg.Packages, name)
				configMutated = true
				ui.Success.Printf("Removed %s from config\n", name)
			}

			if !keepInstalled && installed {
				err := installer.Uninstall(name, installedPkg.InstallType, installedPkg.SystemPkgName, install.UninstallMetadata{
					InstallRoot:         installedPkg.InstallRoot,
					ExposedPath:         installedPkg.ExposedPath,
					ExposedBins:         installedPkg.ExposedBins,
					VersionedBinaryPath: installedPkg.VersionedBinaryPath,
					PackageManager:      installedPkg.PackageManager,
					ProductCode:         installedPkg.ProductCode,
				})
				if err != nil && !os.IsNotExist(err) {
					ui.Warning.Printf("Warning: failed to uninstall %s: %v\n", name, err)
					ui.Info.Println("You may need to manually remove the package")
				} else {
					switch installedPkg.InstallType {
					case config.InstallTypeSystem:
						ui.Success.Printf("Removed system package %s\n", name)
					case config.InstallTypeAppImage:
						ui.Success.Printf("Removed AppImage %s\n", name)
					case config.InstallTypeWindowsMSI:
						ui.Success.Printf("Removed Windows MSI package %s\n", name)
					case config.InstallTypeWindowsInstaller:
						ui.Success.Printf("Removed %s from deca state\n", name)
					default:
						ui.Success.Printf("Removed binary %s\n", name)
					}
				}
			}

			desktopPath := installedPkg.DesktopPath
			if desktopPath == "" {
				desktopPath = config.DesktopEntryPath(name)
			}
			if !keepDesktop {
				if _, err := os.Stat(desktopPath); err == nil {
					if err := os.Remove(desktopPath); err != nil {
						ui.Warning.Printf("Warning: failed to remove desktop entry: %v\n", err)
					} else {
						ui.Success.Printf("Removed desktop entry: %s\n", desktopPath)
					}
				}
			}

			if installed && !keepInstalled {
				state.RemovePackage(name)
				stateMutated = true
			}
		}

		if dryRun {
			return nil
		}

		if configMutated {
			if err := config.Save(cfg, getConfigPath()); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}
		}

		if stateMutated {
			if err := state.SaveState(statePath); err != nil {
				ui.Warning.Printf("Warning: failed to save state: %v\n", err)
			}
		}

		return nil
	},
}

func init() {
	RemoveCmd.Flags().BoolP("keep-installed", "k", false, "Keep the installed package, only remove from config")
	RemoveCmd.Flags().Bool("keep-desktop", false, "Keep the desktop entry file when removing")
	RootCmd.AddCommand(RemoveCmd)
}

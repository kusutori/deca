package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
)

// ConfigCmd is the parent command for config operations.
var ConfigCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage configuration",
	Long: `Manage the deca configuration file.

Subcommands:
  edit   Open config in editor (default)
  show   Display current configuration
  diff   Show changes since last apply
  path   Show config file path`,
}

// ConfigEditCmd opens the configuration file in the user's editor.
var ConfigEditCmd = &cobra.Command{
	Use:   "edit",
	Short: "Edit configuration in editor",
	Long: `Open the configuration file in your default editor.

This command detects your editor from the EDITOR or VISUAL
environment variables and opens the config file.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfgPath := getConfigPath()

		if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
			ui.Warning.Printf("Config file not found: %s\n", cfgPath)
			ui.Info.Println("Run 'deca init' to create a default config.")
			return nil
		}

		editor := getEditor()
		if editor == "" {
			ui.Warning.Println("No editor found (EDITOR not set)")
			ui.Info.Printf("Config file: %s\n", cfgPath)
			ui.Info.Println("Set EDITOR environment variable or open manually.")
			return nil
		}

		ui.Info.Printf("Opening: %s\n", cfgPath)

		editorArgs := strings.Fields(editor)
		var c *exec.Cmd
		switch runtime.GOOS {
		case "windows":
			c = exec.Command("cmd", "/c", "start", "", editor, cfgPath)
		default:
			if len(editorArgs) > 1 {
				c = exec.Command(editorArgs[0], append(editorArgs[1:], cfgPath)...)
			} else {
				c = exec.Command(editor, cfgPath)
			}
			c.Stdin = os.Stdin
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
		}

		if err := c.Run(); err != nil {
			return fmt.Errorf("failed to open editor: %w", err)
		}

		return nil
	},
}

// ConfigShowCmd shows the current configuration.
var ConfigShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show current configuration",
	Long:  `Display the current configuration file content with installed status.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfgPath := getConfigPath()

		if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
			ui.Warning.Printf("Config file not found: %s\n", cfgPath)
			ui.Info.Println("Run 'deca init' to create a default config.")
			return nil
		}

		cfg, err := config.Load(cfgPath)
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		statePath := config.DefaultStatePath()
		state, _ := config.LoadState(statePath)

		ui.Primary.Println("Configuration:")
		ui.SearchMeta.Printf("  Config File: %s\n", cfgPath)
		ui.SearchMeta.Printf("  Bin Directory: %s\n", cfg.BinDir)
		ui.SearchMeta.Printf("  OS: %s\n", cfg.OS)
		ui.SearchMeta.Printf("  Arch: %s\n", cfg.Arch)
		if cfg.DownloadProxy != "" {
			ui.SearchMeta.Printf("  Download Proxy: %s\n", cfg.DownloadProxy)
		}
		fmt.Println()

		if len(cfg.Packages) > 0 {
			ui.Primary.Println("Packages:")
			names := make([]string, 0, len(cfg.Packages))
			for name := range cfg.Packages {
				names = append(names, name)
			}
			sort.Strings(names)

			for _, name := range names {
				pkg := cfg.Packages[name]
				installed, exists := state.GetPackage(name)

				ui.PackageName.Printf("  %s\n", name)
				ui.SearchMeta.Printf("    -> %s\n", pkg.Repo)

				if exists {
					if installed.Version != "" {
						ui.SearchMeta.Printf("    Installed: %s\n", installed.Version)
					}
					if !installed.InstalledAt.IsZero() {
						ui.SearchMeta.Printf("    At: %s\n", installed.InstalledAt.Format("2006-01-02"))
					}
				} else {
					ui.Warning.Printf("    [Not installed]\n")
				}
			}
		} else {
			ui.Warning.Println("  No packages configured")
			ui.Info.Println("  Add packages with: deca add owner/repo")
		}

		return nil
	},
}

// ConfigPathCmd shows the config file path.
var ConfigPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Show config file path",
	Long:  `Display the path to the configuration file.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Println(getConfigPath())
		return nil
	},
}

// ConfigDiffCmd shows the declarative diff between deca.toml and installed state.
var ConfigDiffCmd = &cobra.Command{
	Use:   "diff",
	Short: "Show changes between config and installed packages",
	Long: `Show the differences between your configuration file and
what is currently installed. This identifies packages that:
  - Are in config but not installed (+)
  - Have pinned version or configuration drift (~)
  - Are installed but removed from config (-)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfgPath := getConfigPath()

		if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
			ui.Warning.Printf("Config file not found: %s\n", cfgPath)
			ui.Info.Println("Run 'deca init' to create a default config.")
			return nil
		}

		cfg, err := config.Load(cfgPath)
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		statePath := config.DefaultStatePath()
		state, err := config.LoadState(statePath)
		if err != nil {
			state = config.NewState()
		}

		eng := newEngine(cfg, state, statePath)
		plan, err := eng.Plan(getContext(), engine.PlanOptions{
			Prune:   true,
			Offline: true,
		})
		if err != nil {
			return err
		}

		ui.Primary.Println("Configuration Changes:")
		fmt.Println()

		var toInstall, toChange, toRemove []engine.PlanAction
		for _, a := range plan.Actions {
			switch a.Kind {
			case engine.ActionInstall:
				toInstall = append(toInstall, a)
			case engine.ActionUpgrade, engine.ActionReinstall:
				toChange = append(toChange, a)
			case engine.ActionRemove:
				toRemove = append(toRemove, a)
			}
		}

		if len(toInstall) > 0 {
			ui.Warning.Println("Packages to install:")
			for _, a := range toInstall {
				ui.PackageName.Printf("  + %s\n", a.Name)
				ui.SearchMeta.Printf("    -> %s\n", a.Package.Repo)
			}
			fmt.Println()
		}

		if len(toChange) > 0 {
			ui.Warning.Println("Packages to update/reinstall:")
			for _, a := range toChange {
				ui.PackageName.Printf("  ~ %s (%s)\n", a.Name, a.Reason)
			}
			fmt.Println()
		}

		if len(toRemove) > 0 {
			ui.Warning.Println("Installed packages not in config (will be removed on next apply):")
			for _, a := range toRemove {
				ui.PackageName.Printf("  - %s\n", a.Name)
				ui.SearchMeta.Printf("    Installed: %s\n", a.CurrentVersion)
			}
			fmt.Println()
		}

		totalChanges := len(toInstall) + len(toChange) + len(toRemove)
		if totalChanges == 0 {
			ui.Success.Println("No changes - config matches installed packages")
		} else {
			ui.Info.Printf("Total changes: %d\n", totalChanges)
			ui.Info.Println("Run 'deca apply' to apply these changes")
		}

		return nil
	},
}

func init() {
	ConfigCmd.AddCommand(ConfigEditCmd)
	ConfigCmd.AddCommand(ConfigShowCmd)
	ConfigCmd.AddCommand(ConfigPathCmd)
	ConfigCmd.AddCommand(ConfigDiffCmd)
	ConfigCmd.RunE = ConfigEditCmd.RunE
	RootCmd.AddCommand(ConfigCmd)
}

func getEditor() string {
	if editor := os.Getenv("EDITOR"); editor != "" {
		return editor
	}
	if visual := os.Getenv("VISUAL"); visual != "" {
		return visual
	}

	editors := []string{
		"vim", "vi", "nvim",
		"nano", "pico",
		"code", "vscode",
		"subl", "sublime",
		"atom",
		"gedit", "kate", "mousepad",
		"emacs",
	}

	for _, e := range editors {
		if _, err := exec.LookPath(e); err == nil {
			return e
		}
	}

	return ""
}

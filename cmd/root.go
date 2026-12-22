package cmd

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/fatih/color"
	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/download"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/install"
	"github.com/kusutori/deca/internal/ui"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Version, Build, and BuildTime are set at build time.
var Version = "dev"
var Build = "unknown"
var BuildTime = "unknown"

// Color definitions for help output.
var (
	titleColor  = color.New(color.FgCyan, color.Bold)
	headerColor = color.New(color.FgYellow, color.Bold)
	cmdColor    = color.New(color.FgGreen)
	flagColor   = color.New(color.FgMagenta)
	descColor   = color.New(color.FgWhite)
	urlColor    = color.New(color.FgBlue, color.Underline)
)

// RootCmd is the root command.
var RootCmd = &cobra.Command{
	Use:   "deca",
	Short: "GitHub Release package manager",
	Long: `Deca is a declarative GitHub Release package manager that downloads and manages
binaries from GitHub Releases.

Find more information at: https://github.com/kusutori/deca`,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		return nil
	},
}

// Execute runs the root command.
func Execute() int {
	RootCmd.Version = Version + " (build " + Build + ", " + BuildTime + ")"
	if err := RootCmd.Execute(); err != nil {
		ui.PrintDecaError(err)
		return 1
	}
	return 0
}

// ResetFlags resets persistent global CLI flags between programmatic invocations.
func ResetFlags() {
	configPath = ""
	dryRun = false
	verbose = false
}

var (
	configPath string
	dryRun     bool
	verbose    bool
)

// Test hooks allowing deterministic offline injection without modifying global http.DefaultTransport.
var (
	newGitHubClientFunc = defaultNewGitHubClient
	newFetcherFunc      = func() *download.Fetcher { return download.NewFetcher(nil) }
)

func defaultNewGitHubClient(cfg *config.Config) *github.Client {
	var opts []github.ClientOption
	if cfg != nil && cfg.DownloadProxy != "" {
		opts = append(opts, github.WithDownloadProxy(cfg.DownloadProxy))
	}
	// Preserve compatibility with tests that intercept http.DefaultTransport.
	opts = append(opts, github.WithHTTPClient(&http.Client{Transport: http.DefaultTransport}))
	return github.NewClient(opts...)
}

func newEngine(cfg *config.Config, state *config.State, statePath string) *engine.Engine {
	ghClient := newGitHubClientFunc(cfg)
	fetcher := newFetcherFunc()
	if fetcher.HTTPClient == nil {
		fetcher.HTTPClient = &http.Client{Transport: http.DefaultTransport}
	} else if fetcher.HTTPClient.Transport == nil {
		fetcher.HTTPClient.Transport = http.DefaultTransport
	}
	installer := install.NewInstallerWithOptions(cfg.BinDir, config.DefaultPackagesDir(), fetcher)
	eng := engine.New(cfg, state, statePath, ghClient, installer)
	eng.DesktopSync = syncDesktopEntry
	return eng
}

func init() {
	RootCmd.PersistentFlags().StringVar(&configPath, "config", "", "Path to config file (default: ~/.config/deca/deca.toml)")
	RootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "Show what would be done without making changes")
	RootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "Verbose output")

	RootCmd.SetHelpFunc(coloredHelpFunc)
}

func coloredHelpFunc(cmd *cobra.Command, args []string) {
	if cmd.Long != "" {
		lines := strings.Split(cmd.Long, "\n")
		for _, line := range lines {
			if strings.Contains(line, "https://") {
				urlColor.Println(line)
			} else {
				titleColor.Println(line)
			}
		}
		fmt.Println()
	} else if cmd.Short != "" {
		titleColor.Println(cmd.Short)
		fmt.Println()
	}

	headerColor.Println("Usage:")
	fmt.Printf("  %s\n\n", cmd.UseLine())

	if cmd.HasAvailableSubCommands() {
		headerColor.Println("Available Commands:")
		for _, subcmd := range cmd.Commands() {
			if subcmd.IsAvailableCommand() {
				cmdColor.Printf("  %-12s", subcmd.Name())
				descColor.Printf("  %s\n", subcmd.Short)
			}
		}
		fmt.Println()
	}

	if cmd.HasAvailableFlags() {
		headerColor.Println("Flags:")
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			if f.Hidden {
				return
			}
			shorthand := ""
			if f.Shorthand != "" {
				shorthand = fmt.Sprintf("-%s, ", f.Shorthand)
			}
			flagColor.Printf("  %s--%s", shorthand, f.Name)
			if f.Value.Type() != "bool" {
				fmt.Printf(" %s", f.Value.Type())
			}
			descColor.Printf("\n        %s", f.Usage)
			if f.DefValue != "" && f.DefValue != "false" {
				fmt.Printf(" (default: %s)", f.DefValue)
			}
			fmt.Println()
		})
		fmt.Println()
	}

	descColor.Printf("Use \"%s [command] --help\" for more information about a command.\n", cmd.Name())
}

func getConfigPath() string {
	if configPath != "" {
		return configPath
	}
	return defaultConfigPath()
}

func defaultConfigPath() string {
	return filepath.Join(config.DefaultConfigDir(), "deca.toml")
}

func getContext() context.Context {
	return context.Background()
}

func printStatus(msg string) {
	if verbose {
		fmt.Println(msg)
	}
}

func getCurrentOS() string {
	return runtime.GOOS
}

func getCurrentArch() string {
	return runtime.GOARCH
}

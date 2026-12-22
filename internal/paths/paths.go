package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Env overrides for deterministic cross-platform testing.
var (
	runtimeGOOS = runtime.GOOS
	getenvFunc  = os.Getenv
	userHomeDir = os.UserHomeDir
)

// HomeDir returns the user's home directory, checking HOME and USERPROFILE first
// so tests and custom environments can reliably override it.
func HomeDir() string {
	if home := getenvFunc("HOME"); home != "" {
		return home
	}
	if home := getenvFunc("USERPROFILE"); home != "" {
		return home
	}
	home, _ := userHomeDir()
	return home
}

// ConfigDir returns the default configuration directory for deca.
// Linux/macOS: $XDG_CONFIG_HOME/deca or ~/.config/deca
// Windows: %APPDATA%\deca (falling back to ~/AppData/Roaming/deca)
func ConfigDir() string {
	if runtimeGOOS == "windows" {
		if appData := getenvFunc("APPDATA"); appData != "" {
			return filepath.Join(appData, "deca")
		}
		return filepath.Join(HomeDir(), "AppData", "Roaming", "deca")
	}
	if xdg := getenvFunc("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "deca")
	}
	return filepath.Join(HomeDir(), ".config", "deca")
}

// StateDir returns the default state directory for deca.
// Linux/macOS: $XDG_STATE_HOME/deca or ~/.local/state/deca
// Windows: %LOCALAPPDATA%\deca
func StateDir() string {
	if runtimeGOOS == "windows" {
		return windowsLocalAppData("deca")
	}
	if xdg := getenvFunc("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "deca")
	}
	return filepath.Join(HomeDir(), ".local", "state", "deca")
}

// DataDir returns the default data directory for deca (used for versioned package store).
// Linux/macOS: $XDG_DATA_HOME/deca or ~/.local/share/deca
// Windows: %LOCALAPPDATA%\deca
func DataDir() string {
	if runtimeGOOS == "windows" {
		return windowsLocalAppData("deca")
	}
	if xdg := getenvFunc("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "deca")
	}
	return filepath.Join(HomeDir(), ".local", "share", "deca")
}

// PackagesDir returns the root directory where extracted/versioned packages are stored.
func PackagesDir() string {
	return filepath.Join(DataDir(), "packages")
}

// CacheDir returns the default download cache directory for deca.
// Linux/macOS: $XDG_CACHE_HOME/deca or ~/.cache/deca
// Windows: %LOCALAPPDATA%\deca\cache
func CacheDir() string {
	if runtimeGOOS == "windows" {
		return windowsLocalAppData("deca", "cache")
	}
	if xdg := getenvFunc("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "deca")
	}
	return filepath.Join(HomeDir(), ".cache", "deca")
}

// BinDir returns the default binary directory exposed in PATH.
// Linux/macOS: ~/.local/bin
// Windows: %LOCALAPPDATA%\deca\bin
func BinDir() string {
	if runtimeGOOS == "windows" {
		return windowsLocalAppData("deca", "bin")
	}
	return filepath.Join(HomeDir(), ".local", "bin")
}

// DesktopDir returns the XDG desktop applications directory (Linux).
func DesktopDir() string {
	if xdg := getenvFunc("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "applications")
	}
	return filepath.Join(HomeDir(), ".local", "share", "applications")
}

func windowsLocalAppData(elems ...string) string {
	base := getenvFunc("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(HomeDir(), "AppData", "Local")
	}
	parts := append([]string{base}, elems...)
	return filepath.Join(parts...)
}

// Expand resolves ~, $HOME, ${HOME}, and trims accidental surrounding quotes.
func Expand(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, `'"`)
	if p == "" {
		return ""
	}

	home := HomeDir()
	if home != "" {
		p = strings.ReplaceAll(p, "${HOME}", home)
		p = strings.ReplaceAll(p, "$HOME", home)
		if p == "~" {
			p = home
		} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
			p = filepath.Join(home, p[2:])
		}
	}

	return filepath.Clean(p)
}

// SanitizeSegment makes a string safe for use as a single path component across platforms.
func SanitizeSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "." || value == ".." {
		return "_"
	}
	replacer := strings.NewReplacer(
		"\\", "_",
		"/", "_",
		":", "_",
		"*", "_",
		"?", "_",
		`"`, "_",
		"<", "_",
		">", "_",
		"|", "_",
	)
	out := replacer.Replace(value)
	if out == "." || out == ".." {
		return "_"
	}
	return out
}

// AtomicWriteFile writes data to a temporary file in the same directory and renames it
// into place so readers never observe a truncated or partially written file.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create parent dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".deca-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		// On Windows, Rename fails if target already exists; remove and retry.
		if removeErr := os.Remove(path); removeErr == nil {
			if retryErr := os.Rename(tmpPath, path); retryErr == nil {
				cleanup = false
				return nil
			}
		}
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}

	cleanup = false
	return nil
}

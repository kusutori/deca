package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/kusutori/deca/internal/paths"
	"github.com/pelletier/go-toml/v2"
)

var (
	configReadFile = os.ReadFile
)

// DefaultConfigDir returns the default configuration directory.
func DefaultConfigDir() string {
	return paths.ConfigDir()
}

// DefaultStateDir returns the default state directory.
func DefaultStateDir() string {
	return paths.StateDir()
}

// DefaultDataDir returns the default data directory (package store root parent).
func DefaultDataDir() string {
	return paths.DataDir()
}

// DefaultPackagesDir returns the default directory where versioned packages are stored.
func DefaultPackagesDir() string {
	return paths.PackagesDir()
}

// DefaultDesktopDir returns the default desktop entry directory.
func DefaultDesktopDir() string {
	return paths.DesktopDir()
}

// DesktopEntryPath returns the path for a .desktop entry file.
func DesktopEntryPath(name string) string {
	return filepath.Join(DefaultDesktopDir(), name+".desktop")
}

// DefaultBinDir returns the default binary directory.
func DefaultBinDir() string {
	return paths.BinDir()
}

// Config represents the main declarative configuration file (deca.toml).
type Config struct {
	Schema        string             `toml:"$schema,omitempty" json:"$schema,omitempty"`
	BinDir        string             `toml:"bin_dir,omitempty" json:"bin_dir,omitempty"`
	OS            string             `toml:"os,omitempty" json:"os,omitempty"`
	Arch          string             `toml:"arch,omitempty" json:"arch,omitempty"`
	DownloadProxy string             `toml:"download_proxy,omitempty" json:"download_proxy,omitempty"`
	Packages      map[string]Package `toml:"packages" json:"packages"`
	Settings      Settings           `toml:"settings,omitempty" json:"settings,omitempty"`
	SystemInfo    *SystemInfo        `toml:"system_info,omitempty" json:"system_info,omitempty"`
}

// SystemInfo stores detected system information.
type SystemInfo struct {
	OS             string `toml:"os,omitempty" json:"os,omitempty"`
	Arch           string `toml:"arch,omitempty" json:"arch,omitempty"`
	Distribution   string `toml:"distribution,omitempty" json:"distribution,omitempty"`
	PackageManager string `toml:"package_manager,omitempty" json:"package_manager,omitempty"`
	BinDir         string `toml:"bin_dir,omitempty" json:"bin_dir,omitempty"`
}

// DesktopConfig represents .desktop file configuration (Linux).
type DesktopConfig struct {
	Name       string `toml:"name,omitempty" json:"name,omitempty"`
	Comment    string `toml:"comment,omitempty" json:"comment,omitempty"`
	Icon       string `toml:"icon,omitempty" json:"icon,omitempty"`
	Terminal   bool   `toml:"terminal,omitempty" json:"terminal,omitempty"`
	Categories string `toml:"categories,omitempty" json:"categories,omitempty"`
	MimeTypes  string `toml:"mime_types,omitempty" json:"mime_types,omitempty"`
}

// Package represents a single declarative package specification.
type Package struct {
	Repo        string         `toml:"repo" json:"repo"`
	Asset       string         `toml:"asset,omitempty" json:"asset,omitempty"`
	Version     string         `toml:"version,omitempty" json:"version,omitempty"`
	OS          string         `toml:"os,omitempty" json:"os,omitempty"`
	Arch        string         `toml:"arch,omitempty" json:"arch,omitempty"`
	InstallType string         `toml:"install_type,omitempty" json:"install_type,omitempty"`
	Bins        []string       `toml:"bins,omitempty" json:"bins,omitempty"`
	Desktop     *DesktopConfig `toml:"desktop,omitempty" json:"desktop,omitempty"`
	Versioned   bool           `toml:"versioned,omitempty" json:"versioned,omitempty"`
	Prerelease  bool           `toml:"prerelease,omitempty" json:"prerelease,omitempty"`
}

// IsShortFormat reports whether this package can be serialized as the compact
// `name = "owner/repo"` TOML string format without losing any configuration.
func (p Package) IsShortFormat() bool {
	return p.Repo != "" &&
		p.Asset == "" &&
		p.Version == "" &&
		p.OS == "" &&
		p.Arch == "" &&
		(p.InstallType == "" || p.InstallType == "auto") &&
		len(p.Bins) == 0 &&
		p.Desktop == nil &&
		!p.Versioned &&
		!p.Prerelease
}

// SpecHash computes a deterministic SHA-256 fingerprint of the declarative package fields
// that affect installation output (so the reconciler detects config drift even when version is unchanged).
func (p Package) SpecHash() string {
	type canonical struct {
		Repo        string         `json:"repo"`
		Asset       string         `json:"asset,omitempty"`
		Version     string         `json:"version,omitempty"`
		InstallType string         `json:"install_type,omitempty"`
		Bins        []string       `json:"bins,omitempty"`
		Desktop     *DesktopConfig `json:"desktop,omitempty"`
		Versioned   bool           `json:"versioned,omitempty"`
		Prerelease  bool           `json:"prerelease,omitempty"`
	}
	installType := strings.ToLower(strings.TrimSpace(p.InstallType))
	if installType == "auto" {
		installType = ""
	}
	bins := append([]string(nil), p.Bins...)
	sort.Strings(bins)

	payload, _ := json.Marshal(canonical{
		Repo:        strings.TrimSpace(p.Repo),
		Asset:       strings.TrimSpace(p.Asset),
		Version:     strings.TrimSpace(p.Version),
		InstallType: installType,
		Bins:        bins,
		Desktop:     p.Desktop,
		Versioned:   p.Versioned,
		Prerelease:  p.Prerelease,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:8])
}

// Settings represents optional global settings.
type Settings struct {
	AutoUpdate    bool   `toml:"auto_update,omitempty" json:"auto_update,omitempty"`
	CheckInterval string `toml:"check_interval,omitempty" json:"check_interval,omitempty"`
	Concurrency   int    `toml:"concurrency,omitempty" json:"concurrency,omitempty"`
}

// Load reads and parses the configuration file.
func Load(path string) (*Config, error) {
	data, err := configReadFile(path)
	if err != nil {
		return nil, err
	}

	var generic map[string]interface{}
	if err := toml.Unmarshal(data, &generic); err != nil {
		return nil, err
	}

	cfg := &Config{
		Schema:        getString(generic, "$schema"),
		BinDir:        getString(generic, "bin_dir"),
		OS:            getString(generic, "os"),
		Arch:          getString(generic, "arch"),
		DownloadProxy: getString(generic, "download_proxy"),
		Packages:      make(map[string]Package),
	}

	// Set runtime defaults when omitted.
	if cfg.BinDir == "" {
		cfg.BinDir = DefaultBinDir()
	}
	if cfg.OS == "" {
		cfg.OS = runtime.GOOS
	}
	if cfg.Arch == "" {
		cfg.Arch = runtime.GOARCH
	}

	// Parse packages - handle both string and table formats.
	if packages, ok := generic["packages"].(map[string]interface{}); ok {
		for name, value := range packages {
			pkg := Package{}
			switch v := value.(type) {
			case string:
				pkg.Repo = v
			case map[string]interface{}:
				pkg.Repo = getString(v, "repo")
				pkg.Asset = getString(v, "asset")
				pkg.Version = getString(v, "version")
				pkg.OS = getString(v, "os")
				pkg.Arch = getString(v, "arch")
				pkg.InstallType = getString(v, "install_type")
				pkg.Bins = getStringSlice(v, "bins")
				pkg.Versioned = getBool(v, "versioned")
				pkg.Prerelease = getBool(v, "prerelease")
				if desktop, ok := v["desktop"].(map[string]interface{}); ok {
					pkg.Desktop = &DesktopConfig{
						Name:       getString(desktop, "name"),
						Comment:    getString(desktop, "comment"),
						Icon:       getString(desktop, "icon"),
						Terminal:   getBool(desktop, "terminal"),
						Categories: getString(desktop, "categories"),
						MimeTypes:  getString(desktop, "mime_types"),
					}
				}
			}
			cfg.Packages[name] = pkg
		}
	}

	// Parse settings.
	if settings, ok := generic["settings"].(map[string]interface{}); ok {
		cfg.Settings.AutoUpdate = getBool(settings, "auto_update")
		cfg.Settings.CheckInterval = getString(settings, "check_interval")
		cfg.Settings.Concurrency = getInt(settings, "concurrency")
	}

	// Parse system_info.
	if systemInfo, ok := generic["system_info"].(map[string]interface{}); ok {
		cfg.SystemInfo = &SystemInfo{
			OS:             getString(systemInfo, "os"),
			Arch:           getString(systemInfo, "arch"),
			Distribution:   getString(systemInfo, "distribution"),
			PackageManager: getString(systemInfo, "package_manager"),
			BinDir:         getString(systemInfo, "bin_dir"),
		}
	}

	return cfg, nil
}

func getBool(m map[string]interface{}, key string) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func getInt(m map[string]interface{}, key string) int {
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func getStringSlice(m map[string]interface{}, key string) []string {
	raw, ok := m[key]
	if !ok {
		return nil
	}
	items, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// LoadDefault loads the default configuration file.
func LoadDefault() (*Config, error) {
	configPath := filepath.Join(DefaultConfigDir(), "deca.toml")
	return Load(configPath)
}

// Save writes the configuration to a file atomically in a clean, deterministic TOML format
// that preserves compact `name = "owner/repo"` entries for simple packages and omits empty fields.
func Save(cfg *Config, path string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	content := renderConfigTOML(cfg)
	return paths.AtomicWriteFile(path, []byte(content), 0644)
}

func renderConfigTOML(cfg *Config) string {
	var b strings.Builder

	if cfg.Schema != "" {
		fmt.Fprintf(&b, "\"$schema\" = %q\n", cfg.Schema)
	}
	if cfg.BinDir != "" {
		fmt.Fprintf(&b, "bin_dir = %q\n", cfg.BinDir)
	}
	if cfg.OS != "" {
		fmt.Fprintf(&b, "os = %q\n", cfg.OS)
	}
	if cfg.Arch != "" {
		fmt.Fprintf(&b, "arch = %q\n", cfg.Arch)
	}
	if cfg.DownloadProxy != "" {
		fmt.Fprintf(&b, "download_proxy = %q\n", cfg.DownloadProxy)
	}

	// Render [packages]
	names := make([]string, 0, len(cfg.Packages))
	for name := range cfg.Packages {
		names = append(names, name)
	}
	sort.Strings(names)

	var simpleNames []string
	var desktopNames []string
	for _, name := range names {
		pkg := cfg.Packages[name]
		if pkg.Desktop != nil {
			desktopNames = append(desktopNames, name)
		} else {
			simpleNames = append(simpleNames, name)
		}
	}

	if b.Len() > 0 {
		b.WriteString("\n")
	}
	b.WriteString("[packages]\n")
	for _, name := range simpleNames {
		pkg := cfg.Packages[name]
		key := formatTOMLKey(name)
		if pkg.IsShortFormat() {
			fmt.Fprintf(&b, "%s = %q\n", key, pkg.Repo)
		} else {
			fmt.Fprintf(&b, "%s = %s\n", key, formatInlinePackage(pkg))
		}
	}

	// Packages with nested [packages.<name>.desktop] render as full subtables for readability.
	for _, name := range desktopNames {
		pkg := cfg.Packages[name]
		key := formatTOMLKey(name)
		fmt.Fprintf(&b, "\n[packages.%s]\n", key)
		writePackageTableFields(&b, pkg)
		if pkg.Desktop != nil {
			fmt.Fprintf(&b, "\n[packages.%s.desktop]\n", key)
			if pkg.Desktop.Name != "" {
				fmt.Fprintf(&b, "name = %q\n", pkg.Desktop.Name)
			}
			if pkg.Desktop.Comment != "" {
				fmt.Fprintf(&b, "comment = %q\n", pkg.Desktop.Comment)
			}
			if pkg.Desktop.Icon != "" {
				fmt.Fprintf(&b, "icon = %q\n", pkg.Desktop.Icon)
			}
			if pkg.Desktop.Terminal {
				b.WriteString("terminal = true\n")
			}
			if pkg.Desktop.Categories != "" {
				fmt.Fprintf(&b, "categories = %q\n", pkg.Desktop.Categories)
			}
			if pkg.Desktop.MimeTypes != "" {
				fmt.Fprintf(&b, "mime_types = %q\n", pkg.Desktop.MimeTypes)
			}
		}
	}

	// Render [settings] only when any setting is non-zero.
	if cfg.Settings.AutoUpdate || cfg.Settings.CheckInterval != "" || cfg.Settings.Concurrency > 0 {
		b.WriteString("\n[settings]\n")
		if cfg.Settings.AutoUpdate {
			b.WriteString("auto_update = true\n")
		}
		if cfg.Settings.CheckInterval != "" {
			fmt.Fprintf(&b, "check_interval = %q\n", cfg.Settings.CheckInterval)
		}
		if cfg.Settings.Concurrency > 0 {
			fmt.Fprintf(&b, "concurrency = %d\n", cfg.Settings.Concurrency)
		}
	}

	// Render [system_info] if present.
	if cfg.SystemInfo != nil {
		b.WriteString("\n[system_info]\n")
		if cfg.SystemInfo.OS != "" {
			fmt.Fprintf(&b, "os = %q\n", cfg.SystemInfo.OS)
		}
		if cfg.SystemInfo.Arch != "" {
			fmt.Fprintf(&b, "arch = %q\n", cfg.SystemInfo.Arch)
		}
		if cfg.SystemInfo.Distribution != "" {
			fmt.Fprintf(&b, "distribution = %q\n", cfg.SystemInfo.Distribution)
		}
		if cfg.SystemInfo.PackageManager != "" {
			fmt.Fprintf(&b, "package_manager = %q\n", cfg.SystemInfo.PackageManager)
		}
		if cfg.SystemInfo.BinDir != "" {
			fmt.Fprintf(&b, "bin_dir = %q\n", cfg.SystemInfo.BinDir)
		}
	}

	return b.String()
}

func formatInlinePackage(pkg Package) string {
	var fields []string
	if pkg.Repo != "" {
		fields = append(fields, fmt.Sprintf("repo = %q", pkg.Repo))
	}
	if pkg.Version != "" {
		fields = append(fields, fmt.Sprintf("version = %q", pkg.Version))
	}
	if pkg.Asset != "" {
		fields = append(fields, fmt.Sprintf("asset = %q", pkg.Asset))
	}
	if pkg.OS != "" {
		fields = append(fields, fmt.Sprintf("os = %q", pkg.OS))
	}
	if pkg.Arch != "" {
		fields = append(fields, fmt.Sprintf("arch = %q", pkg.Arch))
	}
	if pkg.InstallType != "" && pkg.InstallType != "auto" {
		fields = append(fields, fmt.Sprintf("install_type = %q", pkg.InstallType))
	}
	if len(pkg.Bins) > 0 {
		quoted := make([]string, len(pkg.Bins))
		for i, bin := range pkg.Bins {
			quoted[i] = fmt.Sprintf("%q", bin)
		}
		fields = append(fields, fmt.Sprintf("bins = [%s]", strings.Join(quoted, ", ")))
	}
	if pkg.Versioned {
		fields = append(fields, "versioned = true")
	}
	if pkg.Prerelease {
		fields = append(fields, "prerelease = true")
	}
	return "{ " + strings.Join(fields, ", ") + " }"
}

func writePackageTableFields(b *strings.Builder, pkg Package) {
	if pkg.Repo != "" {
		fmt.Fprintf(b, "repo = %q\n", pkg.Repo)
	}
	if pkg.Version != "" {
		fmt.Fprintf(b, "version = %q\n", pkg.Version)
	}
	if pkg.Asset != "" {
		fmt.Fprintf(b, "asset = %q\n", pkg.Asset)
	}
	if pkg.OS != "" {
		fmt.Fprintf(b, "os = %q\n", pkg.OS)
	}
	if pkg.Arch != "" {
		fmt.Fprintf(b, "arch = %q\n", pkg.Arch)
	}
	if pkg.InstallType != "" && pkg.InstallType != "auto" {
		fmt.Fprintf(b, "install_type = %q\n", pkg.InstallType)
	}
	if len(pkg.Bins) > 0 {
		quoted := make([]string, len(pkg.Bins))
		for i, bin := range pkg.Bins {
			quoted[i] = fmt.Sprintf("%q", bin)
		}
		fmt.Fprintf(b, "bins = [%s]\n", strings.Join(quoted, ", "))
	}
	if pkg.Versioned {
		b.WriteString("versioned = true\n")
	}
	if pkg.Prerelease {
		b.WriteString("prerelease = true\n")
	}
}

func formatTOMLKey(key string) string {
	if key == "" {
		return `""`
	}
	for _, r := range key {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return fmt.Sprintf("%q", key)
		}
	}
	return key
}

// PackageRef returns a reference string for the package (for display).
func (p *Package) PackageRef() string {
	if p.Repo != "" {
		return p.Repo
	}
	return ""
}

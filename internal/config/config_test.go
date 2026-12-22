package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSimpleConfig(t *testing.T) {
	content := `
bin_dir = "/test/bin"

[packages]
eza = "eza-community/eza"
bat = "sharkdp/bat"
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "deca.toml")
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	if cfg.BinDir != "/test/bin" {
		t.Errorf("expected bin_dir '/test/bin', got '%s'", cfg.BinDir)
	}

	if len(cfg.Packages) != 2 {
		t.Errorf("expected 2 packages, got %d", len(cfg.Packages))
	}

	if pkg, ok := cfg.Packages["eza"]; !ok || pkg.Repo != "eza-community/eza" {
		t.Errorf("expected eza package to point to 'eza-community/eza'")
	}

	if pkg, ok := cfg.Packages["bat"]; !ok || pkg.Repo != "sharkdp/bat" {
		t.Errorf("expected bat package to point to 'sharkdp/bat'")
	}
}

func TestLoadFullConfig(t *testing.T) {
	content := `
bin_dir = "/usr/local/bin"
os = "linux"
arch = "amd64"

[packages]
zellij = { repo = "zellij-org/zellij", asset = "zellij.*x86_64" }
neovim = { repo = "neovim/neovim", version = "0.9.5", os = "linux", arch = "amd64" }
wezterm = { repo = "wez/wezterm", prerelease = true }

[settings]
auto_update = true
check_interval = "24h"

[system_info]
os = "linux"
arch = "amd64"
distribution = "ubuntu"
package_manager = "apt"
bin_dir = "/usr/local/bin"
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "deca.toml")
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	if cfg.BinDir != "/usr/local/bin" {
		t.Errorf("expected bin_dir '/usr/local/bin', got '%s'", cfg.BinDir)
	}

	if !cfg.Settings.AutoUpdate {
		t.Error("expected auto_update to be true")
	}

	if cfg.Settings.CheckInterval != "24h" {
		t.Errorf("expected check_interval '24h', got '%s'", cfg.Settings.CheckInterval)
	}

	if cfg.SystemInfo == nil {
		t.Fatal("expected system_info to be loaded")
	}
	if cfg.SystemInfo.Distribution != "ubuntu" {
		t.Errorf("expected system_info distribution 'ubuntu', got '%s'", cfg.SystemInfo.Distribution)
	}
	if cfg.SystemInfo.PackageManager != "apt" {
		t.Errorf("expected system_info package_manager 'apt', got '%s'", cfg.SystemInfo.PackageManager)
	}

	zellij, ok := cfg.Packages["zellij"]
	if !ok {
		t.Fatal("zellij package not found")
	}
	if zellij.Repo != "zellij-org/zellij" {
		t.Errorf("expected zellij repo 'zellij-org/zellij', got '%s'", zellij.Repo)
	}
	if zellij.Asset != "zellij.*x86_64" {
		t.Errorf("expected zellij asset 'zellij.*x86_64', got '%s'", zellij.Asset)
	}

	neovim, ok := cfg.Packages["neovim"]
	if !ok {
		t.Fatal("neovim package not found")
	}
	if neovim.Version != "0.9.5" {
		t.Errorf("expected neovim version '0.9.5', got '%s'", neovim.Version)
	}
	if neovim.OS != "linux" {
		t.Errorf("expected neovim os 'linux', got '%s'", neovim.OS)
	}
	if neovim.Arch != "amd64" {
		t.Errorf("expected neovim arch 'amd64', got '%s'", neovim.Arch)
	}

	wezterm, ok := cfg.Packages["wezterm"]
	if !ok {
		t.Fatal("wezterm package not found")
	}
	if !wezterm.Prerelease {
		t.Error("expected wezterm prerelease to be true")
	}
}

func TestDefaultBinDir(t *testing.T) {
	// Just verify it returns a non-empty string
	dir := DefaultBinDir()
	if dir == "" {
		t.Error("expected non-empty bin dir")
	}
}

func TestLoadNonExistent(t *testing.T) {
	_, err := Load("/nonexistent/path/deca.toml")
	if err == nil {
		t.Error("expected error for non-existent file")
	}
}

func TestPackageRef(t *testing.T) {
	pkg := Package{Repo: "owner/repo"}
	if ref := pkg.PackageRef(); ref != "owner/repo" {
		t.Errorf("expected 'owner/repo', got '%s'", ref)
	}

	emptyPkg := Package{}
	if ref := emptyPkg.PackageRef(); ref != "" {
		t.Errorf("expected empty string, got '%s'", ref)
	}
}

func TestDefaultDirsAndSaveLoadDefault(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpDir, "LocalAppData"))

	if got := DefaultConfigDir(); got != filepath.Join(tmpDir, ".config", "deca") {
		t.Fatalf("DefaultConfigDir = %s", got)
	}
	if got := DefaultDataDir(); got != filepath.Join(tmpDir, ".local", "share", "deca") {
		t.Fatalf("DefaultDataDir = %s", got)
	}
	if got := DefaultPackagesDir(); got != filepath.Join(tmpDir, ".local", "share", "deca", "packages") {
		t.Fatalf("DefaultPackagesDir = %s", got)
	}
	if got := DefaultDesktopDir(); got != filepath.Join(tmpDir, ".local", "share", "applications") {
		t.Fatalf("DefaultDesktopDir = %s", got)
	}
	if got := DesktopEntryPath("tool"); got != filepath.Join(tmpDir, ".local", "share", "applications", "tool.desktop") {
		t.Fatalf("DesktopEntryPath = %s", got)
	}

	cfg := &Config{
		Schema:        "deca.schema.json",
		BinDir:        filepath.Join(tmpDir, "bin"),
		OS:            "linux",
		Arch:          "amd64",
		DownloadProxy: "https://ghfast.top",
		Settings: Settings{
			AutoUpdate:    true,
			CheckInterval: "24h",
			Concurrency:   4,
		},
		SystemInfo: &SystemInfo{
			OS:             "linux",
			Arch:           "amd64",
			Distribution:   "ubuntu",
			PackageManager: "apt",
			BinDir:         filepath.Join(tmpDir, "bin"),
		},
		Packages: map[string]Package{
			"tool": {Repo: "owner/tool"},
			"ripgrep": {
				Repo:        "BurntSushi/ripgrep",
				Version:     "14.1.0",
				Asset:       "*musl*.tar.gz",
				OS:          "linux || darwin",
				Arch:        "amd64",
				InstallType: "portable",
				Bins:        []string{"rg"},
				Versioned:   true,
				Prerelease:  true,
			},
			"gui.app": {
				Repo:        "owner/gui",
				Asset:       "*.AppImage",
				InstallType: "portable",
				Bins:        []string{"gui-app"},
				Versioned:   true,
				Prerelease:  true,
				Desktop: &DesktopConfig{
					Name:       "GUI App",
					Comment:    "A GUI app",
					Icon:       "gui",
					Terminal:   true,
					Categories: "Utility",
					MimeTypes:  "text/plain",
				},
			},
		},
	}
	path := filepath.Join(DefaultConfigDir(), "deca.toml")
	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `tool = "owner/tool"`) {
		t.Fatalf("expected short format in saved TOML, got:\n%s", string(raw))
	}

	loaded, err := LoadDefault()
	if err != nil {
		t.Fatalf("LoadDefault failed: %v", err)
	}
	if loaded.Packages["tool"].Repo != "owner/tool" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	if loaded.DownloadProxy != "https://ghfast.top" || loaded.Settings.Concurrency != 4 {
		t.Fatalf("unexpected proxy/settings: %+v", loaded)
	}
	if len(loaded.Packages["ripgrep"].Bins) != 1 || loaded.Packages["ripgrep"].Bins[0] != "rg" {
		t.Fatalf("expected ripgrep bins [rg], got %+v", loaded.Packages["ripgrep"].Bins)
	}
	if loaded.Packages["gui.app"].Desktop == nil || loaded.Packages["gui.app"].Desktop.Name != "GUI App" {
		t.Fatalf("expected desktop config preserved, got %+v", loaded.Packages["gui.app"].Desktop)
	}
	if err := Save(nil, path); err == nil {
		t.Fatal("expected error when saving nil config")
	}
}

func TestPackageSpecHashAndShortFormat(t *testing.T) {
	p1 := Package{Repo: "owner/tool"}
	p2 := Package{Repo: "owner/tool", InstallType: "auto"}
	p3 := Package{Repo: "owner/tool", Asset: "*.tar.gz"}

	if !p1.IsShortFormat() || !p2.IsShortFormat() {
		t.Fatal("expected simple packages to use short format")
	}
	if p3.IsShortFormat() {
		t.Fatal("expected package with asset pattern not to be short format")
	}
	if p1.SpecHash() != p2.SpecHash() {
		t.Fatalf("auto install_type should normalize to same SpecHash: %s vs %s", p1.SpecHash(), p2.SpecHash())
	}
	if p1.SpecHash() == p3.SpecHash() {
		t.Fatal("expected different SpecHash when asset pattern changes")
	}
}

func TestLoadInvalidTOML(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "broken.toml")
	if err := os.WriteFile(configPath, []byte("[packages\ninvalid"), 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	_, err := Load(configPath)
	if err == nil {
		t.Fatal("expected parse error")
	}
}

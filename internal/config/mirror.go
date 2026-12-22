package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kusutori/deca/internal/paths"
	"github.com/pelletier/go-toml/v2"
)

// Mirror represents a GitHub mirror or download proxy source.
type Mirror struct {
	Name string `toml:"name"`
	URL  string `toml:"url"`
	// APIURL is the GitHub-compatible API base URL (e.g., https://api.github.com).
	APIURL string `toml:"api_url"`
	// DownloadURL is the asset download URL pattern.
	// Supported placeholders: {url}, {owner}, {repo}, {tag}, {asset}.
	DownloadURL string `toml:"download_url"`
}

// TransformURL rewrites an original GitHub download URL using this mirror's DownloadURL template.
func (m *Mirror) TransformURL(originalURL, owner, repo, tag string) string {
	if m == nil || m.Name == "GitHub (Official)" || m.DownloadURL == "" {
		return originalURL
	}

	assetName := originalURL
	if idx := strings.LastIndex(originalURL, "/"); idx >= 0 {
		assetName = originalURL[idx+1:]
	}

	u := m.DownloadURL
	u = strings.ReplaceAll(u, "{url}", originalURL)
	u = strings.ReplaceAll(u, "{owner}", owner)
	u = strings.ReplaceAll(u, "{repo}", repo)
	u = strings.ReplaceAll(u, "{tag}", tag)
	u = strings.ReplaceAll(u, "{asset}", assetName)
	return u
}

// ApplyDownloadProxy prefixes a GitHub download URL with a generic proxy base URL
// (for example "https://ghfast.top" -> "https://ghfast.top/https://github.com/...").
func ApplyDownloadProxy(proxy, originalURL string) string {
	proxy = strings.TrimSpace(proxy)
	if proxy == "" || originalURL == "" {
		return originalURL
	}
	if strings.Contains(proxy, "{url}") {
		return strings.ReplaceAll(proxy, "{url}", originalURL)
	}
	return strings.TrimRight(proxy, "/") + "/" + originalURL
}

// DefaultMirrors returns the built-in mirror list (keeping only official + generic proxy examples).
func DefaultMirrors() []Mirror {
	return []Mirror{
		{
			Name:        "GitHub (Official)",
			URL:         "https://github.com",
			APIURL:      "https://api.github.com",
			DownloadURL: "https://github.com/{owner}/{repo}/releases/download/{tag}/{asset}",
		},
		{
			Name:        "GitHub Fast (China)",
			URL:         "https://ghfast.top",
			APIURL:      "https://api.github.com",
			DownloadURL: "https://ghfast.top/https://github.com/{owner}/{repo}/releases/download/{tag}/{asset}",
		},
	}
}

// GetMirrorByName returns a mirror by name.
func GetMirrorByName(name string, mirrors []Mirror) *Mirror {
	for i := range mirrors {
		if mirrors[i].Name == name {
			return &mirrors[i]
		}
	}
	return nil
}

// MirrorConfig represents the mirror configuration file.
type MirrorConfig struct {
	Mirrors     []Mirror `toml:"mirrors"`
	CurrentName string   `toml:"current"`
}

// LoadMirrorConfig loads the mirror configuration from path.
func LoadMirrorConfig(path string) (*MirrorConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultMirrorConfig(), nil
		}
		return nil, fmt.Errorf("failed to read mirror config: %w", err)
	}

	var cfg MirrorConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return DefaultMirrorConfig(), nil
	}

	if len(cfg.Mirrors) == 0 {
		cfg.Mirrors = DefaultMirrors()
	} else {
		cfg.Mirrors = normalizeMirrors(cfg.Mirrors)
	}

	if cfg.CurrentName == "" {
		cfg.CurrentName = "GitHub (Official)"
	}

	return &cfg, nil
}

func normalizeMirrors(mirrors []Mirror) []Mirror {
	defaults := DefaultMirrors()
	result := make([]Mirror, 0, len(mirrors))
	for _, m := range mirrors {
		normalized := m
		if def := GetMirrorByName(m.Name, defaults); def != nil {
			normalized = applyMirrorDefaults(m, *def)
		}
		result = append(result, normalized)
	}
	return result
}

func applyMirrorDefaults(current, def Mirror) Mirror {
	if current.URL == "" {
		current.URL = def.URL
	}
	if current.APIURL == "" {
		current.APIURL = def.APIURL
	}
	if current.DownloadURL == "" {
		current.DownloadURL = def.DownloadURL
	}

	// Fix known legacy patterns for GitHub Fast.
	if current.Name == "GitHub Fast (China)" {
		if strings.Contains(current.DownloadURL, "{url}") || strings.Contains(current.DownloadURL, "ghfast.top/{owner}") {
			current.DownloadURL = def.DownloadURL
		}
		if current.APIURL == "https://ghfast.top" {
			current.APIURL = def.APIURL
		}
	}

	return current
}

// DefaultMirrorConfig returns the default mirror configuration.
func DefaultMirrorConfig() *MirrorConfig {
	return &MirrorConfig{
		Mirrors:     DefaultMirrors(),
		CurrentName: "GitHub (Official)",
	}
}

// LoadCurrentMirror loads the active mirror from disk, falling back to defaults.
func LoadCurrentMirror() *Mirror {
	cfg, err := LoadMirrorConfig(GetMirrorPath())
	if err != nil {
		return DefaultMirrorConfig().GetCurrentMirror()
	}
	current := cfg.GetCurrentMirror()
	if current == nil {
		return DefaultMirrorConfig().GetCurrentMirror()
	}
	return current
}

// GetCurrentMirror returns the currently selected mirror.
func (c *MirrorConfig) GetCurrentMirror() *Mirror {
	return GetMirrorByName(c.CurrentName, c.Mirrors)
}

// GetMirrorPath returns the path to the mirror config file.
func GetMirrorPath() string {
	return filepath.Join(paths.ConfigDir(), "mirrors.toml")
}

// SaveMirrorConfig saves the mirror configuration atomically.
func SaveMirrorConfig(path string, cfg *MirrorConfig) error {
	data, err := toml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal mirror config: %w", err)
	}
	return paths.AtomicWriteFile(path, data, 0644)
}

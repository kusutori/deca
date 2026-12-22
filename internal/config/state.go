package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kusutori/deca/internal/paths"
)

var (
	stateReadFile  = os.ReadFile
	stateWriteFunc = paths.AtomicWriteFile
)

// InstallType represents how a package was installed.
type InstallType string

const (
	InstallTypeBinary           InstallType = "binary"            // Extracted from archive or single executable in package store
	InstallTypeAppImage         InstallType = "appimage"          // AppImage executable
	InstallTypeSystem           InstallType = "system"            // System package (.deb/.rpm)
	InstallTypeSingle           InstallType = "single"            // Single binary file (legacy alias)
	InstallTypeWindowsMSI       InstallType = "windows-msi"       // Windows MSI package
	InstallTypeWindowsInstaller InstallType = "windows-installer" // Interactive Windows installer
)

// InstalledPackage represents the persisted installation state of a single package.
type InstalledPackage struct {
	Repo                string      `json:"repo"`
	Version             string      `json:"version"`
	AssetName           string      `json:"asset_name,omitempty"`
	SHA256              string      `json:"sha256,omitempty"`
	SpecHash            string      `json:"spec_hash,omitempty"`
	InstallType         InstallType `json:"install_type"`
	InstalledAt         time.Time   `json:"installed_at"`
	SystemPkgName       string      `json:"system_pkg_name,omitempty"`
	PackageManager      string      `json:"package_manager,omitempty"`
	VersionedBinaryPath string      `json:"versioned_binary_path,omitempty"`
	InstallRoot         string      `json:"install_root,omitempty"`
	ExposedPath         string      `json:"exposed_path,omitempty"`
	ExposedBins         []string    `json:"exposed_bins,omitempty"`
	DesktopPath         string      `json:"desktop_path,omitempty"`
	ProductCode         string      `json:"product_code,omitempty"`
	LinkType            string      `json:"link_type,omitempty"`
}

// EffectiveExposedBins returns all exposed binary paths recorded for this package,
// falling back to ExposedPath for legacy state files.
func (p InstalledPackage) EffectiveExposedBins() []string {
	if len(p.ExposedBins) > 0 {
		return append([]string(nil), p.ExposedBins...)
	}
	if p.ExposedPath != "" {
		return []string{p.ExposedPath}
	}
	return nil
}

// State represents the thread-safe installation state persisted at state.json.
type State struct {
	mu       sync.RWMutex
	Packages map[string]InstalledPackage `json:"packages"`
}

// NewState constructs an initialized empty State.
func NewState() *State {
	return &State{Packages: make(map[string]InstalledPackage)}
}

// LoadState reads the state file. If the file does not exist, an empty State is returned.
func LoadState(path string) (*State, error) {
	data, err := stateReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return NewState(), nil
		}
		return nil, err
	}

	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}

	if state.Packages == nil {
		state.Packages = make(map[string]InstalledPackage)
	}

	return &state, nil
}

// SaveState writes the state to a file atomically and thread-safely.
func (s *State) SaveState(path string) error {
	s.mu.RLock()
	snapshot := struct {
		Packages map[string]InstalledPackage `json:"packages"`
	}{
		Packages: make(map[string]InstalledPackage, len(s.Packages)),
	}
	for k, v := range s.Packages {
		snapshot.Packages[k] = v
	}
	s.mu.RUnlock()

	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}

	return stateWriteFunc(path, data, 0644)
}

// DefaultStatePath returns the default state file path.
func DefaultStatePath() string {
	return filepath.Join(DefaultStateDir(), "state.json")
}

// SetPackage updates or adds a package to the state safely.
func (s *State) SetPackage(name string, pkg InstalledPackage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Packages == nil {
		s.Packages = make(map[string]InstalledPackage)
	}
	s.Packages[name] = pkg
}

// RemovePackage removes a package from the state safely.
func (s *State) RemovePackage(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.Packages, name)
}

// GetPackage returns a package from the state safely.
func (s *State) GetPackage(name string) (InstalledPackage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pkg, ok := s.Packages[name]
	return pkg, ok
}

// Snapshot returns a shallow copy of the installed packages map for safe iteration.
func (s *State) Snapshot() map[string]InstalledPackage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]InstalledPackage, len(s.Packages))
	for k, v := range s.Packages {
		out[k] = v
	}
	return out
}

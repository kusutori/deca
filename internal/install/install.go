package install

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/download"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/paths"
	"github.com/kusutori/deca/internal/ui"
)

var (
	execCommandFunc  = exec.Command
	execLookPathFunc = exec.LookPath
	getuidFunc       = syscall.Getuid
	runtimeGOOS      = runtime.GOOS
	runtimeGOARCH    = runtime.GOARCH
)

// Installer manages package installation, exposure into BinDir, verification, and removal.
type Installer struct {
	BinDir   string
	StoreDir string
	Fetcher  *download.Fetcher
}

// NewInstaller creates an Installer using the default package store and fetcher.
func NewInstaller(binDir string) *Installer {
	return &Installer{
		BinDir:   binDir,
		StoreDir: paths.PackagesDir(),
		Fetcher:  download.NewFetcher(nil),
	}
}

// NewInstallerWithOptions creates an Installer with explicit store directory and fetcher.
func NewInstallerWithOptions(binDir, storeDir string, fetcher *download.Fetcher) *Installer {
	if storeDir == "" {
		storeDir = paths.PackagesDir()
	}
	if fetcher == nil {
		fetcher = download.NewFetcher(nil)
	}
	return &Installer{
		BinDir:   binDir,
		StoreDir: storeDir,
		Fetcher:  fetcher,
	}
}

func (i *Installer) storeDir() string {
	if i.StoreDir != "" {
		return paths.Expand(i.StoreDir)
	}
	return paths.PackagesDir()
}

func (i *Installer) fetcher() *download.Fetcher {
	if i.Fetcher != nil {
		return i.Fetcher
	}
	return download.NewFetcher(nil)
}

// InstallOptions controls per-package installation behavior.
type InstallOptions struct {
	InstallType    string
	Bins           []string
	Versioned      bool
	ChecksumAssets []github.AssetInfo
	ShowProgress   *bool
}

// InstallResult contains the outcome and persisted metadata of an installation.
type InstallResult struct {
	Name                string
	Version             string
	BinaryPath          string
	AssetName           string
	SHA256              string
	InstallType         config.InstallType
	SystemPkgName       string
	PackageManager      string
	VersionedBinaryPath string
	InstallRoot         string
	ExposedPath         string
	ExposedBins         []string
	ProductCode         string
	LinkType            string
}

// Install installs a package using default options (backward-compatible wrapper).
func (i *Installer) Install(name string, release *github.ReleaseInfo, asset *github.AssetInfo, installTypePreference ...string) (*InstallResult, error) {
	opts := InstallOptions{}
	if len(installTypePreference) > 0 {
		opts.InstallType = installTypePreference[0]
	}
	return i.InstallWithOptions(context.Background(), name, release, asset, opts)
}

// InstallWithOptions downloads, verifies, stores, and exposes a release asset.
func (i *Installer) InstallWithOptions(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, opts InstallOptions) (*InstallResult, error) {
	binDir := paths.Expand(i.BinDir)
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create bin directory: %w", err)
	}

	if strings.HasSuffix(strings.ToLower(asset.Name), ".appimage") {
		return i.installAppImage(ctx, name, release, asset, binDir, opts)
	}

	if runtimeGOOS == "windows" {
		mode, err := resolveWindowsInstallMode(asset.Name, opts.InstallType)
		if err != nil {
			return nil, err
		}
		switch mode {
		case "msi":
			return i.installWindowsMSI(ctx, name, release, asset, opts)
		case "installer":
			return i.installWindowsInstaller(ctx, name, release, asset, opts)
		default:
			return i.installPortable(ctx, name, release, asset, binDir, opts)
		}
	}

	if pkgType := DetectPackageType(asset.Name); pkgType != "" {
		return i.installSystemPackage(ctx, name, release, asset, pkgType, opts)
	}

	return i.installPortable(ctx, name, release, asset, binDir, opts)
}

// PackageInstallRoot returns the versioned store directory for a package:
// <StoreDir>/<sanitizedName>/<sanitizedVersion>.
func (i *Installer) PackageInstallRoot(name, version string) string {
	return filepath.Join(i.storeDir(), paths.SanitizeSegment(name), paths.SanitizeSegment(version))
}

// installPortable installs archive or single-binary packages into the unified versioned store
// and atomically exposes binaries into binDir (symlinks on Unix, hardlinks/copies on Windows).
func (i *Installer) installPortable(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, binDir string, opts InstallOptions) (*InstallResult, error) {
	repoRef := repoSlug(release)
	res, err := i.fetcher().Fetch(ctx, download.FetchOptions{
		Repo:           repoRef,
		Version:        release.TagName,
		Asset:          asset,
		ChecksumAssets: opts.ChecksumAssets,
		Extract:        true,
		ShowProgress:   opts.ShowProgress,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to download: %w", err)
	}
	defer os.RemoveAll(res.TempDir)

	installRoot := i.PackageInstallRoot(name, release.TagName)
	if err := os.MkdirAll(filepath.Dir(installRoot), 0755); err != nil {
		return nil, fmt.Errorf("failed to create package store dir: %w", err)
	}

	// Stage into a sibling temp directory, then swap into place atomically.
	stageDir, err := os.MkdirTemp(filepath.Dir(installRoot), ".stage-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create staging dir: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	files := res.Files
	if len(files) == 0 {
		files = []string{filepath.Base(res.Path)}
	}
	if err := copyExtractedFiles(res.TempDir, stageDir, files); err != nil {
		return nil, fmt.Errorf("failed to stage package files: %w", err)
	}

	if err := os.RemoveAll(installRoot); err != nil {
		return nil, fmt.Errorf("failed to replace existing version dir: %w", err)
	}
	if err := os.Rename(stageDir, installRoot); err != nil {
		return nil, fmt.Errorf("failed to commit package store dir: %w", err)
	}
	cleanupStage = false

	// Resolve which binaries to expose into binDir.
	exposures, err := resolveExposures(name, installRoot, files, opts.Bins, runtimeGOOS)
	if err != nil {
		return nil, err
	}

	exposedPaths := make([]string, 0, len(exposures))
	var primaryTarget string
	var linkType string

	for idx, exp := range exposures {
		if runtimeGOOS != "windows" {
			if err := os.Chmod(exp.storePath, 0755); err != nil {
				return nil, fmt.Errorf("failed to set executable permission on %s: %w", exp.storePath, err)
			}
		}
		exposedPath := filepath.Join(binDir, exp.exposedName)
		lt, err := exposeBinary(exp.storePath, exposedPath, runtimeGOOS)
		if err != nil {
			return nil, err
		}
		if idx == 0 {
			primaryTarget = exp.storePath
			linkType = lt
		}
		exposedPaths = append(exposedPaths, exposedPath)
	}

	// Optional versioned alias in binDir (e.g. eza-v0.20.0 -> store binary).
	var versionedLinkPath string
	if opts.Versioned && primaryTarget != "" {
		versionedName := name + "-" + release.TagName
		if runtimeGOOS == "windows" {
			versionedName += ".exe"
		}
		versionedLinkPath = filepath.Join(binDir, versionedName)
		if _, err := exposeBinary(primaryTarget, versionedLinkPath, runtimeGOOS); err != nil {
			return nil, fmt.Errorf("failed to create versioned alias: %w", err)
		}
	}

	primaryExposed := ""
	if len(exposedPaths) > 0 {
		primaryExposed = exposedPaths[0]
	}

	return &InstallResult{
		Name:                name,
		Version:             release.TagName,
		BinaryPath:          primaryExposed,
		ExposedPath:         primaryExposed,
		ExposedBins:         exposedPaths,
		AssetName:           asset.Name,
		SHA256:              res.SHA256,
		InstallType:         config.InstallTypeBinary,
		InstallRoot:         installRoot,
		VersionedBinaryPath: versionedLinkPath,
		LinkType:            linkType,
	}, nil
}

type binaryExposure struct {
	storePath   string
	exposedName string
}

func resolveExposures(pkgName, installRoot string, files []string, configuredBins []string, goos string) ([]binaryExposure, error) {
	withExt := func(n string) string {
		if goos == "windows" && !strings.HasSuffix(strings.ToLower(n), ".exe") {
			return n + ".exe"
		}
		return n
	}

	if len(configuredBins) > 0 {
		exposures := make([]binaryExposure, 0, len(configuredBins))
		for _, spec := range configuredBins {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				continue
			}
			srcSpec := spec
			dstName := filepath.Base(spec)
			if idx := strings.IndexByte(spec, ':'); idx > 0 {
				srcSpec = strings.TrimSpace(spec[:idx])
				dstName = strings.TrimSpace(spec[idx+1:])
			}

			// First check direct relative path inside installRoot.
			candidate := filepath.Join(installRoot, filepath.Clean(srcSpec))
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				exposures = append(exposures, binaryExposure{
					storePath:   candidate,
					exposedName: withExt(dstName),
				})
				continue
			}

			// Fallback: exact basename match among extracted regular files.
			found := ""
			for _, f := range files {
				base := filepath.Base(f)
				if base == srcSpec || base == withExt(srcSpec) {
					full := filepath.Join(installRoot, f)
					if info, err := os.Stat(full); err == nil && !info.IsDir() {
						found = f
						break
					}
				}
			}
			if found == "" {
				return nil, fmt.Errorf("configured binary %q not found in package %s", srcSpec, pkgName)
			}
			exposures = append(exposures, binaryExposure{
				storePath:   filepath.Join(installRoot, found),
				exposedName: withExt(dstName),
			})
		}
		if len(exposures) > 0 {
			return exposures, nil
		}
	}

	// Default single-binary discovery.
	searchName := withExt(pkgName)
	found := download.FindBinary(files, searchName, installRoot)
	if found == "" && searchName != pkgName {
		found = download.FindBinary(files, pkgName, installRoot)
	}
	if found == "" && goos == "windows" {
		found = firstWindowsExecutable(files)
	}
	if found == "" {
		// Last fallback: first non-directory regular file.
		for _, f := range files {
			full := filepath.Join(installRoot, f)
			if info, err := os.Stat(full); err == nil && !info.IsDir() {
				found = f
				break
			}
		}
	}
	if found == "" {
		return nil, fmt.Errorf("no executable found in package %s", pkgName)
	}

	return []binaryExposure{{
		storePath:   filepath.Join(installRoot, found),
		exposedName: withExt(pkgName),
	}}, nil
}

// exposeBinary atomically exposes targetPath at exposedPath.
// On Unix it creates a temporary symlink and renames it into place (preventing ETXTBSY).
// On Windows it attempts a hardlink and falls back to an atomic copy.
func exposeBinary(targetPath, exposedPath, goos string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(exposedPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create bin directory: %w", err)
	}

	if goos == "windows" {
		return exposeWindowsExecutable(targetPath, exposedPath)
	}

	tmpLink := fmt.Sprintf("%s.deca-link-%d", exposedPath, os.Getpid())
	_ = os.Remove(tmpLink)
	if err := os.Symlink(targetPath, tmpLink); err != nil {
		return "", fmt.Errorf("failed to create symlink %s -> %s: %w", exposedPath, targetPath, err)
	}
	if err := os.Rename(tmpLink, exposedPath); err != nil {
		_ = os.Remove(tmpLink)
		return "", fmt.Errorf("failed to atomically replace %s: %w", exposedPath, err)
	}
	return "symlink", nil
}

// installAppImage downloads an AppImage via the unified Fetcher, stores it in the versioned store,
// and exposes it via atomic symlink into binDir.
func (i *Installer) installAppImage(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, binDir string, opts InstallOptions) (*InstallResult, error) {
	res, err := i.fetcher().Fetch(ctx, download.FetchOptions{
		Repo:           repoSlug(release),
		Version:        release.TagName,
		Asset:          asset,
		ChecksumAssets: opts.ChecksumAssets,
		Extract:        false,
		ShowProgress:   opts.ShowProgress,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", asset.Name, err)
	}
	defer os.RemoveAll(res.TempDir)

	installRoot := i.PackageInstallRoot(name, release.TagName)
	if err := os.MkdirAll(installRoot, 0755); err != nil {
		return nil, fmt.Errorf("failed to create AppImage store dir: %w", err)
	}

	storePath := filepath.Join(installRoot, filepath.Base(asset.Name))
	if err := atomicCopyFile(res.Path, storePath, 0755); err != nil {
		return nil, fmt.Errorf("failed to store AppImage: %w", err)
	}

	exposedPath := filepath.Join(binDir, name)
	linkType, err := exposeBinary(storePath, exposedPath, runtimeGOOS)
	if err != nil {
		return nil, err
	}

	var versionedLinkPath string
	if opts.Versioned {
		versionedLinkPath = filepath.Join(binDir, name+"-"+release.TagName)
		if _, err := exposeBinary(storePath, versionedLinkPath, runtimeGOOS); err != nil {
			return nil, fmt.Errorf("failed to create versioned AppImage alias: %w", err)
		}
	}

	return &InstallResult{
		Name:                name,
		Version:             release.TagName,
		BinaryPath:          exposedPath,
		ExposedPath:         exposedPath,
		ExposedBins:         []string{exposedPath},
		AssetName:           asset.Name,
		SHA256:              res.SHA256,
		InstallType:         config.InstallTypeAppImage,
		InstallRoot:         installRoot,
		VersionedBinaryPath: versionedLinkPath,
		LinkType:            linkType,
	}, nil
}

// installSystemPackage downloads a .deb/.rpm via the unified Fetcher (into temp/cache)
// and installs it through the system package manager.
func (i *Installer) installSystemPackage(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, pkgType string, opts InstallOptions) (*InstallResult, error) {
	var pkgManager string
	switch pkgType {
	case "deb":
		pkgManager = "apt"
	case "rpm":
		if _, err := execLookPathFunc("dnf"); err == nil {
			pkgManager = "dnf"
		} else {
			pkgManager = "yum"
		}
	default:
		return nil, fmt.Errorf("unsupported package type: %s", pkgType)
	}

	res, err := i.fetcher().Fetch(ctx, download.FetchOptions{
		Repo:           repoSlug(release),
		Version:        release.TagName,
		Asset:          asset,
		ChecksumAssets: opts.ChecksumAssets,
		Extract:        false,
		ShowProgress:   opts.ShowProgress,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", asset.Name, err)
	}
	defer os.RemoveAll(res.TempDir)

	var systemPkgName string
	switch pkgType {
	case "deb":
		systemPkgName = extractDebPackageName(res.Path)
	case "rpm":
		systemPkgName = extractRpmPackageName(res.Path)
	}
	if systemPkgName == "" {
		systemPkgName = name
	}

	if getuidFunc() != 0 {
		if !IsSudoCached() {
			ui.Info.Printf("Installing %s requires sudo privileges.\n", name)
		}
		if err := SudoRun(pkgManager, "install", "-y", res.Path); err != nil {
			return nil, fmt.Errorf("failed to install %s: %w", name, err)
		}
	} else {
		cmd := execCommandFunc(pkgManager, "install", "-y", res.Path)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("failed to install %s: %w", name, err)
		}
	}

	return &InstallResult{
		Name:           name,
		Version:        release.TagName,
		AssetName:      asset.Name,
		SHA256:         res.SHA256,
		InstallType:    config.InstallTypeSystem,
		SystemPkgName:  systemPkgName,
		PackageManager: pkgManager,
	}, nil
}

func extractDebPackageName(debPath string) string {
	cmd := execCommandFunc("dpkg-deb", "-f", debPath, "Package")
	output, err := cmd.Output()
	if err != nil {
		base := filepath.Base(debPath)
		parts := strings.Split(base, "_")
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	}
	return strings.TrimSpace(string(output))
}

func extractRpmPackageName(rpmPath string) string {
	cmd := execCommandFunc("rpm", "-qp", "--qf", "%{NAME}", rpmPath)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func repoSlug(release *github.ReleaseInfo) string {
	if release == nil {
		return ""
	}
	if release.Owner != "" && release.Repo != "" {
		return release.Owner + "/" + release.Repo
	}
	return release.Repo
}

func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return err
	}

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}
	if err := os.Chmod(dst, srcInfo.Mode()); err != nil {
		return err
	}
	return dstFile.Sync()
}

func atomicCopyFile(src, dst string, mode os.FileMode) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".deca-copy-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, srcFile); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(dst)
		if retryErr := os.Rename(tmpPath, dst); retryErr != nil {
			return err
		}
	}
	cleanup = false
	return nil
}

// UninstallMetadata contains state needed to cleanly remove a package across all backends.
type UninstallMetadata struct {
	InstallRoot         string
	ExposedPath         string
	ExposedBins         []string
	VersionedBinaryPath string
	PackageManager      string
	ProductCode         string
}

// Uninstall removes a package based on its install type and stored metadata.
func (i *Installer) Uninstall(name string, installType config.InstallType, systemPkgName string, metadata ...UninstallMetadata) error {
	var meta UninstallMetadata
	if len(metadata) > 0 {
		meta = metadata[0]
	}

	switch installType {
	case config.InstallTypeSystem:
		return i.uninstallSystemPackage(name, systemPkgName, meta.PackageManager)
	case config.InstallTypeWindowsMSI:
		return i.uninstallWindowsMSI(name, meta.ProductCode)
	case config.InstallTypeWindowsInstaller:
		return i.uninstallWindowsInstaller(name)
	default:
		return i.uninstallManagedPackage(name, meta)
	}
}

// uninstallManagedPackage removes exposed symlinks/binaries, versioned alias, and store directory.
func (i *Installer) uninstallManagedPackage(name string, meta UninstallMetadata) error {
	binDir := paths.Expand(i.BinDir)
	targets := append([]string(nil), meta.ExposedBins...)
	if len(targets) == 0 && meta.ExposedPath != "" {
		targets = append(targets, meta.ExposedPath)
	}
	if len(targets) == 0 {
		defaultPath := filepath.Join(binDir, name)
		if runtimeGOOS == "windows" && !strings.HasSuffix(strings.ToLower(defaultPath), ".exe") {
			targets = append(targets, defaultPath+".exe", defaultPath)
		} else {
			targets = append(targets, defaultPath)
		}
	}

	removed := false
	for _, p := range targets {
		if p == "" {
			continue
		}
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	if meta.VersionedBinaryPath != "" {
		if err := os.Remove(meta.VersionedBinaryPath); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	if meta.InstallRoot != "" {
		if _, err := os.Stat(meta.InstallRoot); err == nil {
			if err := os.RemoveAll(meta.InstallRoot); err != nil {
				return err
			}
			removed = true
			// Clean up empty parent <StoreDir>/<name> if no versions remain.
			parent := filepath.Dir(meta.InstallRoot)
			if entries, err := os.ReadDir(parent); err == nil && len(entries) == 0 {
				_ = os.Remove(parent)
			}
		}
	}

	if removed {
		return nil
	}
	return os.ErrNotExist
}

// CleanupOldVersion removes an old versioned store directory after upgrading to a new version.
func (i *Installer) CleanupOldVersion(oldInstallRoot, newInstallRoot string) {
	if oldInstallRoot == "" || oldInstallRoot == newInstallRoot {
		return
	}
	_ = os.RemoveAll(oldInstallRoot)
}

// Verify checks whether an installed package's artifacts are still intact on disk.
func (i *Installer) Verify(name string, pkg config.InstalledPackage) bool {
	switch pkg.InstallType {
	case config.InstallTypeSystem, config.InstallTypeWindowsMSI, config.InstallTypeWindowsInstaller:
		return true
	}

	exposed := pkg.EffectiveExposedBins()
	if len(exposed) == 0 {
		binDir := paths.Expand(i.BinDir)
		p := filepath.Join(binDir, name)
		if runtimeGOOS == "windows" && !strings.HasSuffix(strings.ToLower(p), ".exe") {
			p += ".exe"
		}
		exposed = []string{p}
	}

	for _, p := range exposed {
		info, err := os.Stat(p) // os.Stat follows symlinks, catching broken symlinks!
		if err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

func (i *Installer) uninstallSystemPackage(name, systemPkgName, recordedMgr string) error {
	pkgName := systemPkgName
	if pkgName == "" {
		pkgName = name
	}

	pkgManager := strings.TrimSpace(recordedMgr)
	if pkgManager == "" {
		switch {
		case lookPathOK("apt"):
			pkgManager = "apt"
		case lookPathOK("dnf"):
			pkgManager = "dnf"
		case lookPathOK("yum"):
			pkgManager = "yum"
		default:
			return fmt.Errorf("no supported package manager found")
		}
	}

	if getuidFunc() != 0 {
		if !IsSudoCached() {
			fmt.Printf("Removing %s (system package: %s) requires sudo privileges.\n", name, pkgName)
		}
		return SudoRun(pkgManager, "remove", "-y", pkgName)
	}

	cmd := execCommandFunc(pkgManager, "remove", "-y", pkgName)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func lookPathOK(bin string) bool {
	_, err := execLookPathFunc(bin)
	return err == nil
}

// EnsureBinDir creates the binary directory if it does not exist.
func (i *Installer) EnsureBinDir() error {
	return os.MkdirAll(paths.Expand(i.BinDir), 0755)
}

// BinDirInPATH checks if bin_dir is present in PATH.
func (i *Installer) BinDirInPATH() bool {
	pathEnv := os.Getenv("PATH")
	pathSep := ":"
	if runtimeGOOS == "windows" {
		pathSep = ";"
	}

	binDir := paths.Expand(i.BinDir)
	absBinDir, _ := filepath.Abs(binDir)
	for _, dir := range strings.Split(pathEnv, pathSep) {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		expandedDir := paths.Expand(dir)
		absDir, _ := filepath.Abs(expandedDir)
		if absDir == absBinDir {
			return true
		}
	}
	return false
}

// AddToPATHInstructions returns shell-specific instructions to add BinDir to PATH.
func (i *Installer) AddToPATHInstructions() string {
	shell := detectShell()
	switch shell {
	case "bash":
		return fmt.Sprintf(`echo 'export PATH="%s:$PATH"' >> ~/.bashrc && source ~/.bashrc`, i.BinDir)
	case "zsh":
		return fmt.Sprintf(`echo 'export PATH="%s:$PATH"' >> ~/.zshrc && source ~/.zshrc`, i.BinDir)
	case "fish":
		return fmt.Sprintf(`fish_add_path %s`, i.BinDir)
	default:
		return fmt.Sprintf(`Add "%s" to your PATH`, i.BinDir)
	}
}

func detectShell() string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		return ""
	}
	base := filepath.Base(shell)
	switch {
	case strings.HasPrefix(base, "bash"):
		return "bash"
	case strings.HasPrefix(base, "zsh"):
		return "zsh"
	case strings.HasPrefix(base, "fish"):
		return "fish"
	default:
		return base
	}
}

// CreateVersionedSymlink creates a versioned copy of a binary and a symlink pointing to it.
// Retained for backward compatibility with direct callers.
func CreateVersionedSymlink(binDir, name, version, currentBinaryPath string) (string, error) {
	binDir = paths.Expand(binDir)
	versionedName := name + "-" + version
	if runtimeGOOS == "windows" {
		versionedName += ".exe"
	}
	versionedPath := filepath.Join(binDir, versionedName)

	if err := copyFile(currentBinaryPath, versionedPath); err != nil {
		return "", fmt.Errorf("failed to copy versioned binary: %w", err)
	}
	if err := os.Chmod(versionedPath, 0755); err != nil {
		return "", fmt.Errorf("failed to set permissions on versioned binary: %w", err)
	}

	if runtimeGOOS != "windows" {
		if _, err := exposeBinary(versionedPath, currentBinaryPath, runtimeGOOS); err != nil {
			_ = copyFile(versionedPath, currentBinaryPath)
			return versionedPath, err
		}
	}

	return versionedPath, nil
}

// UninstallVersioned removes the versioned binary and the symlink.
func UninstallVersioned(symlinkPath, versionedBinaryPath string) error {
	if symlinkPath != "" {
		_ = os.Remove(symlinkPath)
	}
	if versionedBinaryPath != "" {
		if err := os.Remove(versionedBinaryPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

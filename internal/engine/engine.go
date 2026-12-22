package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kusutori/deca/internal/config"
	decaerrors "github.com/kusutori/deca/internal/errors"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/install"
	"golang.org/x/sync/errgroup"
)

// ReleaseProvider abstracts GitHub release queries for clean dependency injection and testing.
type ReleaseProvider interface {
	GetLatestReleaseWithOptions(ctx context.Context, owner, repo string, includePrerelease bool) (*github.ReleaseInfo, error)
	GetReleaseByTag(ctx context.Context, owner, repo, tag string) (*github.ReleaseInfo, error)
}

// ActionKind classifies a reconciled change for a single package.
type ActionKind string

const (
	ActionInstall   ActionKind = "install"
	ActionUpgrade   ActionKind = "upgrade"
	ActionReinstall ActionKind = "reinstall"
	ActionRemove    ActionKind = "remove"
	ActionUpToDate  ActionKind = "up_to_date"
	ActionSkip      ActionKind = "skip"
)

// PlanAction describes a single planned operation.
type PlanAction struct {
	Name           string
	Kind           ActionKind
	Reason         string
	Package        config.Package
	Installed      config.InstalledPackage
	HasInstalled   bool
	CurrentVersion string
	TargetVersion  string
	Release        *github.ReleaseInfo
	Asset          *github.AssetInfo
	ChecksumAssets []github.AssetInfo
}

// PlanError captures a non-fatal per-package error collected during planning or execution.
type PlanError struct {
	Name string
	Err  error
}

func (e PlanError) Error() string {
	if e.Name != "" {
		return fmt.Sprintf("%s: %v", e.Name, e.Err)
	}
	return e.Err.Error()
}

func (e PlanError) Unwrap() error {
	return e.Err
}

// Plan represents the complete set of desired changes computed by Engine.Plan.
type Plan struct {
	Actions []PlanAction
	Errors  []PlanError
}

// HasChanges reports whether executing the plan would mutate any package.
func (p *Plan) HasChanges() bool {
	for _, a := range p.Actions {
		switch a.Kind {
		case ActionInstall, ActionUpgrade, ActionReinstall, ActionRemove:
			return true
		}
	}
	return false
}

// PlanOptions controls how Engine.Plan resolves packages.
type PlanOptions struct {
	Only            []string // Optional subset of package names
	Prune           bool     // Remove packages present in state but absent from config
	ForcePrerelease bool     // Override package prerelease setting
	Offline         bool     // Skip remote release resolution (for local config diff)
}

// ExecOptions controls how Engine.Execute applies a plan.
type ExecOptions struct {
	DryRun      bool
	KeepDesktop bool
	OnStatus    func(msg string)
}

// ActionResult records an executed change.
type ActionResult struct {
	Action  PlanAction
	Result  *install.InstallResult
	Message string
}

// ExecReport summarizes an Engine.Execute run.
type ExecReport struct {
	DryRun   bool
	Applied  []ActionResult
	Removed  []ActionResult
	UpToDate []PlanAction
	Skipped  []PlanAction
	Failed   []PlanError
}

// Engine coordinates declarative planning and reconciliation across config, provider, installer, and state.
type Engine struct {
	Config      *config.Config
	State       *config.State
	StatePath   string
	Provider    ReleaseProvider
	Installer   *install.Installer
	RuntimeOS   string
	RuntimeArch string
	Concurrency int

	// DesktopSync optionally creates/updates a .desktop file for Linux GUI/AppImage packages
	// and returns the generated file path.
	DesktopSync func(name string, pkg config.Package, res *install.InstallResult) (string, error)
}

// New constructs an Engine with sensible defaults.
func New(cfg *config.Config, state *config.State, statePath string, provider ReleaseProvider, installer *install.Installer) *Engine {
	runtimeOS := runtime.GOOS
	runtimeArch := runtime.GOARCH
	concurrency := 4
	if cfg != nil {
		if cfg.OS != "" {
			runtimeOS = cfg.OS
		}
		if cfg.Arch != "" {
			runtimeArch = cfg.Arch
		}
		if cfg.Settings.Concurrency > 0 {
			concurrency = cfg.Settings.Concurrency
		}
	}
	if state == nil {
		state = config.NewState()
	}
	if installer == nil && cfg != nil {
		installer = install.NewInstaller(cfg.BinDir)
	}
	return &Engine{
		Config:      cfg,
		State:       state,
		StatePath:   statePath,
		Provider:    provider,
		Installer:   installer,
		RuntimeOS:   runtimeOS,
		RuntimeArch: runtimeArch,
		Concurrency: concurrency,
	}
}

func (e *Engine) concurrency() int {
	if e.Concurrency <= 0 {
		return 4
	}
	return e.Concurrency
}

// Plan computes the declarative diff between Config, remote Releases (unless Offline),
// persisted State, and actual on-disk binaries.
func (e *Engine) Plan(ctx context.Context, opts PlanOptions) (*Plan, error) {
	if e.Config == nil {
		return nil, fmt.Errorf("config is nil")
	}

	targetNames, err := e.selectPackageNames(opts.Only)
	if err != nil {
		return nil, err
	}

	plan := &Plan{}
	var mu sync.Mutex

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(e.concurrency())

	for _, name := range targetNames {
		name := name
		pkg := e.Config.Packages[name]
		g.Go(func() error {
			action, planErr := e.planSinglePackage(gctx, name, pkg, opts)
			mu.Lock()
			defer mu.Unlock()
			if planErr != nil {
				plan.Errors = append(plan.Errors, PlanError{Name: name, Err: planErr})
				return nil
			}
			plan.Actions = append(plan.Actions, action)
			return nil
		})
	}
	_ = g.Wait()

	// Prune packages in state that are no longer in config (only when Prune=true and not filtered by Only).
	if opts.Prune && len(opts.Only) == 0 {
		snapshot := e.State.Snapshot()
		for name, instPkg := range snapshot {
			if _, exists := e.Config.Packages[name]; !exists {
				plan.Actions = append(plan.Actions, PlanAction{
					Name:           name,
					Kind:           ActionRemove,
					Reason:         "removed from config",
					Installed:      instPkg,
					HasInstalled:   true,
					CurrentVersion: instPkg.Version,
				})
			}
		}
	}

	sort.Slice(plan.Actions, func(i, j int) bool {
		return plan.Actions[i].Name < plan.Actions[j].Name
	})
	sort.Slice(plan.Errors, func(i, j int) bool {
		return plan.Errors[i].Name < plan.Errors[j].Name
	})

	return plan, nil
}

func (e *Engine) selectPackageNames(only []string) ([]string, error) {
	if len(only) == 0 {
		names := make([]string, 0, len(e.Config.Packages))
		for name := range e.Config.Packages {
			names = append(names, name)
		}
		sort.Strings(names)
		return names, nil
	}

	seen := make(map[string]struct{}, len(only))
	names := make([]string, 0, len(only))
	for _, n := range only {
		if _, exists := e.Config.Packages[n]; !exists {
			return nil, decaerrors.NewPackageNotFoundError(n)
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		names = append(names, n)
	}
	return names, nil
}

func (e *Engine) planSinglePackage(ctx context.Context, name string, pkg config.Package, opts PlanOptions) (PlanAction, error) {
	ok, targetOS, targetArch, err := config.PackageMatches(&pkg, e.RuntimeOS, e.RuntimeArch)
	if err != nil {
		return PlanAction{}, decaerrors.NewDecaError(decaerrors.ErrCodeConfigInvalid, "invalid os/arch condition").WithParent(err)
	}
	if !ok {
		return PlanAction{
			Name:    name,
			Kind:    ActionSkip,
			Reason:  "os/arch condition not met",
			Package: pkg,
		}, nil
	}

	installed, exists := e.State.GetPackage(name)
	action := PlanAction{
		Name:           name,
		Package:        pkg,
		Installed:      installed,
		HasInstalled:   exists,
		CurrentVersion: installed.Version,
	}

	// Offline mode: compare local config + disk verification vs persisted state without hitting GitHub API.
	if opts.Offline {
		if !exists {
			action.Kind = ActionInstall
			action.Reason = "not installed"
			action.TargetVersion = pkg.Version
			return action, nil
		}
		if pkg.Version != "" && normalizeVersion(installed.Version) != normalizeVersion(pkg.Version) {
			action.Kind = ActionUpgrade
			action.Reason = "pinned version changed"
			action.TargetVersion = pkg.Version
			return action, nil
		}
		if installed.Repo != "" && installed.Repo != pkg.Repo {
			action.Kind = ActionReinstall
			action.Reason = "repository changed"
			return action, nil
		}
		if installed.SpecHash != "" && installed.SpecHash != pkg.SpecHash() {
			action.Kind = ActionReinstall
			action.Reason = "package configuration changed"
			return action, nil
		}
		if e.Installer != nil && !e.Installer.Verify(name, installed) {
			action.Kind = ActionReinstall
			action.Reason = "installed binary missing on disk"
			return action, nil
		}
		action.Kind = ActionUpToDate
		action.TargetVersion = installed.Version
		return action, nil
	}

	owner, repo, err := github.ParseRepo(pkg.Repo)
	if err != nil {
		return PlanAction{}, decaerrors.NewPackageNotFoundError(name).WithParent(err)
	}

	if e.Provider == nil {
		return PlanAction{}, fmt.Errorf("release provider is nil")
	}

	release, err := ResolveRelease(ctx, e.Provider, owner, repo, &pkg, opts.ForcePrerelease)
	if err != nil {
		if decaerrors.Is(err, decaerrors.ErrCodeRateLimited) {
			return PlanAction{}, err
		}
		return PlanAction{}, decaerrors.NewGitHubAPIError(fmt.Errorf("failed to fetch release: %w", err))
	}

	asset, err := github.FindMatchingAsset(release, pkg.Asset, targetOS, targetArch)
	if err != nil {
		return PlanAction{}, decaerrors.NewAssetNotFoundError(targetOS, targetArch, pkg.Asset).WithParent(err)
	}

	action.Release = release
	action.Asset = asset
	action.TargetVersion = release.TagName
	action.ChecksumAssets = github.FindChecksumAssets(release, asset)

	if !exists {
		action.Kind = ActionInstall
		action.Reason = "not installed"
		return action, nil
	}

	if normalizeVersion(installed.Version) != normalizeVersion(release.TagName) {
		action.Kind = ActionUpgrade
		action.Reason = fmt.Sprintf("%s -> %s", installed.Version, release.TagName)
		return action, nil
	}

	if installed.Repo != "" && installed.Repo != pkg.Repo {
		action.Kind = ActionReinstall
		action.Reason = "repository changed"
		return action, nil
	}

	if installed.SpecHash != "" && installed.SpecHash != pkg.SpecHash() {
		action.Kind = ActionReinstall
		action.Reason = "configuration changed"
		return action, nil
	}

	if e.Installer != nil && !e.Installer.Verify(name, installed) {
		action.Kind = ActionReinstall
		action.Reason = "binary missing on disk"
		return action, nil
	}

	action.Kind = ActionUpToDate
	return action, nil
}

// Execute carries out a computed Plan cleanly, respecting DryRun, concurrency limits,
// serialized sudo execution, rollback on failure, and atomic state persistence.
func (e *Engine) Execute(ctx context.Context, plan *Plan, opts ExecOptions) (*ExecReport, error) {
	if plan == nil {
		return &ExecReport{DryRun: opts.DryRun}, nil
	}

	report := &ExecReport{
		DryRun: opts.DryRun,
		Failed: append([]PlanError(nil), plan.Errors...),
	}

	var concurrentInstalls []PlanAction
	var serialInstalls []PlanAction
	var removals []PlanAction

	for _, action := range plan.Actions {
		switch action.Kind {
		case ActionSkip:
			report.Skipped = append(report.Skipped, action)
		case ActionUpToDate:
			report.UpToDate = append(report.UpToDate, action)
		case ActionRemove:
			removals = append(removals, action)
		case ActionInstall, ActionUpgrade, ActionReinstall:
			if action.Asset != nil && install.DetectPackageType(action.Asset.Name) != "" {
				// System packages (.deb/.rpm) may prompt for sudo and touch global dpkg/rpm locks -> run serially.
				serialInstalls = append(serialInstalls, action)
			} else {
				concurrentInstalls = append(concurrentInstalls, action)
			}
		}
	}

	if opts.DryRun {
		for _, a := range append(concurrentInstalls, serialInstalls...) {
			report.Applied = append(report.Applied, ActionResult{
				Action:  a,
				Message: fmt.Sprintf("[dry-run] %s %s (%s)", a.Kind, a.Name, a.TargetVersion),
			})
		}
		for _, a := range removals {
			report.Removed = append(report.Removed, ActionResult{
				Action:  a,
				Message: fmt.Sprintf("[dry-run] remove %s (%s)", a.Name, a.CurrentVersion),
			})
		}
		return report, nil
	}

	if e.Installer != nil {
		if err := e.Installer.EnsureBinDir(); err != nil {
			return report, decaerrors.NewPermissionDeniedError("create bin directory").WithParent(err)
		}
	}

	var mu sync.Mutex
	mutated := false

	// 1. Concurrent non-sudo installs/upgrades.
	showProgress := len(concurrentInstalls) == 1
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(e.concurrency())

	for _, action := range concurrentInstalls {
		action := action
		g.Go(func() error {
			res, err := e.executeInstallAction(gctx, action, showProgress, opts)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				report.Failed = append(report.Failed, PlanError{Name: action.Name, Err: err})
				return nil
			}
			mutated = true
			report.Applied = append(report.Applied, res)
			return nil
		})
	}
	_ = g.Wait()

	// 2. Serial system-package installs (safe sudo + dpkg/rpm lock handling).
	for _, action := range serialInstalls {
		res, err := e.executeInstallAction(ctx, action, true, opts)
		if err != nil {
			report.Failed = append(report.Failed, PlanError{Name: action.Name, Err: err})
			continue
		}
		mutated = true
		report.Applied = append(report.Applied, res)
	}

	// 3. Removals (prune packages removed from config).
	for _, action := range removals {
		res, err := e.executeRemoveAction(action, opts)
		if err != nil {
			report.Failed = append(report.Failed, PlanError{Name: action.Name, Err: err})
			continue
		}
		mutated = true
		report.Removed = append(report.Removed, res)
	}

	sort.Slice(report.Applied, func(i, j int) bool {
		return report.Applied[i].Action.Name < report.Applied[j].Action.Name
	})
	sort.Slice(report.Removed, func(i, j int) bool {
		return report.Removed[i].Action.Name < report.Removed[j].Action.Name
	})
	sort.Slice(report.Failed, func(i, j int) bool {
		return report.Failed[i].Name < report.Failed[j].Name
	})

	// Always persist state if any package was successfully installed/updated/removed.
	if mutated && e.StatePath != "" {
		if err := e.State.SaveState(e.StatePath); err != nil {
			return report, decaerrors.NewDecaError(decaerrors.ErrCodeConfigSave, "failed to save state").WithParent(err)
		}
	}

	return report, nil
}

func (e *Engine) executeInstallAction(ctx context.Context, action PlanAction, showProgress bool, opts ExecOptions) (ActionResult, error) {
	if opts.OnStatus != nil {
		opts.OnStatus(fmt.Sprintf("%s %s %s...", action.Kind, action.Name, action.TargetVersion))
	}

	// Backup existing exposed binary before upgrade/reinstall for rollback.
	var backupPath string
	var targetPath string
	if action.HasInstalled && action.Installed.InstallType != config.InstallTypeSystem {
		exposed := action.Installed.EffectiveExposedBins()
		if len(exposed) > 0 {
			targetPath = exposed[0]
		} else {
			targetPath = install.BinaryPath(e.Installer.BinDir, action.Name, action.Installed.InstallType)
		}
		if targetPath != "" {
			if _, err := os.Lstat(targetPath); err == nil {
				bp, berr := install.BackupFile(targetPath)
				if berr != nil {
					return ActionResult{}, decaerrors.NewInstallError(action.Name, berr)
				}
				backupPath = bp
			}
		}
	}

	result, err := e.Installer.InstallWithOptions(ctx, action.Name, action.Release, action.Asset, install.InstallOptions{
		InstallType:    action.Package.InstallType,
		Bins:           action.Package.Bins,
		Versioned:      action.Package.Versioned,
		ChecksumAssets: action.ChecksumAssets,
		ShowProgress:   &showProgress,
	})
	if err != nil {
		if backupPath != "" {
			_ = install.RestoreFile(backupPath, targetPath)
			_ = install.RemoveBackup(backupPath)
		}
		return ActionResult{}, decaerrors.NewInstallError(action.Name, err)
	}
	if backupPath != "" {
		_ = install.RemoveBackup(backupPath)
	}

	// Clean up old store version when upgrading a non-versioned package.
	if action.HasInstalled && !action.Package.Versioned && action.Installed.InstallRoot != "" {
		e.Installer.CleanupOldVersion(action.Installed.InstallRoot, result.InstallRoot)
	}

	// Remove stale exposed bins if user changed `bins` list.
	if action.HasInstalled {
		newSet := make(map[string]struct{}, len(result.ExposedBins))
		for _, p := range result.ExposedBins {
			newSet[p] = struct{}{}
		}
		for _, oldBin := range action.Installed.EffectiveExposedBins() {
			if _, kept := newSet[oldBin]; !kept && oldBin != "" {
				_ = os.Remove(oldBin)
			}
		}
	}

	// Sync optional .desktop entry for AppImage / GUI apps.
	desktopPath := action.Installed.DesktopPath
	if e.DesktopSync != nil && action.Package.Desktop != nil {
		if dp, derr := e.DesktopSync(action.Name, action.Package, result); derr == nil && dp != "" {
			desktopPath = dp
		}
	}

	e.State.SetPackage(action.Name, config.InstalledPackage{
		Repo:                action.Package.Repo,
		Version:             action.Release.TagName,
		AssetName:           result.AssetName,
		SHA256:              result.SHA256,
		SpecHash:            action.Package.SpecHash(),
		InstallType:         result.InstallType,
		InstalledAt:         time.Now().UTC(),
		SystemPkgName:       result.SystemPkgName,
		PackageManager:      result.PackageManager,
		VersionedBinaryPath: result.VersionedBinaryPath,
		InstallRoot:         result.InstallRoot,
		ExposedPath:         result.ExposedPath,
		ExposedBins:         result.ExposedBins,
		DesktopPath:         desktopPath,
		ProductCode:         result.ProductCode,
		LinkType:            result.LinkType,
	})

	msg := formatActionMessage(action, result)
	return ActionResult{
		Action:  action,
		Result:  result,
		Message: msg,
	}, nil
}

func (e *Engine) executeRemoveAction(action PlanAction, opts ExecOptions) (ActionResult, error) {
	if opts.OnStatus != nil {
		opts.OnStatus(fmt.Sprintf("removing %s...", action.Name))
	}

	instPkg := action.Installed
	if e.Installer != nil {
		err := e.Installer.Uninstall(action.Name, instPkg.InstallType, instPkg.SystemPkgName, install.UninstallMetadata{
			InstallRoot:         instPkg.InstallRoot,
			ExposedPath:         instPkg.ExposedPath,
			ExposedBins:         instPkg.ExposedBins,
			VersionedBinaryPath: instPkg.VersionedBinaryPath,
			PackageManager:      instPkg.PackageManager,
			ProductCode:         instPkg.ProductCode,
		})
		if err != nil && !os.IsNotExist(err) {
			return ActionResult{}, fmt.Errorf("failed to uninstall %s: %w", action.Name, err)
		}
	}

	if !opts.KeepDesktop {
		desktopPath := instPkg.DesktopPath
		if desktopPath == "" {
			desktopPath = config.DesktopEntryPath(action.Name)
		}
		if _, err := os.Stat(desktopPath); err == nil {
			_ = os.Remove(desktopPath)
		}
	}

	e.State.RemovePackage(action.Name)
	return ActionResult{
		Action:  action,
		Message: fmt.Sprintf("removed %s (%s)", action.Name, instPkg.Version),
	}, nil
}

func formatActionMessage(action PlanAction, result *install.InstallResult) string {
	ver := strings.TrimPrefix(action.TargetVersion, "v")
	if result.BinaryPath == "" {
		return fmt.Sprintf("%s v%s (system package)", action.Name, ver)
	}
	if action.Kind == ActionUpgrade && action.CurrentVersion != "" {
		oldVer := strings.TrimPrefix(action.CurrentVersion, "v")
		return fmt.Sprintf("%s v%s -> v%s (%s)", action.Name, oldVer, ver, result.BinaryPath)
	}
	return fmt.Sprintf("%s v%s -> %s", action.Name, ver, result.BinaryPath)
}

// ResolveRelease resolves either a pinned tag (trying both raw tag and v-prefixed/unprefixed variants)
// or the latest release from provider.
func ResolveRelease(ctx context.Context, provider ReleaseProvider, owner, repo string, pkg *config.Package, forcePrerelease bool) (*github.ReleaseInfo, error) {
	if pkg.Version == "" {
		return provider.GetLatestReleaseWithOptions(ctx, owner, repo, pkg.Prerelease || forcePrerelease)
	}

	var lastErr error
	for _, tag := range CandidateTags(pkg.Version) {
		release, err := provider.GetReleaseByTag(ctx, owner, repo, tag)
		if err == nil {
			return release, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("failed to get release for %s/%s@%s: %w", owner, repo, pkg.Version, lastErr)
}

// CandidateTags returns tag lookup candidates handling optional leading "v".
func CandidateTags(version string) []string {
	version = strings.TrimSpace(version)
	if version == "" {
		return nil
	}
	if strings.HasPrefix(version, "v") {
		trimmed := strings.TrimPrefix(version, "v")
		if trimmed != "" {
			return []string{version, trimmed}
		}
		return []string{version}
	}
	return []string{version, "v" + version}
}

func normalizeVersion(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

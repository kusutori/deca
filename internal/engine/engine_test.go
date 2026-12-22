package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kusutori/deca/internal/cache"
	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/download"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/install"
)

type fakeProvider struct {
	mu       sync.RWMutex
	releases map[string]*github.ReleaseInfo
	tags     map[string]*github.ReleaseInfo
}

func (f *fakeProvider) GetLatestReleaseWithOptions(ctx context.Context, owner, repo string, includePrerelease bool) (*github.ReleaseInfo, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	rel, ok := f.releases[owner+"/"+repo]
	if !ok {
		return nil, fmt.Errorf("not found: %s/%s", owner, repo)
	}
	return rel, nil
}

func (f *fakeProvider) GetReleaseByTag(ctx context.Context, owner, repo, tag string) (*github.ReleaseInfo, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	rel, ok := f.tags[owner+"/"+repo+"@"+tag]
	if !ok {
		return nil, fmt.Errorf("tag not found: %s/%s@%s", owner, repo, tag)
	}
	return rel, nil
}

func buildTarGz(t *testing.T, files map[string][]byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = gz.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestEngineFullDeclarativeLifecycle(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	storeDir := filepath.Join(root, "store")
	statePath := filepath.Join(root, "state.json")

	alphaV1, alphaV1Sum := buildTarGz(t, map[string][]byte{"alpha": []byte("#!/bin/sh\necho alpha-v1\n")})
	alphaV2, alphaV2Sum := buildTarGz(t, map[string][]byte{"alpha": []byte("#!/bin/sh\necho alpha-v2\n")})
	betaV1, betaV1Sum := buildTarGz(t, map[string][]byte{"beta": []byte("#!/bin/sh\necho beta-v1\n")})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alpha-v1.tar.gz":
			_, _ = w.Write(alphaV1)
		case "/alpha-v2.tar.gz":
			_, _ = w.Write(alphaV2)
		case "/beta-v1.tar.gz":
			_, _ = w.Write(betaV1)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	provider := &fakeProvider{
		releases: map[string]*github.ReleaseInfo{
			"o/alpha": {
				Owner: "o", Repo: "alpha", TagName: "v1.0.0",
				Assets: []github.AssetInfo{{
					Name:        "alpha-linux-amd64.tar.gz",
					DownloadURL: server.URL + "/alpha-v1.tar.gz",
					Digest:      "sha256:" + alphaV1Sum,
				}},
			},
			"o/beta": {
				Owner: "o", Repo: "beta", TagName: "v1.0.0",
				Assets: []github.AssetInfo{{
					Name:        "beta-linux-amd64.tar.gz",
					DownloadURL: server.URL + "/beta-v1.tar.gz",
					Digest:      "sha256:" + betaV1Sum,
				}},
			},
		},
		tags: map[string]*github.ReleaseInfo{},
	}

	cfg := &config.Config{
		BinDir: binDir,
		OS:     "linux",
		Arch:   "amd64",
		Packages: map[string]config.Package{
			"alpha":   {Repo: "o/alpha"},
			"beta":    {Repo: "o/beta"},
			"maconly": {Repo: "o/mac", OS: "darwin"},
		},
	}

	fetcher := download.NewFetcher(cache.NewCacheAt(filepath.Join(root, "cache")))
	fetcher.ShowProgress = false
	installer := install.NewInstallerWithOptions(binDir, storeDir, fetcher)
	state := config.NewState()
	eng := New(cfg, state, statePath, provider, installer)

	// 1. Dry-run must NOT mutate filesystem or state
	plan1, err := eng.Plan(context.Background(), PlanOptions{Prune: true})
	if err != nil {
		t.Fatalf("Plan 1 failed: %v", err)
	}
	if !plan1.HasChanges() {
		t.Fatal("expected plan1 to have changes")
	}
	dryReport, err := eng.Execute(context.Background(), plan1, ExecOptions{DryRun: true})
	if err != nil || !dryReport.DryRun || len(dryReport.Applied) != 2 || len(dryReport.Skipped) != 1 {
		t.Fatalf("unexpected dry-run report: %+v (err=%v)", dryReport, err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatal("dry-run should not write state.json")
	}

	// 2. Real apply installs alpha & beta concurrently and skips maconly
	rep1, err := eng.Execute(context.Background(), plan1, ExecOptions{})
	if err != nil || len(rep1.Applied) != 2 || len(rep1.Failed) != 0 {
		t.Fatalf("Execute 1 failed: %+v (err=%v)", rep1, err)
	}
	if _, err := os.Stat(filepath.Join(binDir, "alpha")); err != nil {
		t.Fatalf("alpha binary missing: %v", err)
	}

	// 3. Re-plan with no changes -> both up_to_date
	plan2, err := eng.Plan(context.Background(), PlanOptions{Prune: true})
	if err != nil {
		t.Fatalf("Plan 2 failed: %v", err)
	}
	if plan2.HasChanges() {
		t.Fatalf("expected no changes on second plan, got %+v", plan2.Actions)
	}

	// 4. Delete alpha symlink on disk -> self-healing reinstall detected!
	_ = os.Remove(filepath.Join(binDir, "alpha"))
	offlinePlan, err := eng.Plan(context.Background(), PlanOptions{Prune: true, Offline: true})
	if err != nil {
		t.Fatalf("Offline plan failed: %v", err)
	}
	foundReinstall := false
	for _, a := range offlinePlan.Actions {
		if a.Name == "alpha" && a.Kind == ActionReinstall {
			foundReinstall = true
		}
	}
	if !foundReinstall {
		t.Fatalf("expected ActionReinstall when alpha binary deleted from disk, got %+v", offlinePlan.Actions)
	}

	// 5. Upgrade alpha to v2 and remove beta from config -> apply upgrades alpha AND prunes beta!
	provider.releases["o/alpha"] = &github.ReleaseInfo{
		Owner: "o", Repo: "alpha", TagName: "v2.0.0",
		Assets: []github.AssetInfo{{
			Name:        "alpha-linux-amd64.tar.gz",
			DownloadURL: server.URL + "/alpha-v2.tar.gz",
			Digest:      "sha256:" + alphaV2Sum,
		}},
	}
	delete(cfg.Packages, "beta")

	plan3, err := eng.Plan(context.Background(), PlanOptions{Prune: true})
	if err != nil {
		t.Fatalf("Plan 3 failed: %v", err)
	}
	rep3, err := eng.Execute(context.Background(), plan3, ExecOptions{})
	if err != nil || len(rep3.Applied) != 1 || len(rep3.Removed) != 1 {
		t.Fatalf("Execute 3 unexpected: %+v (err=%v)", rep3, err)
	}

	// Reload state from disk to verify atomic persistence
	reloaded, err := config.LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	if got, ok := reloaded.GetPackage("alpha"); !ok || got.Version != "v2.0.0" || got.SHA256 != alphaV2Sum {
		t.Fatalf("unexpected alpha state after upgrade: %+v (ok=%v)", got, ok)
	}
	if _, ok := reloaded.GetPackage("beta"); ok {
		t.Fatal("beta should have been pruned from state.json")
	}
	if _, err := os.Stat(filepath.Join(binDir, "beta")); !os.IsNotExist(err) {
		t.Fatal("beta binary should have been removed from binDir")
	}
}

func TestEnginePartialFailureStillPersistsSuccessAndRollsBack(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	storeDir := filepath.Join(root, "store")
	statePath := filepath.Join(root, "state.json")

	goodTar, goodSum := buildTarGz(t, map[string][]byte{"good": []byte("good-bin")})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/good.tar.gz" {
			_, _ = w.Write(goodTar)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	provider := &fakeProvider{
		releases: map[string]*github.ReleaseInfo{
			"o/good": {
				Owner: "o", Repo: "good", TagName: "v1.0.0",
				Assets: []github.AssetInfo{{
					Name:        "good-linux-amd64.tar.gz",
					DownloadURL: server.URL + "/good.tar.gz",
					Digest:      "sha256:" + goodSum,
				}},
			},
			"o/broken": {
				Owner: "o", Repo: "broken", TagName: "v2.0.0",
				Assets: []github.AssetInfo{{
					Name:        "broken-linux-amd64.tar.gz",
					DownloadURL: server.URL + "/500.tar.gz",
				}},
			},
		},
	}

	// Pre-populate an existing broken v1 binary to verify rollback preserves it.
	_ = os.MkdirAll(binDir, 0755)
	brokenBin := filepath.Join(binDir, "broken")
	_ = os.WriteFile(brokenBin, []byte("old-working-v1"), 0755)

	state := config.NewState()
	state.SetPackage("broken", config.InstalledPackage{
		Repo:        "o/broken",
		Version:     "v1.0.0",
		InstallType: config.InstallTypeBinary,
		ExposedPath: brokenBin,
		ExposedBins: []string{brokenBin},
	})

	cfg := &config.Config{
		BinDir: binDir,
		OS:     "linux",
		Arch:   "amd64",
		Packages: map[string]config.Package{
			"good":   {Repo: "o/good"},
			"broken": {Repo: "o/broken"},
		},
	}

	fetcher := download.NewFetcher(cache.NewCacheAt(filepath.Join(root, "cache")))
	fetcher.ShowProgress = false
	fetcher.Retries = 0
	eng := New(cfg, state, statePath, provider, install.NewInstallerWithOptions(binDir, storeDir, fetcher))

	plan, err := eng.Plan(context.Background(), PlanOptions{})
	if err != nil {
		t.Fatalf("Plan failed: %v", err)
	}
	rep, err := eng.Execute(context.Background(), plan, ExecOptions{})
	if err != nil {
		t.Fatalf("Execute returned fatal error: %v", err)
	}
	if len(rep.Applied) != 1 || len(rep.Failed) != 1 {
		t.Fatalf("expected 1 applied and 1 failed, got %+v", rep)
	}

	// good must be persisted to state.json even though broken failed
	reloaded, err := config.LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.GetPackage("good"); !ok {
		t.Fatal("expected good package persisted despite sibling failure")
	}

	// broken binary must still have v1 contents after rollback
	data, err := os.ReadFile(brokenBin)
	if err != nil || string(data) != "old-working-v1" {
		t.Fatalf("rollback failed to preserve v1 binary: %q (%v)", string(data), err)
	}
}

func TestEnginePinnedTagsOnlyFilterOfflineDriftAndDesktopSync(t *testing.T) {
	// CandidateTags & PlanError formatting
	if tags := CandidateTags("1.2.3"); len(tags) != 2 || tags[0] != "1.2.3" || tags[1] != "v1.2.3" {
		t.Fatalf("CandidateTags(1.2.3) = %v", tags)
	}
	if tags := CandidateTags("v1.2.3"); len(tags) != 2 || tags[0] != "v1.2.3" || tags[1] != "1.2.3" {
		t.Fatalf("CandidateTags(v1.2.3) = %v", tags)
	}
	if tags := CandidateTags(""); tags != nil {
		t.Fatalf("CandidateTags empty = %v", tags)
	}
	pe := PlanError{Name: "app", Err: fmt.Errorf("boom")}
	if pe.Error() != "app: boom" || pe.Unwrap() == nil {
		t.Fatalf("unexpected PlanError: %v", pe)
	}

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	storeDir := filepath.Join(root, "store")
	statePath := filepath.Join(root, "state.json")

	tarData, tarSum := buildTarGz(t, map[string][]byte{"app": []byte("#!/bin/sh\necho app\n")})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(tarData)
	}))
	defer server.Close()

	provider := &fakeProvider{
		releases: map[string]*github.ReleaseInfo{},
		tags: map[string]*github.ReleaseInfo{
			"o/app@v1.5.0": {
				Owner: "o", Repo: "app", TagName: "v1.5.0",
				Assets: []github.AssetInfo{{
					Name:        "app-linux-amd64.tar.gz",
					DownloadURL: server.URL + "/app.tar.gz",
					Digest:      "sha256:" + tarSum,
				}},
			},
		},
	}

	cfg := &config.Config{
		BinDir: binDir,
		OS:     "linux",
		Arch:   "amd64",
		Packages: map[string]config.Package{
			"app": {
				Repo:    "o/app",
				Version: "1.5.0", // without 'v' -> CandidateTags resolves v1.5.0!
				Desktop: &config.DesktopConfig{Name: "App"},
			},
		},
	}

	fetcher := download.NewFetcher(cache.NewCacheAt(filepath.Join(root, "cache")))
	fetcher.ShowProgress = false
	installer := install.NewInstallerWithOptions(binDir, storeDir, fetcher)
	state := config.NewState()
	eng := New(cfg, state, statePath, provider, installer)

	desktopSynced := false
	desktopFile := filepath.Join(root, "app.desktop")
	eng.DesktopSync = func(name string, pkg config.Package, res *install.InstallResult) (string, error) {
		desktopSynced = true
		_ = os.WriteFile(desktopFile, []byte("[Desktop Entry]\n"), 0644)
		return desktopFile, nil
	}

	// Only filtering for unknown package errors cleanly
	if _, err := eng.Plan(context.Background(), PlanOptions{Only: []string{"unknown"}}); err == nil {
		t.Fatal("expected error for unknown package in Only")
	}

	// Only filtering with duplicate names deduplicates and resolves pinned v1.5.0
	plan, err := eng.Plan(context.Background(), PlanOptions{Only: []string{"app", "app"}})
	if err != nil || len(plan.Actions) != 1 || plan.Actions[0].TargetVersion != "v1.5.0" {
		t.Fatalf("unexpected pinned plan: %+v (err=%v)", plan, err)
	}

	statusCalled := false
	rep, err := eng.Execute(context.Background(), plan, ExecOptions{
		OnStatus: func(string) { statusCalled = true },
	})
	if err != nil || len(rep.Applied) != 1 || !desktopSynced || !statusCalled {
		t.Fatalf("Execute unexpected: %+v err=%v desktop=%v status=%v", rep, err, desktopSynced, statusCalled)
	}

	// Offline spec drift detection (change asset pattern)
	pkg := cfg.Packages["app"]
	pkg.Asset = "*linux*.tar.gz"
	cfg.Packages["app"] = pkg
	driftPlan, err := eng.Plan(context.Background(), PlanOptions{Offline: true})
	if err != nil || len(driftPlan.Actions) != 1 || driftPlan.Actions[0].Kind != ActionReinstall {
		t.Fatalf("expected offline ActionReinstall on SpecHash drift, got %+v (err=%v)", driftPlan, err)
	}

	// Online spec drift detection
	onlineDrift, err := eng.Plan(context.Background(), PlanOptions{})
	if err != nil || len(onlineDrift.Actions) != 1 || onlineDrift.Actions[0].Kind != ActionReinstall {
		t.Fatalf("expected online ActionReinstall on SpecHash drift, got %+v (err=%v)", onlineDrift, err)
	}

	// Prune removes desktop file too
	delete(cfg.Packages, "app")
	prunePlan, err := eng.Plan(context.Background(), PlanOptions{Prune: true, Offline: true})
	if err != nil || len(prunePlan.Actions) != 1 || prunePlan.Actions[0].Kind != ActionRemove {
		t.Fatalf("expected prune ActionRemove, got %+v", prunePlan)
	}
	if _, err := eng.Execute(context.Background(), prunePlan, ExecOptions{}); err != nil {
		t.Fatalf("prune execute failed: %v", err)
	}
	if _, err := os.Stat(desktopFile); !os.IsNotExist(err) {
		t.Fatal("expected desktop file removed on prune")
	}
}

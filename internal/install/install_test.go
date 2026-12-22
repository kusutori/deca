package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kusutori/deca/internal/cache"
	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/download"
	"github.com/kusutori/deca/internal/github"
)

func buildTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0755,
			Size: int64(len(data)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTestInstaller(t *testing.T) (*Installer, string, string) {
	t.Helper()
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	storeDir := filepath.Join(root, "store")
	f := download.NewFetcher(cache.NewCacheAt(filepath.Join(root, "cache")))
	f.ShowProgress = false
	return NewInstallerWithOptions(binDir, storeDir, f), binDir, storeDir
}

func TestInstallPortableStoreExposeMultiBinUpgradeAndUninstall(t *testing.T) {
	v1Tar := buildTestTarGz(t, map[string][]byte{
		"bin/rg":        []byte("#!/bin/sh\necho rg-v1\n"),
		"bin/rg-helper": []byte("#!/bin/sh\necho helper-v1\n"),
		"share/doc.txt": []byte("docs"),
	})
	v2Tar := buildTestTarGz(t, map[string][]byte{
		"bin/rg":        []byte("#!/bin/sh\necho rg-v2\n"),
		"bin/rg-helper": []byte("#!/bin/sh\necho helper-v2\n"),
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rg-v1.tar.gz":
			_, _ = w.Write(v1Tar)
		case "/rg-v2.tar.gz":
			_, _ = w.Write(v2Tar)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	inst, binDir, _ := newTestInstaller(t)

	// Install v1 with multiple bins + rename mapping + versioned alias
	rel1 := &github.ReleaseInfo{Owner: "BurntSushi", Repo: "ripgrep", TagName: "v1.0.0"}
	asset1 := &github.AssetInfo{Name: "rg-v1.tar.gz", DownloadURL: server.URL + "/rg-v1.tar.gz"}

	res1, err := inst.InstallWithOptions(context.Background(), "ripgrep", rel1, asset1, InstallOptions{
		Bins:      []string{"bin/rg:rg", "rg-helper"},
		Versioned: true,
	})
	if err != nil {
		t.Fatalf("Install v1 failed: %v", err)
	}
	if res1.InstallType != config.InstallTypeBinary || res1.LinkType != "symlink" {
		t.Fatalf("unexpected res1 metadata: %+v", res1)
	}
	if len(res1.ExposedBins) != 2 {
		t.Fatalf("expected 2 exposed bins, got %v", res1.ExposedBins)
	}
	if res1.VersionedBinaryPath == "" {
		t.Fatal("expected versioned alias path")
	}

	// Verify intact on disk
	statePkg1 := config.InstalledPackage{
		InstallType:         res1.InstallType,
		InstallRoot:         res1.InstallRoot,
		ExposedPath:         res1.ExposedPath,
		ExposedBins:         res1.ExposedBins,
		VersionedBinaryPath: res1.VersionedBinaryPath,
	}
	if !inst.Verify("ripgrep", statePkg1) {
		t.Fatal("expected Verify=true after install")
	}

	// Verify symlink target actually exists and points into store
	target, err := os.Readlink(filepath.Join(binDir, "rg"))
	if err != nil || !strings.HasPrefix(target, res1.InstallRoot) {
		t.Fatalf("expected rg symlink into %s, got %q (err=%v)", res1.InstallRoot, target, err)
	}

	// Upgrade to v2 and cleanup old version
	rel2 := &github.ReleaseInfo{Owner: "BurntSushi", Repo: "ripgrep", TagName: "v2.0.0"}
	asset2 := &github.AssetInfo{Name: "rg-v2.tar.gz", DownloadURL: server.URL + "/rg-v2.tar.gz"}
	res2, err := inst.InstallWithOptions(context.Background(), "ripgrep", rel2, asset2, InstallOptions{
		Bins: []string{"bin/rg:rg", "rg-helper"},
	})
	if err != nil {
		t.Fatalf("Install v2 failed: %v", err)
	}
	inst.CleanupOldVersion(res1.InstallRoot, res2.InstallRoot)
	if _, err := os.Stat(res1.InstallRoot); !os.IsNotExist(err) {
		t.Fatalf("expected old install root %s removed", res1.InstallRoot)
	}

	// Uninstall v2 and verify all exposed bins + store dir removed
	err = inst.Uninstall("ripgrep", res2.InstallType, "", UninstallMetadata{
		InstallRoot:         res2.InstallRoot,
		ExposedPath:         res2.ExposedPath,
		ExposedBins:         res2.ExposedBins,
		VersionedBinaryPath: res1.VersionedBinaryPath,
	})
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if inst.Verify("ripgrep", config.InstalledPackage{
		InstallType: res2.InstallType,
		ExposedBins: res2.ExposedBins,
	}) {
		t.Fatal("expected Verify=false after uninstall")
	}
	if _, err := os.Stat(res2.InstallRoot); !os.IsNotExist(err) {
		t.Fatal("expected store dir removed after uninstall")
	}
}

func TestInstallAppImageAndVerifyBrokenSymlink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#!/bin/sh\necho appimage\n"))
	}))
	defer server.Close()

	inst, binDir, _ := newTestInstaller(t)
	rel := &github.ReleaseInfo{Owner: "owner", Repo: "myapp", TagName: "v1.2.3"}
	asset := &github.AssetInfo{Name: "MyApp-x86_64.AppImage", DownloadURL: server.URL + "/MyApp.AppImage"}

	res, err := inst.InstallWithOptions(context.Background(), "myapp", rel, asset, InstallOptions{Versioned: true})
	if err != nil {
		t.Fatalf("AppImage install failed: %v", err)
	}
	if res.InstallType != config.InstallTypeAppImage || res.ExposedPath != filepath.Join(binDir, "myapp") {
		t.Fatalf("unexpected AppImage result: %+v", res)
	}

	// Simulate broken symlink by removing store root
	_ = os.RemoveAll(res.InstallRoot)
	if inst.Verify("myapp", config.InstalledPackage{
		InstallType: config.InstallTypeAppImage,
		ExposedBins: res.ExposedBins,
	}) {
		t.Fatal("expected Verify=false when symlink target is deleted")
	}
}

func TestInstallAndUninstallSystemPackage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake-pkg"))
	}))
	defer server.Close()

	origExec := execCommandFunc
	origLookPath := execLookPathFunc
	origUID := getuidFunc
	defer func() {
		execCommandFunc = origExec
		execLookPathFunc = origLookPath
		getuidFunc = origUID
	}()

	var commands []string
	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		commands = append(commands, name+" "+strings.Join(args, " "))
		if name == "dpkg-deb" {
			return exec.Command("sh", "-c", "printf 'fresh-editor\n'")
		}
		if name == "rpm" {
			return exec.Command("sh", "-c", "printf 'fresh-rpm\n'")
		}
		return exec.Command("true")
	}
	execLookPathFunc = func(file string) (string, error) {
		if file == "dnf" || file == "apt" || file == "sudo" {
			return "/usr/bin/" + file, nil
		}
		return "", exec.ErrNotFound
	}
	getuidFunc = func() int { return 0 }

	inst, _, _ := newTestInstaller(t)

	// .deb install + uninstall using recorded PackageManager
	debRes, err := inst.Install("fresh", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{
		Name:        "fresh_1.0_amd64.deb",
		DownloadURL: server.URL + "/fresh.deb",
	})
	if err != nil {
		t.Fatalf("deb install failed: %v", err)
	}
	if debRes.SystemPkgName != "fresh-editor" || debRes.PackageManager != "apt" {
		t.Fatalf("unexpected deb result: %+v", debRes)
	}
	if err := inst.Uninstall("fresh", config.InstallTypeSystem, debRes.SystemPkgName, UninstallMetadata{
		PackageManager: debRes.PackageManager,
	}); err != nil {
		t.Fatalf("deb uninstall failed: %v", err)
	}

	// .rpm install
	rpmRes, err := inst.Install("fresh", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{
		Name:        "fresh-1.0.x86_64.rpm",
		DownloadURL: server.URL + "/fresh.rpm",
	})
	if err != nil {
		t.Fatalf("rpm install failed: %v", err)
	}
	if rpmRes.SystemPkgName != "fresh-rpm" || rpmRes.PackageManager != "dnf" {
		t.Fatalf("unexpected rpm result: %+v", rpmRes)
	}

	// Verify recorded manager "apt" was used for deb uninstall even though dnf was present!
	foundAptRemove := false
	for _, c := range commands {
		if strings.HasPrefix(c, "apt remove -y fresh-editor") {
			foundAptRemove = true
		}
	}
	if !foundAptRemove {
		t.Fatalf("expected apt remove -y fresh-editor in commands: %v", commands)
	}
}

func TestWindowsHelpersAndNonWindowsStubs(t *testing.T) {
	modes := []struct {
		asset, pref, want string
		wantErr           bool
	}{
		{"tool.msi", "auto", "msi", false},
		{"tool.exe", "auto", "portable", false},
		{"tool.zip", "portable", "portable", false},
		{"tool.msi", "msi", "msi", false},
		{"tool.zip", "msi", "", true},
		{"setup.exe", "installer", "installer", false},
		{"setup.zip", "installer", "", true},
		{"tool.exe", "bogus", "", true},
	}
	for _, tc := range modes {
		got, err := resolveWindowsInstallMode(tc.asset, tc.pref)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("resolveWindowsInstallMode(%q, %q) = (%q, %v), want (%q, err=%v)", tc.asset, tc.pref, got, err, tc.want, tc.wantErr)
		}
	}

	t.Setenv("LOCALAPPDATA", "/local/app")
	if got := WindowsInstallRoot("tool", "v1.0/beta"); got != filepath.Join("/local/app", "deca", "packages", "tool", "v1.0_beta") {
		t.Fatalf("WindowsInstallRoot = %q", got)
	}

	if got := firstWindowsExecutable([]string{"README.md", "bin/app.exe"}); got != "bin/app.exe" {
		t.Fatalf("firstWindowsExecutable = %q", got)
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "src.exe")
	dst := filepath.Join(dir, "bin", "dst.exe")
	_ = os.WriteFile(src, []byte("exe"), 0755)
	linkType, err := exposeWindowsExecutable(src, dst)
	if err != nil || (linkType != "hardlink" && linkType != "copy") {
		t.Fatalf("exposeWindowsExecutable failed: %q %v", linkType, err)
	}

	inst, _, _ := newTestInstaller(t)
	if err := inst.Uninstall("msi", config.InstallTypeWindowsMSI, "", UninstallMetadata{ProductCode: "{1}"}); err == nil {
		t.Fatal("expected non-windows MSI uninstall error")
	}
	if err := inst.Uninstall("gui", config.InstallTypeWindowsInstaller, ""); err == nil {
		t.Fatal("expected non-windows installer uninstall error")
	}
}

func TestDetectPackageTypeAndSudo(t *testing.T) {
	if DetectPackageType("a.deb") != "deb" || DetectPackageType("a.rpm") != "rpm" ||
		DetectPackageType("a.msi") != "msi" || DetectPackageType("a.apk") != "apk" ||
		DetectPackageType("a.dmg") != "dmg" || DetectPackageType("a.tar.gz") != "" {
		t.Fatal("DetectPackageType returned unexpected value")
	}

	origExec := execCommandFunc
	origLookPath := execLookPathFunc
	origUID := getuidFunc
	origReadPass := termReadPasswordFunc
	defer func() {
		execCommandFunc = origExec
		execLookPathFunc = origLookPath
		getuidFunc = origUID
		termReadPasswordFunc = origReadPass
	}()

	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		return exec.Command("true")
	}
	execLookPathFunc = func(file string) (string, error) { return "/usr/bin/sudo", nil }

	getuidFunc = func() int { return 0 }
	if err := SudoRun("echo", "ok"); err != nil {
		t.Fatalf("SudoRun as root failed: %v", err)
	}

	getuidFunc = func() int { return 1000 }
	if err := SudoRun("echo", "cached"); err != nil {
		t.Fatalf("SudoRun cached failed: %v", err)
	}

	// Uncached sudo password path
	callNum := 0
	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		callNum++
		if callNum == 1 && len(args) > 0 && args[0] == "-n" {
			return exec.Command("false")
		}
		return exec.Command("cat")
	}
	termReadPasswordFunc = func(int) ([]byte, error) { return []byte("pw"), nil }
	if err := SudoRun("echo", "prompted"); err != nil {
		t.Fatalf("SudoRun prompted failed: %v", err)
	}

	execLookPathFunc = func(file string) (string, error) { return "", fmt.Errorf("missing") }
	if err := SudoRun("echo", "nosudo"); err == nil {
		t.Fatal("expected error when sudo unavailable")
	}
}

func TestBinDirPATHAndVersionedSymlink(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	inst := NewInstaller(binDir)
	if err := inst.EnsureBinDir(); err != nil {
		t.Fatalf("EnsureBinDir failed: %v", err)
	}

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	if !inst.BinDirInPATH() {
		t.Fatal("expected binDir in PATH")
	}

	t.Setenv("SHELL", "/bin/bash")
	if !strings.Contains(inst.AddToPATHInstructions(), ".bashrc") {
		t.Fatalf("unexpected bash instructions: %s", inst.AddToPATHInstructions())
	}
	t.Setenv("SHELL", "/bin/zsh")
	if !strings.Contains(inst.AddToPATHInstructions(), ".zshrc") {
		t.Fatalf("unexpected zsh instructions: %s", inst.AddToPATHInstructions())
	}
	t.Setenv("SHELL", "/usr/bin/fish")
	if !strings.Contains(inst.AddToPATHInstructions(), "fish_add_path") {
		t.Fatalf("unexpected fish instructions: %s", inst.AddToPATHInstructions())
	}

	curBin := filepath.Join(binDir, "tool")
	_ = os.WriteFile(curBin, []byte("bin"), 0755)
	vPath, err := CreateVersionedSymlink(binDir, "tool", "v1.0.0", curBin)
	if err != nil {
		t.Fatalf("CreateVersionedSymlink failed: %v", err)
	}
	if err := UninstallVersioned(curBin, vPath); err != nil {
		t.Fatalf("UninstallVersioned failed: %v", err)
	}
}

func TestInstallerEdgeCasesAndRollbackSymlinks(t *testing.T) {
	// Default installer options, storeDir/fetcher fallbacks
	instDef := NewInstallerWithOptions(t.TempDir(), "", nil)
	if instDef.storeDir() == "" || instDef.fetcher() == nil {
		t.Fatal("expected non-empty default storeDir and fetcher")
	}
	bare := &Installer{BinDir: t.TempDir()}
	if bare.storeDir() == "" || bare.fetcher() == nil {
		t.Fatal("expected zero-value Installer defaults")
	}

	// repoSlug variants
	if repoSlug(nil) != "" || repoSlug(&github.ReleaseInfo{Repo: "only"}) != "only" {
		t.Fatal("unexpected repoSlug result")
	}

	// Rollback with symlink target
	dir := t.TempDir()
	realV1 := filepath.Join(dir, "v1")
	realV2 := filepath.Join(dir, "v2")
	_ = os.WriteFile(realV1, []byte("one"), 0755)
	_ = os.WriteFile(realV2, []byte("two"), 0755)
	linkPath := filepath.Join(dir, "tool")
	_ = os.Symlink(realV1, linkPath)

	bak, err := BackupFile(linkPath)
	if err != nil {
		t.Fatalf("BackupFile symlink failed: %v", err)
	}
	_, _ = exposeBinary(realV2, linkPath, "linux")
	if err := RestoreFile(bak, linkPath); err != nil {
		t.Fatalf("RestoreFile symlink failed: %v", err)
	}
	gotTarget, _ := os.Readlink(linkPath)
	if gotTarget != realV1 {
		t.Fatalf("expected symlink restored to %s, got %s", realV1, gotTarget)
	}
	if err := RemoveBackup(bak); err != nil {
		t.Fatalf("RemoveBackup failed: %v", err)
	}
	if err := RemoveBackup(""); err != nil {
		t.Fatalf("RemoveBackup empty failed: %v", err)
	}
	if err := RestoreFile("", linkPath); err != nil {
		t.Fatalf("RestoreFile empty failed: %v", err)
	}

	// Copy extracted files with directory, symlink, and unsafe path
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(srcDir, "sub"), 0755)
	_ = os.WriteFile(filepath.Join(srcDir, "sub", "f"), []byte("x"), 0644)
	_ = os.Symlink("f", filepath.Join(srcDir, "sub", "link"))
	if err := copyExtractedFiles(srcDir, dstDir, []string{"sub", "sub/f", "sub/link"}); err != nil {
		t.Fatalf("copyExtractedFiles failed: %v", err)
	}
	if err := copyExtractedFiles(srcDir, dstDir, []string{"../escape"}); err == nil {
		t.Fatal("expected unsafe archive path error")
	}

	// Verify system, windows, and default fallback paths
	inst, binDir, _ := newTestInstaller(t)
	if !inst.Verify("sys", config.InstalledPackage{InstallType: config.InstallTypeSystem}) {
		t.Fatal("system package Verify should be true")
	}
	if inst.Verify("missing", config.InstalledPackage{InstallType: config.InstallTypeBinary}) {
		t.Fatal("missing default binary Verify should be false")
	}
	_ = os.MkdirAll(binDir, 0755)
	_ = os.WriteFile(filepath.Join(binDir, "present"), []byte("x"), 0755)
	if !inst.Verify("present", config.InstalledPackage{InstallType: config.InstallTypeBinary}) {
		t.Fatal("present default binary Verify should be true")
	}

	// Uninstall fallback when no metadata provided
	if err := inst.Uninstall("present", config.InstallTypeBinary, ""); err != nil {
		t.Fatalf("Uninstall default binary failed: %v", err)
	}
	if err := inst.Uninstall("never-existed", config.InstallTypeBinary, ""); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}

	// Windows dispatch via runtimeGOOS override on non-windows
	origGOOS := runtimeGOOS
	defer func() { runtimeGOOS = origGOOS }()
	runtimeGOOS = "windows"
	if _, err := inst.InstallWithOptions(context.Background(), "app", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "app.msi"}, InstallOptions{InstallType: "msi"}); err == nil {
		t.Fatal("expected non-windows MSI error")
	}
	if _, err := inst.InstallWithOptions(context.Background(), "app", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "setup.exe"}, InstallOptions{InstallType: "installer"}); err == nil {
		t.Fatal("expected non-windows installer error")
	}
	if _, err := inst.InstallWithOptions(context.Background(), "app", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "app.zip"}, InstallOptions{InstallType: "invalid"}); err == nil {
		t.Fatal("expected unsupported install_type error")
	}
	runtimeGOOS = origGOOS

	// resolveExposures error for missing configured binary and fallback regular file
	store := t.TempDir()
	_ = os.WriteFile(filepath.Join(store, "singlefile"), []byte("hello"), 0644)
	if _, err := resolveExposures("pkg", store, []string{"singlefile"}, []string{"missing-bin"}, "linux"); err == nil {
		t.Fatal("expected error for missing configured binary")
	}
	exps, err := resolveExposures("pkg", store, []string{"singlefile"}, nil, "linux")
	if err != nil || len(exps) != 1 || exps[0].exposedName != "pkg" {
		t.Fatalf("expected fallback regular file exposure, got %+v (%v)", exps, err)
	}
	if _, err := resolveExposures("pkg", store, nil, nil, "linux"); err == nil {
		t.Fatal("expected error when no files in package")
	}

	// Non-root system package install + uninstall fallback manager lookup
	origExec := execCommandFunc
	origLookPath := execLookPathFunc
	origUID := getuidFunc
	defer func() {
		execCommandFunc = origExec
		execLookPathFunc = origLookPath
		getuidFunc = origUID
	}()
	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		if name == "dpkg-deb" {
			return exec.Command("false")
		}
		return exec.Command("true")
	}
	execLookPathFunc = func(file string) (string, error) {
		if file == "apt" || file == "sudo" {
			return "/usr/bin/" + file, nil
		}
		return "", exec.ErrNotFound
	}
	getuidFunc = func() int { return 1000 }

	if name := extractDebPackageName("/tmp/foo_1.2.3_amd64.deb"); name != "foo" {
		t.Fatalf("extractDebPackageName fallback = %q, want foo", name)
	}
	if err := inst.uninstallSystemPackage("foo", "", ""); err != nil {
		t.Fatalf("uninstallSystemPackage fallback apt failed: %v", err)
	}
	execLookPathFunc = func(file string) (string, error) { return "", exec.ErrNotFound }
	if err := inst.uninstallSystemPackage("foo", "", ""); err == nil {
		t.Fatal("expected error when no package manager available")
	}

	// Unsupported system package type (.dmg)
	if _, err := inst.installSystemPackage(context.Background(), "app", &github.ReleaseInfo{TagName: "v1"}, &github.AssetInfo{Name: "app.dmg"}, "dmg", InstallOptions{}); err == nil {
		t.Fatal("expected unsupported package type error for dmg")
	}

	// Shell fallback & default PATH instructions
	t.Setenv("SHELL", "/bin/sh")
	if !strings.Contains(inst.AddToPATHInstructions(), "Add") {
		t.Fatalf("unexpected fallback PATH instruction: %s", inst.AddToPATHInstructions())
	}
	t.Setenv("SHELL", "")
	if detectShell() != "" {
		t.Fatal("expected empty detectShell when SHELL unset")
	}
	t.Run("empty PATH", func(t *testing.T) {
		t.Setenv("PATH", "")
		if inst.BinDirInPATH() {
			t.Fatal("expected BinDirInPATH=false when PATH empty")
		}
	})

	// Non-root system package install (sudo path) + rpm yum fallback
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pkg-bytes"))
	}))
	defer srv.Close()

	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		if name == "rpm" {
			return exec.Command("false")
		}
		return exec.Command("true")
	}
	execLookPathFunc = func(file string) (string, error) {
		if file == "yum" || file == "sudo" {
			return "/usr/bin/" + file, nil
		}
		return "", exec.ErrNotFound
	}
	getuidFunc = func() int { return 1000 }

	rpmRes, err := inst.Install("pkg", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{
		Name:        "pkg-1.0.rpm",
		DownloadURL: srv.URL + "/pkg.rpm",
	}, "auto")
	if err != nil || rpmRes.PackageManager != "yum" || rpmRes.SystemPkgName != "pkg" {
		t.Fatalf("expected yum fallback system install, got %+v (err=%v)", rpmRes, err)
	}

	// Non-root sudo failure on installSystemPackage
	execCommandFunc = func(name string, args ...string) *exec.Cmd {
		if name == "sudo" && len(args) > 0 && args[0] == "-n" {
			return exec.Command("true")
		}
		return exec.Command("false")
	}
	if _, err := inst.Install("pkgfail", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{
		Name:        "pkg-1.0.rpm",
		DownloadURL: srv.URL + "/pkg.rpm",
	}); err == nil {
		t.Fatal("expected sudo install failure")
	}

	// Root failure on installSystemPackage
	getuidFunc = func() int { return 0 }
	if _, err := inst.Install("pkgfailroot", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{
		Name:        "pkg-1.0.rpm",
		DownloadURL: srv.URL + "/pkg.rpm",
	}); err == nil {
		t.Fatal("expected root install failure")
	}

	// Uninstall system package fallback to dnf and yum when apt missing
	execCommandFunc = func(name string, args ...string) *exec.Cmd { return exec.Command("true") }
	execLookPathFunc = func(file string) (string, error) {
		if file == "dnf" {
			return "/usr/bin/dnf", nil
		}
		return "", exec.ErrNotFound
	}
	if err := inst.uninstallSystemPackage("foo", "foo-pkg", ""); err != nil {
		t.Fatalf("uninstallSystemPackage dnf fallback failed: %v", err)
	}
	execLookPathFunc = func(file string) (string, error) {
		if file == "yum" {
			return "/usr/bin/yum", nil
		}
		return "", exec.ErrNotFound
	}
	if err := inst.uninstallSystemPackage("foo", "foo-pkg", ""); err != nil {
		t.Fatalf("uninstallSystemPackage yum fallback failed: %v", err)
	}

	// Download failure paths for portable, AppImage, and system package
	badAsset := &github.AssetInfo{Name: "bad.tar.gz", DownloadURL: "http://127.0.0.1:1/fail"}
	inst.Fetcher.Retries = 0
	if _, err := inst.Install("bad", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, badAsset); err == nil {
		t.Fatal("expected download failure for portable")
	}
	if _, err := inst.Install("badapp", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "bad.AppImage", DownloadURL: "http://127.0.0.1:1/fail"}); err == nil {
		t.Fatal("expected download failure for AppImage")
	}
	if _, err := inst.Install("baddeb", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "bad.deb", DownloadURL: "http://127.0.0.1:1/fail"}); err == nil {
		t.Fatal("expected download failure for deb")
	}

	// Regular-file BackupFile + RestoreFile + RemoveBackup + BinaryPath
	winDir := t.TempDir()
	regFile := filepath.Join(winDir, "tool")
	_ = os.WriteFile(regFile, []byte("v1"), 0755)
	regBak, err := BackupFile(regFile)
	if err != nil {
		t.Fatalf("BackupFile regular failed: %v", err)
	}
	_ = os.WriteFile(regFile, []byte("v2"), 0755)
	if err := RestoreFile(regBak, regFile); err != nil {
		t.Fatalf("RestoreFile regular failed: %v", err)
	}
	if data, _ := os.ReadFile(regFile); string(data) != "v1" {
		t.Fatalf("expected restored v1, got %q", string(data))
	}
	_ = RemoveBackup(regBak)
	_ = RemoveBackup(filepath.Join(winDir, "nonexistent.bak"))
	if BinaryPath(winDir, "sys", config.InstallTypeSystem) != "" {
		t.Fatal("expected empty BinaryPath for system pkg")
	}
	if BinaryPath(winDir, "tool", config.InstallTypeBinary) != regFile {
		t.Fatal("unexpected BinaryPath for binary pkg")
	}

	// Windows portable exposeBinary + CleanupOldVersion no-op + missing file errors
	winSrc := filepath.Join(winDir, "tool.exe")
	winDst := filepath.Join(winDir, "bin", "tool.exe")
	_ = os.WriteFile(winSrc, []byte("exe"), 0755)
	if lt, err := exposeBinary(winSrc, winDst, "windows"); err != nil || lt == "" {
		t.Fatalf("exposeBinary windows failed: %q %v", lt, err)
	}
	inst.CleanupOldVersion("", "/some/new")
	inst.CleanupOldVersion("/same", "/same")
	if _, err := BackupFile(filepath.Join(winDir, "missing")); err == nil {
		t.Fatal("expected BackupFile error for missing file")
	}
	if err := RestoreFile(filepath.Join(winDir, "missing"), winDst); err == nil {
		t.Fatal("expected RestoreFile error for missing backup")
	}
	if err := copyFile(filepath.Join(winDir, "missing"), winDst); err == nil {
		t.Fatal("expected copyFile error for missing src")
	}
	if err := atomicCopyFile(filepath.Join(winDir, "missing"), winDst, 0755); err == nil {
		t.Fatal("expected atomicCopyFile error for missing src")
	}
	if firstWindowsExecutable([]string{"readme.txt"}) != "" {
		t.Fatal("expected empty firstWindowsExecutable")
	}
	t.Setenv("LOCALAPPDATA", "")
	if got := WindowsInstallRoot("tool", "v1"); !strings.Contains(got, "AppData") {
		t.Fatalf("expected AppData fallback in WindowsInstallRoot, got %q", got)
	}

	// Error when BinDir is a regular file (cannot create dir)
	fileAsDir := filepath.Join(winDir, "not-a-dir")
	_ = os.WriteFile(fileAsDir, []byte("x"), 0644)
	badInst := NewInstaller(fileAsDir)
	if _, err := badInst.Install("t", &github.ReleaseInfo{Owner: "o", Repo: "r", TagName: "v1"}, &github.AssetInfo{Name: "t.tar.gz"}); err == nil {
		t.Fatal("expected error when BinDir is a file")
	}
	if _, err := CreateVersionedSymlink(winDir, "t", "v1", filepath.Join(winDir, "missing")); err == nil {
		t.Fatal("expected CreateVersionedSymlink error for missing binary")
	}
	if _, err := exposeWindowsExecutable(filepath.Join(winDir, "missing"), winDst); err == nil {
		t.Fatal("expected exposeWindowsExecutable error for missing target")
	}
	if err := copyExtractedFiles(winDir, filepath.Join(winDir, "out"), []string{"missing-file"}); err == nil {
		t.Fatal("expected copyExtractedFiles error for missing file")
	}
}

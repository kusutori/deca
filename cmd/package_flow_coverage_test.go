package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
)

func TestPackageFlowsRejectInvalidOrIneligiblePackages(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))

	cfg := &config.Config{
		BinDir: filepath.Join(tmp, "bin"),
		OS:     runtime.GOOS,
		Arch:   runtime.GOARCH,
		Packages: map[string]config.Package{
			"badcond":    {Repo: "owner/tool", OS: "("},
			"ineligible": {Repo: "owner/tool", OS: "not-" + runtime.GOOS},
			"badrepo":    {Repo: "invalid-repository"},
		},
	}
	eng := newEngine(cfg, config.NewState(), filepath.Join(tmp, "state.json"))
	plan, err := eng.Plan(context.Background(), engine.PlanOptions{})
	if err != nil {
		t.Fatalf("Plan failed: %v", err)
	}
	if len(plan.Errors) != 2 {
		t.Fatalf("expected 2 plan errors (badcond + badrepo), got %+v", plan.Errors)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != engine.ActionSkip {
		t.Fatalf("expected 1 skipped action, got %+v", plan.Actions)
	}
}

func TestPackageFlowsReportReleaseFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	originalTransport := http.DefaultTransport
	http.DefaultTransport = &rewriteTransport{base: originalTransport, apiURL: serverURL}
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	tmp := t.TempDir()
	cfg := &config.Config{
		BinDir:   filepath.Join(tmp, "bin"),
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Packages: map[string]config.Package{"tool": {Repo: "owner/tool"}},
	}
	eng := newEngine(cfg, config.NewState(), filepath.Join(tmp, "state.json"))
	plan, err := eng.Plan(context.Background(), engine.PlanOptions{})
	if err != nil {
		t.Fatalf("Plan returned unexpected fatal err: %v", err)
	}
	if len(plan.Errors) != 1 {
		t.Fatalf("expected 1 release error, got %+v", plan.Errors)
	}
}

func TestInstallPackageReplacesExistingBinaryAndRollsBack(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))

	binDir := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(binDir, 0755)
	name := "tool"
	binaryName := name
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binaryPath := filepath.Join(binDir, binaryName)
	if err := os.WriteFile(binaryPath, []byte("old binary"), 0755); err != nil {
		t.Fatal(err)
	}

	archiveName := assetNameForRuntime(name)
	server := newAPIServer(t, &apiServerState{
		tag:       "v2.0.0",
		assetName: archiveName,
		assetData: tarGzBytes(binaryName, []byte("new binary")),
	})
	defer server.Close()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	originalTransport := http.DefaultTransport
	http.DefaultTransport = &rewriteTransport{base: originalTransport, apiURL: serverURL}
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	state := config.NewState()
	state.SetPackage(name, config.InstalledPackage{
		Repo:        "owner/tool",
		Version:     "v1.0.0",
		InstallType: config.InstallTypeBinary,
		ExposedPath: binaryPath,
	})
	cfg := &config.Config{
		BinDir: binDir,
		OS:     runtime.GOOS,
		Arch:   runtime.GOARCH,
		Packages: map[string]config.Package{
			name: {Repo: "owner/tool", Asset: "*"},
		},
	}

	eng := newEngine(cfg, state, filepath.Join(tmp, "state.json"))
	plan, err := eng.Plan(context.Background(), engine.PlanOptions{})
	if err != nil {
		t.Fatalf("Plan failed: %v", err)
	}
	report, err := eng.Execute(context.Background(), plan, engine.ExecOptions{})
	if err != nil || len(report.Failed) > 0 || len(report.Applied) != 1 {
		t.Fatalf("Execute failed: %+v (err=%v)", report, err)
	}

	content, err := os.ReadFile(binaryPath)
	if err != nil || string(content) != "new binary" {
		t.Fatalf("binary content = %q (err=%v)", string(content), err)
	}

	// Now simulate a corrupt v3 archive and verify rollback keeps v2 intact.
	badServer := newAPIServer(t, &apiServerState{
		tag:       "v3.0.0",
		assetName: archiveName,
		assetData: []byte("not a tar archive"),
	})
	defer badServer.Close()
	badURL, _ := url.Parse(badServer.URL)
	http.DefaultTransport = &rewriteTransport{base: originalTransport, apiURL: badURL}

	eng2 := newEngine(cfg, state, filepath.Join(tmp, "state.json"))
	plan2, err := eng2.Plan(context.Background(), engine.PlanOptions{})
	if err != nil {
		t.Fatalf("Plan 2 failed: %v", err)
	}
	report2, err := eng2.Execute(context.Background(), plan2, engine.ExecOptions{})
	if err != nil || len(report2.Failed) != 1 {
		t.Fatalf("expected 1 failed install, got %+v (err=%v)", report2, err)
	}
	contentAfter, err := os.ReadFile(binaryPath)
	if err != nil || string(contentAfter) != "new binary" {
		t.Fatalf("backup was not restored: %q (err=%v)", string(contentAfter), err)
	}
}

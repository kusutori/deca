package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/kusutori/deca/internal/config"
	decaerrors "github.com/kusutori/deca/internal/errors"
)

func TestGetLatestReleaseWithOptions_IncludePrerelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/owner/repo/releases" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"tag_name":   "v2.0.0-draft",
				"prerelease": true,
				"draft":      true,
				"assets":     []map[string]any{},
			},
			{
				"tag_name":   "v2.0.0-rc1",
				"prerelease": true,
				"draft":      false,
				"assets":     []map[string]any{},
				"html_url":   "https://example.com/release/prerelease",
			},
		})
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL), WithMirror(config.DefaultMirrorConfig().GetCurrentMirror()))
	release, err := client.GetLatestReleaseWithOptions(context.Background(), "owner", "repo", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if release.TagName != "v2.0.0-rc1" || !release.Prerelease {
		t.Fatalf("expected prerelease tag v2.0.0-rc1, got %+v", release)
	}
}

func TestReleaseAPIsDigestProxyAndSearch(t *testing.T) {
	var authHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v1.0.0",
				"html_url":     "https://example.com/v1",
				"published_at": "2024-01-02T03:04:05Z",
				"assets": []map[string]any{{
					"id":                   99,
					"name":                 "tool-linux-amd64.tar.gz",
					"browser_download_url": "https://github.com/owner/repo/releases/download/v1.0.0/tool-linux-amd64.tar.gz",
					"size":                 123,
					"digest":               "sha256:abcdef1234",
				}},
			})
		case "/repos/owner/repo/releases/tags/v1.0.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"assets":   []map[string]any{},
			})
		case "/repos/owner/repo/releases/assets/99":
			_ = json.NewEncoder(w).Encode(map[string]any{"digest": "sha256:abcdef1234"})
		case "/search/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"full_name":        "owner/repo",
					"name":             "repo",
					"description":      "desc",
					"stargazers_count": 42,
					"updated_at":       "2024-01-02T03:04:05Z",
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClient(
		WithBaseURL(server.URL),
		WithToken("secret-token"),
		WithDownloadProxy("https://proxy.example"),
		WithMirror(config.DefaultMirrorConfig().GetCurrentMirror()),
	)

	latest, err := client.GetLatestRelease(context.Background(), "owner", "repo")
	if err != nil {
		t.Fatalf("GetLatestRelease failed: %v", err)
	}
	if authHeader != "Bearer secret-token" {
		t.Fatalf("expected Bearer auth header, got %q", authHeader)
	}
	if latest.TagName != "v1.0.0" || len(latest.Assets) != 1 {
		t.Fatalf("unexpected latest release: %+v", latest)
	}
	if latest.Assets[0].Digest != "sha256:abcdef1234" {
		t.Fatalf("expected native digest decoded, got %q", latest.Assets[0].Digest)
	}
	wantURL := "https://proxy.example/https://github.com/owner/repo/releases/download/v1.0.0/tool-linux-amd64.tar.gz"
	if latest.Assets[0].DownloadURL != wantURL {
		t.Fatalf("DownloadURL = %q, want %q", latest.Assets[0].DownloadURL, wantURL)
	}

	if digest := client.GetAssetDigest(context.Background(), "owner", "repo", 99); digest != "sha256:abcdef1234" {
		t.Fatalf("GetAssetDigest = %q", digest)
	}

	byTag, err := client.GetReleaseByTag(context.Background(), "owner", "repo", "v1.0.0")
	if err != nil || byTag.TagName != "v1.0.0" {
		t.Fatalf("GetReleaseByTag failed: %v %+v", err, byTag)
	}

	results, err := client.SearchRepositories(context.Background(), "repo")
	if err != nil || len(results) != 1 || results[0].UpdatedAt != "2024-01-02" {
		t.Fatalf("SearchRepositories unexpected: %v %+v", err, results)
	}
}

func TestRateLimitError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL), WithMirror(config.DefaultMirrorConfig().GetCurrentMirror()))
	_, err := client.GetLatestRelease(context.Background(), "owner", "repo")
	if !decaerrors.Is(err, decaerrors.ErrCodeRateLimited) {
		t.Fatalf("expected RATE_LIMITED error, got %v", err)
	}
}

func TestFetchMultipleReleases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/ok/tool/releases/latest" {
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.2.3"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL), WithMirror(config.DefaultMirrorConfig().GetCurrentMirror()))
	results, errs := client.FetchMultipleReleases(context.Background(), []struct{ Owner, Repo string }{
		{Owner: "ok", Repo: "tool"},
		{Owner: "bad", Repo: "missing"},
	})
	if len(results) != 2 || results[0] == nil || results[0].TagName != "v1.2.3" {
		t.Fatalf("unexpected results: %+v", results)
	}
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %v", errs)
	}
}

func TestParseRepo(t *testing.T) {
	tests := []struct {
		input     string
		wantOwner string
		wantName  string
		wantErr   bool
	}{
		{"owner/repo", "owner", "repo", false},
		{"sharkdp/bat", "sharkdp", "bat", false},
		{"eza-community/eza", "eza-community", "eza", false},
		{"owner", "", "", true},
		{"/repo", "", "", true},
		{"owner/", "", "", true},
	}
	for _, tt := range tests {
		owner, name, err := ParseRepo(tt.input)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseRepo(%q): expected error", tt.input)
			}
			continue
		}
		if err != nil || owner != tt.wantOwner || name != tt.wantName {
			t.Errorf("ParseRepo(%q) = (%q, %q, %v), want (%q, %q, nil)", tt.input, owner, name, err, tt.wantOwner, tt.wantName)
		}
	}
}

func TestAnchoredGlobMatchAndMetadataFiltering(t *testing.T) {
	// Anchored glob must NOT match .deb.sha256 when pattern is *.deb
	if globMatch("*.deb", "app_1.0_amd64.deb.sha256") {
		t.Fatal("*.deb should not match .deb.sha256")
	}
	if !globMatch("*.deb", "app_1.0_amd64.deb") {
		t.Fatal("*.deb should match .deb")
	}

	// Metadata assets must be filtered out during auto selection
	rel := &ReleaseInfo{
		TagName: "v1.0.0",
		Assets: []AssetInfo{
			{Name: "tool-linux-amd64.tar.gz.sha256"},
			{Name: "tool-linux-amd64.tar.gz.sig"},
			{Name: "checksums.txt"},
			{Name: "tool-linux-amd64.tar.gz"},
		},
	}
	got, err := FindMatchingAsset(rel, "", "linux", "amd64")
	if err != nil {
		t.Fatalf("FindMatchingAsset failed: %v", err)
	}
	if got.Name != "tool-linux-amd64.tar.gz" {
		t.Fatalf("selected %q, want tool-linux-amd64.tar.gz", got.Name)
	}

	checksums := FindChecksumAssets(rel, got)
	if len(checksums) != 2 || checksums[0].Name != "tool-linux-amd64.tar.gz.sha256" || checksums[1].Name != "checksums.txt" {
		t.Fatalf("unexpected checksum assets: %+v", checksums)
	}
}

func TestAssetScoringPriority(t *testing.T) {
	t.Run("linux prefers native binary over archive over deb over appimage over rpm", func(t *testing.T) {
		rel := &ReleaseInfo{
			Assets: []AssetInfo{
				{Name: "tool-linux-amd64.rpm"},
				{Name: "tool-linux-amd64.AppImage"},
				{Name: "tool-linux-amd64.deb"},
				{Name: "tool-linux-amd64.tar.gz"},
				{Name: "tool-linux-amd64"},
			},
		}
		got, err := FindMatchingAsset(rel, "", "linux", "amd64")
		if err != nil || got.Name != "tool-linux-amd64" {
			t.Fatalf("expected standalone binary, got %v (err=%v)", got, err)
		}
	})

	t.Run("linux prefers musl archive over gnu archive when both exist", func(t *testing.T) {
		rel := &ReleaseInfo{
			Assets: []AssetInfo{
				{Name: "tool-x86_64-unknown-linux-gnu.tar.gz"},
				{Name: "tool-x86_64-unknown-linux-musl.tar.gz"},
			},
		}
		got, err := FindMatchingAsset(rel, "", "linux", "amd64")
		if err != nil || got.Name != "tool-x86_64-unknown-linux-musl.tar.gz" {
			t.Fatalf("expected musl archive, got %v (err=%v)", got, err)
		}
	})

	t.Run("macos universal binary matches arm64 and amd64", func(t *testing.T) {
		rel := &ReleaseInfo{
			Assets: []AssetInfo{
				{Name: "tool-darwin-universal.tar.gz"},
			},
		}
		for _, arch := range []string{"arm64", "amd64"} {
			got, err := FindMatchingAsset(rel, "", "darwin", arch)
			if err != nil || got.Name != "tool-darwin-universal.tar.gz" {
				t.Fatalf("darwin/%s expected universal match, got %v (%v)", arch, got, err)
			}
		}
	})

	t.Run("windows prefers exe then zip then msi", func(t *testing.T) {
		rel := &ReleaseInfo{
			Assets: []AssetInfo{
				{Name: "tool-windows-amd64.msi"},
				{Name: "tool-windows-amd64.zip"},
				{Name: "tool-windows-amd64.exe"},
			},
		}
		got, err := FindMatchingAsset(rel, "", "windows", "amd64")
		if err != nil || got.Name != "tool-windows-amd64.exe" {
			t.Fatalf("expected exe, got %v (err=%v)", got, err)
		}
	})
}

func TestTransformDownloadURLWithMirrorConfig(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("XDG_CONFIG_HOME", "")

	mirrorCfg := config.DefaultMirrorConfig()
	mirrorCfg.CurrentName = "GitHub Fast (China)"
	if err := config.SaveMirrorConfig(filepath.Join(tmpHome, ".config", "deca", "mirrors.toml"), mirrorCfg); err != nil {
		t.Fatal(err)
	}

	got := GetAssetDownloadURL("tool.tar.gz", "owner", "repo", "v1.0.0")
	want := "https://ghfast.top/https://github.com/owner/repo/releases/download/v1.0.0/tool.tar.gz"
	if got != want {
		t.Fatalf("GetAssetDownloadURL() = %q, want %q", got, want)
	}
}

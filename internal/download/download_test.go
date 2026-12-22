package download

import (
	"archive/tar"
	"archive/zip"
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
	"strings"
	"sync"
	"testing"

	"github.com/kusutori/deca/internal/cache"
	"github.com/kusutori/deca/internal/github"
	"github.com/ulikunitz/xz"
)

func TestFetcherDigestAndChecksumAssetVerification(t *testing.T) {
	payload := buildTarGz(t, map[string][]byte{
		"bin/tool": []byte("#!/bin/sh\necho ok\n"),
	})
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tool.tar.gz":
			_, _ = w.Write(payload)
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  other.tar.gz\n%s  tool.tar.gz\n", strings.Repeat("0", 64), sumHex)
		case "/bad-checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  tool.tar.gz\n", strings.Repeat("f", 64))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	t.Run("native GitHub API digest verified and cached", func(t *testing.T) {
		c := cache.NewCacheAt(t.TempDir())
		f := NewFetcher(c)
		f.ShowProgress = false

		res, err := f.Fetch(context.Background(), FetchOptions{
			Repo:    "owner/tool",
			Version: "v1.0.0",
			Asset: &github.AssetInfo{
				Name:        "tool.tar.gz",
				DownloadURL: serverURL + "/tool.tar.gz",
				Digest:      "sha256:" + sumHex,
			},
			Extract: true,
		})
		if err != nil {
			t.Fatalf("Fetch failed: %v", err)
		}
		defer os.RemoveAll(res.TempDir)

		if !res.Verified || res.SHA256 != sumHex || res.FromCache {
			t.Fatalf("unexpected result: %+v", res)
		}

		// Second fetch hits cache and still verifies
		res2, err := f.Fetch(context.Background(), FetchOptions{
			Repo:    "owner/tool",
			Version: "v1.0.0",
			Asset: &github.AssetInfo{
				Name:        "tool.tar.gz",
				DownloadURL: serverURL + "/tool.tar.gz",
				Digest:      "sha256:" + sumHex,
			},
			Extract: true,
		})
		if err != nil {
			t.Fatalf("second Fetch failed: %v", err)
		}
		defer os.RemoveAll(res2.TempDir)
		if !res2.FromCache || !res2.Verified {
			t.Fatalf("expected cache hit + verified, got %+v", res2)
		}
	})

	t.Run("release checksums.txt verification", func(t *testing.T) {
		f := NewFetcher(cache.NewCacheAt(t.TempDir()))
		f.ShowProgress = false

		res, err := f.Fetch(context.Background(), FetchOptions{
			Repo:    "owner/tool",
			Version: "v1.0.0",
			Asset: &github.AssetInfo{
				Name:        "tool.tar.gz",
				DownloadURL: serverURL + "/tool.tar.gz",
			},
			ChecksumAssets: []github.AssetInfo{
				{Name: "checksums.txt", DownloadURL: serverURL + "/checksums.txt"},
			},
			Extract: true,
		})
		if err != nil {
			t.Fatalf("Fetch with checksum asset failed: %v", err)
		}
		defer os.RemoveAll(res.TempDir)
		if !res.Verified {
			t.Fatal("expected Verified=true from checksums.txt")
		}
	})

	t.Run("checksum mismatch fails cleanly", func(t *testing.T) {
		f := NewFetcher(cache.NewCacheAt(t.TempDir()))
		f.ShowProgress = false

		_, err := f.Fetch(context.Background(), FetchOptions{
			Repo:    "owner/tool",
			Version: "v1.0.0",
			Asset: &github.AssetInfo{
				Name:        "tool.tar.gz",
				DownloadURL: serverURL + "/tool.tar.gz",
			},
			ChecksumAssets: []github.AssetInfo{
				{Name: "bad-checksums.txt", DownloadURL: serverURL + "/bad-checksums.txt"},
			},
			Extract: true,
		})
		if err == nil || !strings.Contains(err.Error(), "checksum verification failed") {
			t.Fatalf("expected checksum mismatch error, got %v", err)
		}
	})
}

func TestFetcherConcurrentDownloadsRaceFree(t *testing.T) {
	p1 := []byte("binary-one")
	p2 := []byte("binary-two")
	s1 := sha256.Sum256(p1)
	s2 := sha256.Sum256(p2)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			_, _ = w.Write(p1)
			return
		}
		_, _ = w.Write(p2)
	}))
	defer server.Close()

	f := NewFetcher(cache.NewCacheAt(t.TempDir()))
	f.ShowProgress = false

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			asset := &github.AssetInfo{Name: "a", DownloadURL: server.URL + "/a", Digest: "sha256:" + hex.EncodeToString(s1[:])}
			if idx%2 == 1 {
				asset = &github.AssetInfo{Name: "b", DownloadURL: server.URL + "/b", Digest: "sha256:" + hex.EncodeToString(s2[:])}
			}
			res, err := f.Fetch(context.Background(), FetchOptions{
				Repo:    fmt.Sprintf("owner/pkg%d", idx%2),
				Version: "v1",
				Asset:   asset,
			})
			if err != nil {
				errs <- err
				return
			}
			_ = os.RemoveAll(res.TempDir)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent fetch failed: %v", err)
	}
}

func TestArchiveExtractionAndSecurity(t *testing.T) {
	t.Run("tar.gz path traversal and symlink escape rejected", func(t *testing.T) {
		// Path traversal
		evilTar := buildTarGz(t, map[string][]byte{"../../evil.txt": []byte("nope")})
		tarPath := filepath.Join(t.TempDir(), "evil.tar.gz")
		_ = os.WriteFile(tarPath, evilTar, 0644)
		if _, err := extractTarGz(tarPath, t.TempDir()); err == nil {
			t.Fatal("expected tar path traversal error")
		}

		// Symlink escape
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{
			Name:     "escape",
			Typeflag: tar.TypeSymlink,
			Linkname: "/etc/passwd",
		})
		_ = tw.Close()
		_ = gz.Close()
		symPath := filepath.Join(t.TempDir(), "sym.tar.gz")
		_ = os.WriteFile(symPath, buf.Bytes(), 0644)
		if _, err := extractTarGz(symPath, t.TempDir()); err == nil {
			t.Fatal("expected tar symlink escape error")
		}
	})

	t.Run("prefix bypass prevented by ensureWithinDir", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "dest")
		evil := base + "-evil/file"
		if err := ensureWithinDir(base, evil); err == nil {
			t.Fatal("expected prefix bypass to be rejected")
		}
	})

	t.Run("tar.xz and zip extraction", func(t *testing.T) {
		// tar.xz
		var xzBuf bytes.Buffer
		xzw, err := xz.NewWriter(&xzBuf)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(xzw)
		content := []byte("xz-binary")
		_ = tw.WriteHeader(&tar.Header{Name: "tool", Mode: 0755, Size: int64(len(content))})
		_, _ = tw.Write(content)
		_ = tw.Close()
		_ = xzw.Close()

		xzPath := filepath.Join(t.TempDir(), "tool.tar.xz")
		_ = os.WriteFile(xzPath, xzBuf.Bytes(), 0644)
		dest := t.TempDir()
		files, err := extractTarXz(xzPath, dest)
		if err != nil || len(files) != 1 {
			t.Fatalf("extractTarXz failed: %v %v", files, err)
		}

		// zip
		var zipBuf bytes.Buffer
		zw := zip.NewWriter(&zipBuf)
		fw, _ := zw.Create("tool.exe")
		_, _ = fw.Write([]byte("win-bin"))
		_ = zw.Close()

		zipPath := filepath.Join(t.TempDir(), "tool.zip")
		_ = os.WriteFile(zipPath, zipBuf.Bytes(), 0644)
		zdest := t.TempDir()
		zfiles, err := extractZip(zipPath, zdest)
		if err != nil || len(zfiles) != 1 {
			t.Fatalf("extractZip failed: %v %v", zfiles, err)
		}
	})
}

func TestParseChecksumReaderMultiFileDoesNotFalseMatch(t *testing.T) {
	multi := strings.NewReader(
		strings.Repeat("a", 64) + "  other-darwin.tar.gz\n" +
			strings.Repeat("b", 64) + "  other-windows.zip\n",
	)
	if info, err := ParseChecksumReader(multi, "tool-linux.tar.gz"); err == nil {
		t.Fatalf("expected error when filename missing from multi-file checksums, got %+v", info)
	}

	bsd := strings.NewReader("SHA256 (tool-linux.tar.gz) = " + strings.Repeat("c", 64) + "\n")
	info, err := ParseChecksumReader(bsd, "tool-linux.tar.gz")
	if err != nil || info.Expected != strings.Repeat("c", 64) {
		t.Fatalf("BSD style checksum parse failed: %+v %v", info, err)
	}

	bare := strings.NewReader(strings.Repeat("d", 64) + "\n")
	info, err = ParseChecksumReader(bare, "tool-linux.tar.gz")
	if err != nil || info.Expected != strings.Repeat("d", 64) {
		t.Fatalf("single bare hash parse failed: %+v %v", info, err)
	}
}

func TestFindBinaryAndFileSize(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0755)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("docs"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "bin", "rg"), []byte("#!/bin/sh\n"), 0755)

	got := FindBinary([]string{"README.md", "bin/rg"}, "ripgrep", dir)
	if got != "bin/rg" {
		t.Fatalf("FindBinary = %q, want bin/rg", got)
	}

	if FileSize(500) != "500 B" || FileSize(2048) != "2.0 KB" {
		t.Fatalf("unexpected FileSize outputs: %q %q", FileSize(500), FileSize(2048))
	}
}

func buildTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0755,
			Size: int64(len(content)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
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

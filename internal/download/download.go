package download

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kusutori/deca/internal/cache"
	"github.com/kusutori/deca/internal/github"
	"github.com/mattn/go-isatty"
	"github.com/schollz/progressbar/v3"
	"github.com/ulikunitz/xz"
)

var (
	isTerminal               = isatty.IsTerminal
	progressWriter io.Writer = os.Stderr
	httpGetFunc              = defaultHTTPGet
)

func defaultHTTPGet(url string) (*http.Response, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "deca")
	return client.Do(req)
}

// Fetcher downloads, verifies, caches, and extracts release assets without global mutable state.
type Fetcher struct {
	HTTPClient     *http.Client
	Cache          *cache.Cache
	ShowProgress   bool
	ProgressWriter io.Writer
	Retries        int
}

// NewFetcher creates a Fetcher with sensible defaults.
func NewFetcher(c *cache.Cache) *Fetcher {
	if c == nil {
		c = cache.NewCache()
	}
	return &Fetcher{
		HTTPClient:     &http.Client{Timeout: 5 * time.Minute},
		Cache:          c,
		ShowProgress:   true,
		ProgressWriter: progressWriter,
		Retries:        2,
	}
}

// FetchOptions specifies a single asset download/verify/extract operation.
type FetchOptions struct {
	Repo           string
	Version        string
	Asset          *github.AssetInfo
	ChecksumAssets []github.AssetInfo
	Extract        bool
	ShowProgress   *bool // Optional per-call override (e.g. false during concurrent downloads)
}

// DownloadResult contains the outcome of a download/extract operation.
type DownloadResult struct {
	Asset     *github.AssetInfo
	Path      string
	Files     []string
	TempDir   string // Caller must clean up this directory after use
	IsBinary  bool
	SHA256    string
	Verified  bool
	FromCache bool
}

// Fetch downloads (or loads from cache), verifies checksums, and optionally extracts an asset.
func (f *Fetcher) Fetch(ctx context.Context, opts FetchOptions) (*DownloadResult, error) {
	if opts.Asset == nil {
		return nil, fmt.Errorf("asset is nil")
	}

	tempDir, err := os.MkdirTemp("", "deca-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(tempDir)
		}
	}()

	downloadPath := filepath.Join(tempDir, filepath.Base(opts.Asset.Name))
	var fromCache bool
	var sha256Hex string

	if opts.Repo != "" && opts.Version != "" && f.Cache != nil {
		if cachedPath := f.Cache.Get(opts.Repo, opts.Version, opts.Asset.Name); cachedPath != "" {
			if err := copyFile(cachedPath, downloadPath); err == nil {
				fromCache = true
			}
		}
	}

	showProgress := f.ShowProgress
	if opts.ShowProgress != nil {
		showProgress = *opts.ShowProgress
	}

	if !fromCache {
		sha, err := f.downloadWithRetry(ctx, opts.Asset.DownloadURL, downloadPath, showProgress)
		if err != nil {
			return nil, fmt.Errorf("failed to download %s: %w", opts.Asset.Name, err)
		}
		sha256Hex = sha
	} else {
		sha, err := ComputeSHA256(downloadPath)
		if err != nil {
			return nil, fmt.Errorf("failed to compute checksum for cached %s: %w", opts.Asset.Name, err)
		}
		sha256Hex = sha
	}

	verified, err := f.verifyAsset(ctx, downloadPath, sha256Hex, opts.Asset, opts.ChecksumAssets)
	if err != nil {
		// If a cached file failed verification, evict it and retry fresh download once.
		if fromCache && opts.Repo != "" && opts.Version != "" && f.Cache != nil {
			_ = f.Cache.Remove(opts.Repo, opts.Version, opts.Asset.Name)
			sha, dlErr := f.downloadWithRetry(ctx, opts.Asset.DownloadURL, downloadPath, showProgress)
			if dlErr != nil {
				return nil, fmt.Errorf("failed to re-download %s after cache verification failure: %w", opts.Asset.Name, dlErr)
			}
			sha256Hex = sha
			fromCache = false
			verified, err = f.verifyAsset(ctx, downloadPath, sha256Hex, opts.Asset, opts.ChecksumAssets)
		}
		if err != nil {
			return nil, err
		}
	}

	if !fromCache && opts.Repo != "" && opts.Version != "" && f.Cache != nil {
		_ = f.Cache.EnsureDir()
		_, _ = f.Cache.Put(opts.Repo, opts.Version, opts.Asset.Name, downloadPath)
	}

	result := &DownloadResult{
		Asset:     opts.Asset,
		Path:      downloadPath,
		TempDir:   tempDir,
		SHA256:    sha256Hex,
		Verified:  verified,
		FromCache: fromCache,
	}

	if opts.Extract {
		if err := extractAsset(opts.Asset.Name, downloadPath, tempDir, result); err != nil {
			return nil, err
		}
	} else {
		result.Files = []string{filepath.Base(opts.Asset.Name)}
		result.IsBinary = true
	}

	cleanupOnErr = false
	return result, nil
}

func extractAsset(assetName, downloadPath, tempDir string, result *DownloadResult) error {
	lower := strings.ToLower(assetName)
	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		files, err := extractTarGz(downloadPath, tempDir)
		if err != nil {
			return fmt.Errorf("failed to extract tar.gz: %w", err)
		}
		result.Files = files
		result.IsBinary = true
	case strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz"):
		files, err := extractTarXz(downloadPath, tempDir)
		if err != nil {
			return fmt.Errorf("failed to extract tar.xz: %w", err)
		}
		result.Files = files
		result.IsBinary = true
	case strings.HasSuffix(lower, ".zip"):
		files, err := extractZip(downloadPath, tempDir)
		if err != nil {
			return fmt.Errorf("failed to extract zip: %w", err)
		}
		result.Files = files
		result.IsBinary = true
	default:
		result.Files = []string{filepath.Base(assetName)}
		result.IsBinary = true
	}
	return nil
}

func (f *Fetcher) verifyAsset(ctx context.Context, filePath, actualSHA256 string, asset *github.AssetInfo, checksumAssets []github.AssetInfo) (bool, error) {
	// 1. Native GitHub API digest (highest trust, zero extra requests).
	if asset.Digest != "" {
		digest := strings.TrimSpace(asset.Digest)
		if strings.HasPrefix(strings.ToLower(digest), "sha256:") {
			expected := strings.ToLower(strings.TrimPrefix(strings.ToLower(digest), "sha256:"))
			if strings.ToLower(actualSHA256) != expected {
				return false, fmt.Errorf("checksum verification failed for %s: expected %s, got %s", asset.Name, expected, actualSHA256)
			}
			return true, nil
		}
	}

	// 2. Checksum assets published in the same GitHub Release.
	for _, csAsset := range checksumAssets {
		info, err := f.fetchAndParseChecksum(ctx, csAsset.DownloadURL, asset.Name)
		if err != nil || info == nil {
			continue
		}
		if info.Type == ChecksumTypeSHA256 {
			if strings.ToLower(actualSHA256) != strings.ToLower(info.Expected) {
				return false, fmt.Errorf("checksum verification failed for %s: expected %s, got %s", asset.Name, info.Expected, actualSHA256)
			}
			return true, nil
		}
		if err := VerifyChecksum(filePath, info.Expected, info.Type); err != nil {
			return false, fmt.Errorf("checksum verification failed for %s: %w", asset.Name, err)
		}
		return true, nil
	}

	return false, nil
}

func (f *Fetcher) fetchAndParseChecksum(ctx context.Context, url, targetAssetName string) (*ChecksumInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "deca")

	client := f.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	// Limit checksum manifest read to 4 MiB to protect memory.
	return ParseChecksumReader(io.LimitReader(resp.Body, 4<<20), targetAssetName)
}

func (f *Fetcher) downloadWithRetry(ctx context.Context, url, dstPath string, showProgress bool) (string, error) {
	attempts := f.Retries + 1
	if attempts < 1 {
		attempts = 1
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt) * 300 * time.Millisecond
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
			}
		}

		sha, retryable, err := f.downloadOnce(ctx, url, dstPath, showProgress)
		if err == nil {
			return sha, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			break
		}
	}
	return "", lastErr
}

func (f *Fetcher) downloadOnce(ctx context.Context, url, dstPath string, showProgress bool) (string, bool, error) {
	var resp *http.Response
	var err error

	if f.HTTPClient != nil {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if reqErr != nil {
			return "", false, reqErr
		}
		req.Header.Set("User-Agent", "deca")
		resp, err = f.HTTPClient.Do(req)
	} else {
		resp, err = httpGetFunc(url)
	}
	if err != nil {
		return "", true, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
		return "", retryable, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	tmpPath := dstPath + ".part"
	out, err := os.Create(tmpPath)
	if err != nil {
		return "", false, err
	}

	hasher := sha256.New()
	var bar *progressbar.ProgressBar
	if showProgress {
		bar = progressBarFor(resp.ContentLength, filepath.Base(dstPath), f.ProgressWriter)
	}

	writers := []io.Writer{out, hasher}
	if bar != nil {
		writers = append(writers, bar)
	}
	_, copyErr := io.Copy(io.MultiWriter(writers...), resp.Body)
	if bar != nil {
		_ = bar.Finish()
	}
	closeErr := out.Close()

	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", true, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", false, closeErr
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(dstPath)
		if retryErr := os.Rename(tmpPath, dstPath); retryErr != nil {
			_ = os.Remove(tmpPath)
			return "", false, err
		}
	}

	return hex.EncodeToString(hasher.Sum(nil)), false, nil
}

// DownloadAndExtract downloads an asset without caching and extracts archives.
func DownloadAndExtract(asset *github.AssetInfo, targetOS, targetArch string) (*DownloadResult, error) {
	f := &Fetcher{
		HTTPClient:     nil, // uses httpGetFunc for legacy test hooks
		Cache:          nil,
		ShowProgress:   true,
		ProgressWriter: progressWriter,
	}
	return f.Fetch(context.Background(), FetchOptions{
		Asset:   asset,
		Extract: true,
	})
}

// DownloadAndExtractWithCache downloads an asset with caching and extracts archives.
func DownloadAndExtractWithCache(asset *github.AssetInfo, targetOS, targetArch string, repo, version string) (*DownloadResult, error) {
	f := &Fetcher{
		HTTPClient:     nil,
		Cache:          cache.NewCache(),
		ShowProgress:   true,
		ProgressWriter: progressWriter,
	}
	return f.Fetch(context.Background(), FetchOptions{
		Repo:    repo,
		Version: version,
		Asset:   asset,
		Extract: true,
	})
}

// DownloadFile downloads a file from url to path.
func DownloadFile(url, path string) error {
	f := &Fetcher{
		HTTPClient:     nil,
		ShowProgress:   true,
		ProgressWriter: progressWriter,
	}
	_, err := f.downloadWithRetry(context.Background(), url, path, true)
	return err
}

func progressBarFor(contentLength int64, filename string, writer io.Writer) *progressbar.ProgressBar {
	if contentLength <= 0 || writer == nil {
		return nil
	}
	if !isTerminal(os.Stderr.Fd()) {
		return nil
	}

	return progressbar.NewOptions64(contentLength,
		progressbar.OptionSetDescription("Downloading "+filename),
		progressbar.OptionSetWriter(writer),
		progressbar.OptionShowBytes(true),
		progressbar.OptionShowCount(),
		progressbar.OptionSetWidth(40),
		progressbar.OptionThrottle(65*time.Millisecond),
		progressbar.OptionSpinnerType(14),
		progressbar.OptionFullWidth(),
		progressbar.OptionSetRenderBlankState(true),
		progressbar.OptionClearOnFinish(),
		progressbar.OptionEnableColorCodes(true),
		progressbar.OptionSetTheme(progressbar.Theme{
			Saucer:        "[cyan]=[reset]",
			SaucerHead:    "[cyan]>[reset]",
			SaucerPadding: " ",
			BarStart:      "[",
			BarEnd:        "]",
		}),
		progressbar.OptionOnCompletion(func() {
			_, _ = fmt.Fprint(writer, "\n")
		}),
	)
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
	return dstFile.Chmod(srcInfo.Mode())
}

// ensureWithinDir prevents Zip Slip / Tar Slip path traversal, including same-prefix directory bypasses.
func ensureWithinDir(baseDir, targetPath string) error {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("archive entry escapes target directory: %s", targetPath)
	}
	return nil
}

func extractTarGz(path, dest string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	gzReader, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer gzReader.Close()

	return extractTar(gzReader, dest)
}

func extractTarXz(path, dest string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	xzReader, err := xz.NewReader(file)
	if err != nil {
		return nil, err
	}

	return extractTar(xzReader, dest)
}

func extractZip(path, dest string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}

	reader, err := zip.NewReader(file, stat.Size())
	if err != nil {
		return nil, err
	}

	var files []string
	for _, f := range reader.File {
		outPath := filepath.Join(dest, f.Name)
		if err := ensureWithinDir(dest, outPath); err != nil {
			return nil, fmt.Errorf("zip entry outside of target dir: %s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(outPath, 0755); err != nil {
				return nil, err
			}
			continue
		}

		if err := extractZipEntry(f, outPath); err != nil {
			return nil, err
		}
		files = append(files, f.Name)
	}

	return files, nil
}

func extractZipEntry(f *zip.File, outPath string) error {
	src, err := f.Open()
	if err != nil {
		return err
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return err
	}
	dst, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode())
	if err != nil {
		return err
	}
	defer dst.Close()

	_, err = io.Copy(dst, src)
	return err
}

func extractTar(reader io.Reader, dest string) ([]string, error) {
	tarReader := tar.NewReader(reader)

	var files []string
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		outPath := filepath.Join(dest, header.Name)
		if err := ensureWithinDir(dest, outPath); err != nil {
			return nil, fmt.Errorf("tar entry outside of target dir: %s", header.Name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(outPath, 0755); err != nil {
				return nil, err
			}
			files = append(files, header.Name)
		case tar.TypeReg:
			if err := extractTarFile(tarReader, outPath, header.FileInfo().Mode()); err != nil {
				return nil, err
			}
			files = append(files, header.Name)
		case tar.TypeSymlink:
			linkTarget := header.Linkname
			resolved := linkTarget
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(outPath), resolved)
			}
			if err := ensureWithinDir(dest, resolved); err != nil {
				return nil, fmt.Errorf("tar symlink escapes target dir: %s -> %s", header.Name, header.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
				return nil, err
			}
			_ = os.Remove(outPath)
			if err := os.Symlink(linkTarget, outPath); err != nil {
				return nil, err
			}
			files = append(files, header.Name)
		}
	}

	return files, nil
}

func extractTarFile(r io.Reader, outPath string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return err
	}
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer outFile.Close()

	if _, err := io.Copy(outFile, r); err != nil {
		return err
	}
	return os.Chmod(outPath, mode)
}

// FindBinary finds the best matching binary in extracted files.
func FindBinary(files []string, name string, tempDir string) string {
	isRegularFile := func(rel string) (os.FileInfo, bool) {
		if tempDir == "" {
			return nil, true
		}
		info, err := os.Stat(filepath.Join(tempDir, rel))
		if err != nil || info.IsDir() {
			return nil, false
		}
		return info, true
	}

	// 1. Exact basename match (with or without .exe)
	for _, ext := range []string{"", ".exe"} {
		for _, f := range files {
			if filepath.Base(f) == name+ext {
				if _, ok := isRegularFile(f); ok {
					return f
				}
			}
		}
	}

	// 2. Case-insensitive exact match
	for _, f := range files {
		if _, ok := isRegularFile(f); !ok {
			continue
		}
		base := filepath.Base(f)
		if strings.EqualFold(base, name) || strings.EqualFold(base, name+".exe") {
			return f
		}
	}

	// 3. Executable inside a bin/ directory
	if tempDir != "" {
		for _, f := range files {
			info, ok := isRegularFile(f)
			if !ok {
				continue
			}
			if filepath.Base(filepath.Dir(f)) == "bin" && (info.Mode()&0111 != 0 || strings.HasSuffix(strings.ToLower(f), ".exe")) {
				return f
			}
		}
	}

	// 4. Executable whose basename contains name (skipping obvious docs/manpages)
	for _, f := range files {
		info, ok := isRegularFile(f)
		if !ok {
			continue
		}
		base := strings.ToLower(filepath.Base(f))
		if isNonExecutableDoc(base) {
			continue
		}
		if strings.Contains(base, strings.ToLower(name)) {
			if tempDir == "" || info.Mode()&0111 != 0 || strings.HasSuffix(base, ".exe") {
				return f
			}
		}
	}

	// 5. Fallback: first executable regular file
	if tempDir != "" {
		for _, f := range files {
			info, ok := isRegularFile(f)
			if ok && (info.Mode()&0111 != 0 || strings.HasSuffix(strings.ToLower(f), ".exe")) {
				return f
			}
		}
	}

	return ""
}

func isNonExecutableDoc(lowerBase string) bool {
	for _, ext := range []string{".md", ".txt", ".1", ".man", ".bash", ".zsh", ".fish", ".nu", ".ps1", ".json", ".toml", ".yaml", ".yml", ".desktop", ".png", ".svg"} {
		if strings.HasSuffix(lowerBase, ext) {
			return true
		}
	}
	return false
}

// FileSize returns a human-readable file size.
func FileSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}

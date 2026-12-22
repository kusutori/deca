package cache

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kusutori/deca/internal/paths"
)

// Cache manages downloaded release assets on disk using a lossless hierarchical layout:
// <RootDir>/<owner>/<repo>/<version>/<assetName>.
type Cache struct {
	RootDir string
}

// NewCache creates a new cache manager rooted at the platform-appropriate cache directory.
func NewCache() *Cache {
	return &Cache{RootDir: paths.CacheDir()}
}

// NewCacheAt creates a cache manager rooted at rootDir (useful for testing).
func NewCacheAt(rootDir string) *Cache {
	return &Cache{RootDir: rootDir}
}

// GetPath returns the cache path for a given repo ("owner/repo"), version, and asset.
func (c *Cache) GetPath(repo, version, assetName string) string {
	owner, name := splitRepo(repo)
	safeVersion := paths.SanitizeSegment(version)
	safeAsset := filepath.Base(assetName)
	return filepath.Join(c.RootDir, paths.SanitizeSegment(owner), paths.SanitizeSegment(name), safeVersion, safeAsset)
}

func splitRepo(repo string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(repo), "/", 2)
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		return parts[0], parts[1]
	}
	return "_", strings.TrimSpace(repo)
}

// GetCachePath returns the cache path for a repo, version, and asset.
func (c *Cache) GetCachePath(repo, version, assetName string) (string, error) {
	return c.GetPath(repo, version, assetName), nil
}

// Get returns the cached file path if it exists and is a regular file, or empty string otherwise.
func (c *Cache) Get(repo, version, assetName string) string {
	path := c.GetPath(repo, version, assetName)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	return path
}

// Put atomically stores a copy of sourcePath in the cache.
func (c *Cache) Put(repo, version, assetName, sourcePath string) (string, error) {
	cachePath := c.GetPath(repo, version, assetName)
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("failed to create cache directory: %w", err)
	}

	if err := atomicCopyFile(sourcePath, cachePath); err != nil {
		return "", fmt.Errorf("failed to copy to cache: %w", err)
	}

	return cachePath, nil
}

// Exists reports whether a file exists in the cache.
func (c *Cache) Exists(repo, version, assetName string) bool {
	return c.Get(repo, version, assetName) != ""
}

// Remove deletes a single cached file.
func (c *Cache) Remove(repo, version, assetName string) error {
	return os.Remove(c.GetPath(repo, version, assetName))
}

// Clean removes the entire cache directory.
func (c *Cache) Clean() error {
	return os.RemoveAll(c.RootDir)
}

// CleanOrphans removes cached files not present in statePackages (keyed as "owner/repo/version/asset").
func (c *Cache) CleanOrphans(statePackages map[string]struct{}) error {
	entries, err := c.ListEntries()
	if err != nil {
		return err
	}

	for _, entry := range entries {
		key := entry.Repo + "/" + entry.Version + "/" + entry.AssetName
		keyNoV := entry.Repo + "/" + strings.TrimPrefix(entry.Version, "v") + "/" + entry.AssetName
		_, keepExact := statePackages[key]
		_, keepNoV := statePackages[keyNoV]
		if !keepExact && !keepNoV {
			_ = os.Remove(entry.Path)
			pruneEmptyParents(filepath.Dir(entry.Path), c.RootDir)
		}
	}

	return nil
}

func pruneEmptyParents(dir, stopAt string) {
	absStop, err := filepath.Abs(stopAt)
	if err != nil {
		return
	}
	for {
		absDir, err := filepath.Abs(dir)
		if err != nil || absDir == absStop || !strings.HasPrefix(absDir, absStop+string(filepath.Separator)) {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// Entry represents a cached artifact.
type Entry struct {
	Repo      string
	Version   string
	AssetName string
	Path      string
	Size      int64
}

// ListEntries returns all cached entries with lossless owner/repo reconstruction.
func (c *Cache) ListEntries() ([]Entry, error) {
	if _, err := os.Stat(c.RootDir); os.IsNotExist(err) {
		return nil, nil
	}

	var entries []Entry
	err := filepath.Walk(c.RootDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		// Skip in-flight atomic temp files.
		if strings.HasPrefix(filepath.Base(path), ".deca-cache-") {
			return nil
		}

		rel, err := filepath.Rel(c.RootDir, path)
		if err != nil {
			return nil
		}

		parts := strings.Split(rel, string(filepath.Separator))
		switch {
		case len(parts) >= 4:
			// New lossless layout: <owner>/<repo>/<version>/<assetName>
			repo := parts[0] + "/" + parts[1]
			if parts[0] == "_" {
				repo = parts[1]
			}
			entries = append(entries, Entry{
				Repo:      repo,
				Version:   parts[2],
				AssetName: filepath.Join(parts[3:]...),
				Path:      path,
				Size:      info.Size(),
			})
		case len(parts) == 3:
			// Backward compatibility with legacy layout: <owner-repo>/<version>/<assetName>
			entries = append(entries, Entry{
				Repo:      parts[0],
				Version:   parts[1],
				AssetName: parts[2],
				Path:      path,
				Size:      info.Size(),
			})
		}

		return nil
	})

	return entries, err
}

// Size returns the total size of the cache in bytes.
func (c *Cache) Size() (int64, error) {
	if _, err := os.Stat(c.RootDir); os.IsNotExist(err) {
		return 0, nil
	}
	var total int64
	err := filepath.Walk(c.RootDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasPrefix(filepath.Base(path), ".deca-cache-") {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// Count returns the number of cached files.
func (c *Cache) Count() (int, error) {
	entries, err := c.ListEntries()
	if err != nil {
		return 0, err
	}
	return len(entries), nil
}

// EnsureDir creates the cache directory if it does not exist.
func (c *Cache) EnsureDir() error {
	return os.MkdirAll(c.RootDir, 0755)
}

func atomicCopyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	info, err := srcFile.Stat()
	if err != nil {
		return err
	}

	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".deca-cache-*")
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
	if err := tmp.Chmod(info.Mode()); err != nil {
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

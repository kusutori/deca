package github

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var metadataSuffixes = []string{
	".sha256",
	".sha512",
	".sha256sum",
	".sha512sum",
	".sha1",
	".md5",
	".b3",
	".sig",
	".asc",
	".minisig",
	".pem",
	".pub",
	".cert",
	".sbom",
	".spdx",
	".spdx.json",
	".cdx.json",
	".intoto.jsonl",
	".json",
	".txt",
	".yaml",
	".yml",
	".ddeb",
	".src.rpm",
	".zsync",
	".blockmap",
	".torrent",
}

// IsMetadataAsset reports whether an asset filename looks like a checksum, signature,
// SBOM, or other non-installable metadata file.
func IsMetadataAsset(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return true
	}
	for _, suffix := range metadataSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	base := filepath.Base(lower)
	switch base {
	case "checksums", "checksum", "shasums", "sha256sums", "sha512sums", "md5sums", "b3sums":
		return true
	}
	if strings.Contains(base, "checksum") || strings.Contains(base, "shasum") {
		return true
	}
	return false
}

// FindChecksumAssets locates release assets that likely contain checksums for target.
// Direct per-asset checksums (e.g. "<asset>.sha256") are ranked ahead of aggregate manifests
// (e.g. "checksums.txt", "SHA256SUMS").
func FindChecksumAssets(release *ReleaseInfo, target *AssetInfo) []AssetInfo {
	if release == nil || target == nil {
		return nil
	}

	targetLower := strings.ToLower(target.Name)
	targetNoExt := strings.TrimSuffix(targetLower, strings.ToLower(filepath.Ext(targetLower)))

	var direct []AssetInfo
	var manifest []AssetInfo

	for _, a := range release.Assets {
		lower := strings.ToLower(a.Name)
		if lower == targetLower {
			continue
		}
		if strings.HasSuffix(lower, ".sig") || strings.HasSuffix(lower, ".asc") ||
			strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".minisig") ||
			strings.HasSuffix(lower, ".sbom") || strings.HasSuffix(lower, ".json") {
			continue
		}

		if lower == targetLower+".sha256" ||
			lower == targetLower+".sha512" ||
			lower == targetLower+".sha256sum" ||
			lower == targetLower+".sha512sum" ||
			lower == targetNoExt+".sha256" ||
			lower == targetNoExt+".sha512" {
			direct = append(direct, a)
			continue
		}

		if strings.Contains(lower, "sha256") ||
			strings.Contains(lower, "sha512") ||
			strings.Contains(lower, "checksum") ||
			strings.Contains(lower, "shasum") {
			manifest = append(manifest, a)
		}
	}

	return append(direct, manifest...)
}

// FindMatchingAsset finds the highest-scoring release asset matching OS, arch, and optional pattern.
func FindMatchingAsset(release *ReleaseInfo, pattern string, targetOS, targetArch string) (*AssetInfo, error) {
	if release == nil {
		return nil, fmt.Errorf("release is nil")
	}

	pattern = strings.TrimSpace(pattern)
	allowMetadata := pattern != "" && IsMetadataAsset(pattern)

	var candidates []*AssetInfo
	for i := range release.Assets {
		asset := &release.Assets[i]
		if !allowMetadata && IsMetadataAsset(asset.Name) {
			continue
		}
		if !matchesOSArch(asset.Name, targetOS, targetArch) {
			continue
		}
		if pattern != "" && !globMatch(pattern, asset.Name) {
			continue
		}
		candidates = append(candidates, asset)
	}

	// If explicit pattern was given and strict OS/Arch filtered everything out,
	// allow exact/anchored pattern match on non-metadata assets (e.g. universal assets).
	if len(candidates) == 0 && pattern != "" {
		for i := range release.Assets {
			asset := &release.Assets[i]
			if !allowMetadata && IsMetadataAsset(asset.Name) {
				continue
			}
			if globMatch(pattern, asset.Name) {
				candidates = append(candidates, asset)
			}
		}
	}

	if len(candidates) == 0 {
		if pattern == "" {
			return nil, fmt.Errorf("no matching asset found for os=%s arch=%s", targetOS, targetArch)
		}
		return nil, fmt.Errorf("no matching asset found for pattern: %s", pattern)
	}

	if len(candidates) == 1 {
		return candidates[0], nil
	}

	return selectBestAsset(candidates, targetOS), nil
}

// selectBestAsset ranks candidates with an explicit, deterministic scoring system.
func selectBestAsset(candidates []*AssetInfo, targetOS string) *AssetInfo {
	scored := make([]struct {
		asset *AssetInfo
		score int
	}, len(candidates))

	for i, a := range candidates {
		scored[i] = struct {
			asset *AssetInfo
			score int
		}{
			asset: a,
			score: scoreAsset(a.Name, targetOS),
		}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if len(scored[i].asset.Name) != len(scored[j].asset.Name) {
			return len(scored[i].asset.Name) < len(scored[j].asset.Name)
		}
		return scored[i].asset.Name < scored[j].asset.Name
	})

	return scored[0].asset
}

// scoreAsset computes a preference score for a release asset on targetOS.
func scoreAsset(name, targetOS string) int {
	lower := strings.ToLower(name)
	score := 0

	if targetOS == "windows" {
		switch {
		case strings.HasSuffix(lower, ".exe"):
			score += 100
		case strings.HasSuffix(lower, ".zip"):
			score += 90
		case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"),
			strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
			score += 80
		case strings.HasSuffix(lower, ".msi"):
			score += 60
		default:
			score += 40
		}
		// Prefer portable over setup/installer when auto-selecting.
		if strings.Contains(lower, "portable") {
			score += 5
		}
		return score
	}

	// Unix (Linux / macOS / FreeBSD)
	switch {
	case !hasArchiveSuffix(lower):
		// Standalone native binary (highest priority, fixes dead-code bug from v1)
		score += 100
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		score += 85
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		score += 82
	case strings.HasSuffix(lower, ".zip"):
		score += 80
	case strings.HasSuffix(lower, ".deb"):
		score += 60
	case strings.HasSuffix(lower, ".appimage"):
		score += 40
	case strings.HasSuffix(lower, ".rpm"):
		score += 20
	case strings.HasSuffix(lower, ".dmg"), strings.HasSuffix(lower, ".pkg"):
		score += 30
	default:
		score += 10
	}

	if targetOS == "linux" {
		// Slightly prefer portable musl builds over glibc builds when both exist.
		if strings.Contains(lower, "musl") {
			score += 4
		} else if strings.Contains(lower, "gnu") {
			score += 2
		}
		if strings.Contains(lower, "static") {
			score += 2
		}
	}

	// Penalize debug / source / symbols variants.
	if containsAny(lower, "debug", "symbols", "dbgsym", "source", "src") {
		score -= 25
	}

	return score
}

func hasArchiveSuffix(name string) bool {
	archiveSuffixes := []string{
		".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.bz2", ".tar.zst",
		".zip", ".appimage", ".deb", ".rpm", ".msi", ".exe", ".dmg", ".pkg", ".apk",
	}
	for _, suffix := range archiveSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// matchesOSArch checks if an asset filename is compatible with targetOS and targetArch.
func matchesOSArch(name string, targetOS, targetArch string) bool {
	if targetOS == "" && targetArch == "" {
		return true
	}

	nameLower := strings.ToLower(name)

	if targetOS != "" {
		osMatches := false
		switch strings.ToLower(targetOS) {
		case "linux":
			if strings.Contains(nameLower, "linux") {
				osMatches = true
			} else if !containsAny(nameLower, "darwin", "macos", "osx", "apple", "mac-", "windows", "win32", "win64", "freebsd", "openbsd", "netbsd", "dragonfly", "solaris", "illumos", ".exe", ".msi", ".dmg", ".pkg") {
				osMatches = true
			}
		case "darwin", "macos", "osx":
			osMatches = containsAny(nameLower, "darwin", "macos", "apple", "osx") ||
				strings.HasSuffix(nameLower, ".dmg") || strings.HasSuffix(nameLower, ".pkg")
		case "windows":
			osMatches = containsAny(nameLower, "windows", "win64", "win32", "msvc", "mingw") ||
				strings.HasSuffix(nameLower, ".exe") || strings.HasSuffix(nameLower, ".msi")
		case "freebsd":
			osMatches = strings.Contains(nameLower, "freebsd")
		default:
			osMatches = strings.Contains(nameLower, strings.ToLower(targetOS))
		}
		if !osMatches {
			return false
		}
	}

	if targetArch != "" {
		archMatches := false
		switch strings.ToLower(targetArch) {
		case "amd64", "x86_64":
			archMatches = containsAny(nameLower, "x86_64", "amd64", "win64") ||
				(strings.Contains(nameLower, "x64") && !strings.Contains(nameLower, "arm"))
		case "arm64", "aarch64":
			archMatches = containsAny(nameLower, "arm64", "aarch64")
		case "arm", "armv7":
			archMatches = containsAny(nameLower, "armv7", "armhf", "armv6")
		case "386", "i386", "i686":
			archMatches = containsAny(nameLower, "386", "i386", "i686", "x86") && !strings.Contains(nameLower, "x86_64")
		default:
			archMatches = strings.Contains(nameLower, strings.ToLower(targetArch))
		}

		// macOS universal binaries work on both amd64 and arm64.
		if !archMatches && (targetOS == "darwin" || targetOS == "macos") && strings.Contains(nameLower, "universal") {
			archMatches = true
		}

		// Windows .exe/.msi installers often omit architecture in filename.
		if !archMatches && targetOS == "windows" &&
			(strings.HasSuffix(nameLower, ".exe") || strings.HasSuffix(nameLower, ".msi")) &&
			!containsAny(nameLower, "arm64", "aarch64", "x86_64", "amd64", "386", "i386") {
			archMatches = true
		}

		if !archMatches {
			return false
		}
	}

	return true
}

// globMatch performs anchored glob matching (* and ?) against the entire filename,
// preventing patterns like "*.deb" from accidentally matching "foo.deb.sha256".
func globMatch(pattern, name string) bool {
	if pattern == "" {
		return true
	}
	regexPattern := regexp.QuoteMeta(pattern)
	regexPattern = strings.ReplaceAll(regexPattern, `\*`, ".*")
	regexPattern = strings.ReplaceAll(regexPattern, `\?`, ".")
	regexPattern = "^" + regexPattern + "$"

	matched, err := regexp.MatchString(regexPattern, name)
	if err != nil {
		return false
	}
	return matched
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

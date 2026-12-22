package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kusutori/deca/internal/paths"
)

func resolveWindowsInstallMode(assetName, preference string) (string, error) {
	preference = strings.ToLower(strings.TrimSpace(preference))
	if preference == "" {
		preference = "auto"
	}
	assetName = strings.ToLower(assetName)

	switch preference {
	case "auto":
		if strings.HasSuffix(assetName, ".msi") {
			return "msi", nil
		}
		return "portable", nil
	case "portable":
		return preference, nil
	case "msi":
		if !strings.HasSuffix(assetName, ".msi") {
			return "", fmt.Errorf("install_type %q requires an .msi asset", preference)
		}
		return preference, nil
	case "installer":
		if !strings.HasSuffix(assetName, ".exe") {
			return "", fmt.Errorf("install_type %q requires an .exe asset", preference)
		}
		return preference, nil
	default:
		return "", fmt.Errorf("unsupported install_type %q", preference)
	}
}

// WindowsInstallRoot returns the versioned install root used by portable Windows installs.
func WindowsInstallRoot(name, version string) string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(paths.HomeDir(), "AppData", "Local")
	}
	return filepath.Join(base, "deca", "packages", paths.SanitizeSegment(name), paths.SanitizeSegment(version))
}

func copyExtractedFiles(srcRoot, dstRoot string, files []string) error {
	for _, rel := range files {
		cleanRel := filepath.Clean(rel)
		if cleanRel == "." || strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) || filepath.IsAbs(cleanRel) {
			return fmt.Errorf("unsafe archive path: %s", rel)
		}

		src := filepath.Join(srcRoot, cleanRel)
		dst := filepath.Join(dstRoot, cleanRel)
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(src)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			_ = os.Remove(dst)
			if err := os.Symlink(target, dst); err != nil {
				return err
			}
			continue
		}
		if info.IsDir() {
			if err := os.MkdirAll(dst, info.Mode()); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if err := copyFile(src, dst); err != nil {
			return err
		}
	}
	return nil
}

func firstWindowsExecutable(files []string) string {
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(filepath.Base(f)), ".exe") {
			return f
		}
	}
	return ""
}

func exposeWindowsExecutable(targetPath, exposedPath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(exposedPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create bin directory: %w", err)
	}
	if err := os.Remove(exposedPath); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("failed to replace exposed executable: %w", err)
	}
	if err := os.Link(targetPath, exposedPath); err == nil {
		return "hardlink", nil
	}
	if err := atomicCopyFile(targetPath, exposedPath, 0755); err != nil {
		return "", fmt.Errorf("failed to expose executable: %w", err)
	}
	return "copy", nil
}

package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/paths"
)

// BinaryPath returns the installed binary path for a package.
// For system packages it returns an empty string.
func BinaryPath(binDir, name string, installType config.InstallType) string {
	if installType == config.InstallTypeSystem {
		return ""
	}

	path := filepath.Join(paths.Expand(binDir), name)
	if installType == config.InstallTypeBinary && runtime.GOOS == "windows" && !strings.HasSuffix(name, ".exe") {
		path += ".exe"
	}
	return path
}

// BackupFile creates a backup copy next to the target file (preserving symlinks).
func BackupFile(path string) (string, error) {
	backupPath := path + ".deca.bak"
	_ = os.Remove(backupPath)

	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if err := os.Symlink(target, backupPath); err != nil {
			return "", err
		}
		return backupPath, nil
	}

	if err := copyFile(path, backupPath); err != nil {
		return "", err
	}
	return backupPath, nil
}

// RestoreFile restores a backup over the target file (atomically when symlink).
func RestoreFile(backupPath, targetPath string) error {
	if backupPath == "" || targetPath == "" {
		return nil
	}
	info, err := os.Lstat(backupPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(backupPath)
		if err != nil {
			return err
		}
		_, err = exposeBinary(target, targetPath, runtimeGOOS)
		return err
	}
	return atomicCopyFile(backupPath, targetPath, info.Mode())
}

// RemoveBackup deletes a backup file if present.
func RemoveBackup(backupPath string) error {
	if backupPath == "" {
		return nil
	}
	if _, err := os.Lstat(backupPath); err != nil {
		return nil
	}
	return os.Remove(backupPath)
}

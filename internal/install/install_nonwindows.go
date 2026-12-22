//go:build !windows

package install

import (
	"context"
	"fmt"

	"github.com/kusutori/deca/internal/github"
)

func (i *Installer) installWindowsMSI(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, opts InstallOptions) (*InstallResult, error) {
	return nil, fmt.Errorf("windows MSI install is only supported on Windows")
}

func (i *Installer) installWindowsInstaller(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, opts InstallOptions) (*InstallResult, error) {
	return nil, fmt.Errorf("windows interactive installer is only supported on Windows")
}

func (i *Installer) uninstallWindowsMSI(name, productCode string) error {
	return fmt.Errorf("windows MSI uninstall is only supported on Windows")
}

func (i *Installer) uninstallWindowsInstaller(name string) error {
	return fmt.Errorf("windows installer uninstall is only supported on Windows")
}

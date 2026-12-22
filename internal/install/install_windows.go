//go:build windows

package install

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/download"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/ui"
)

func (i *Installer) installWindowsMSI(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, opts InstallOptions) (*InstallResult, error) {
	res, err := i.fetcher().Fetch(ctx, download.FetchOptions{
		Repo:           repoSlug(release),
		Version:        release.TagName,
		Asset:          asset,
		ChecksumAssets: opts.ChecksumAssets,
		Extract:        false,
		ShowProgress:   opts.ShowProgress,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to download: %w", err)
	}
	defer os.RemoveAll(res.TempDir)

	productCode, err := readMSIProductCode(res.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to read MSI product code: %w", err)
	}

	cmd := execCommandFunc("msiexec", "/i", res.Path, "/qn", "/norestart")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to install MSI: %w", err)
	}

	return &InstallResult{
		Name:        name,
		Version:     release.TagName,
		AssetName:   asset.Name,
		SHA256:      res.SHA256,
		InstallType: config.InstallTypeWindowsMSI,
		ProductCode: productCode,
	}, nil
}

func (i *Installer) installWindowsInstaller(ctx context.Context, name string, release *github.ReleaseInfo, asset *github.AssetInfo, opts InstallOptions) (*InstallResult, error) {
	res, err := i.fetcher().Fetch(ctx, download.FetchOptions{
		Repo:           repoSlug(release),
		Version:        release.TagName,
		Asset:          asset,
		ChecksumAssets: opts.ChecksumAssets,
		Extract:        false,
		ShowProgress:   opts.ShowProgress,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to download: %w", err)
	}
	defer os.RemoveAll(res.TempDir)

	cmd := execCommandFunc(res.Path)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("installer exited with error: %w", err)
	}

	return &InstallResult{
		Name:        name,
		Version:     release.TagName,
		AssetName:   asset.Name,
		SHA256:      res.SHA256,
		InstallType: config.InstallTypeWindowsInstaller,
	}, nil
}

func readMSIProductCode(msiPath string) (string, error) {
	script := `$msiPath = $args[0]
$installer = New-Object -ComObject WindowsInstaller.Installer
$database = $installer.GetType().InvokeMember('OpenDatabase', 'InvokeMethod', $null, $installer, @($msiPath, 0))
$view = $database.GetType().InvokeMember('OpenView', 'InvokeMethod', $null, $database, @("SELECT Value FROM Property WHERE Property = 'ProductCode'"))
$view.GetType().InvokeMember('Execute', 'InvokeMethod', $null, $view, $null) | Out-Null
$record = $view.GetType().InvokeMember('Fetch', 'InvokeMethod', $null, $view, $null)
if ($null -eq $record) { exit 2 }
$record.GetType().InvokeMember('StringData', 'GetProperty', $null, $record, 1)`
	output, err := execCommandFunc("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script, msiPath).Output()
	if err != nil {
		return "", err
	}
	productCode := strings.TrimSpace(string(output))
	if productCode == "" {
		return "", fmt.Errorf("MSI product code is empty")
	}
	return productCode, nil
}

func (i *Installer) uninstallWindowsMSI(name, productCode string) error {
	if productCode == "" {
		return fmt.Errorf("cannot uninstall %s: missing MSI product code", name)
	}
	cmd := execCommandFunc("msiexec", "/x", productCode, "/qn", "/norestart")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (i *Installer) uninstallWindowsInstaller(name string) error {
	ui.Info.Printf("%s was installed by an interactive Windows installer. Remove it from Windows Installed Apps if needed.\n", name)
	return nil
}

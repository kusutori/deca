package cmd

import (
	"time"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/github"
	"github.com/kusutori/deca/internal/install"
)

func installedPackageFromResult(name string, pkg *config.Package, installer *install.Installer, release *github.ReleaseInfo, result *install.InstallResult) config.InstalledPackage {
	return config.InstalledPackage{
		Repo:                pkg.Repo,
		Version:             release.TagName,
		AssetName:           result.AssetName,
		SHA256:              result.SHA256,
		SpecHash:            pkg.SpecHash(),
		InstallType:         result.InstallType,
		InstalledAt:         time.Now().UTC(),
		SystemPkgName:       result.SystemPkgName,
		PackageManager:      result.PackageManager,
		VersionedBinaryPath: result.VersionedBinaryPath,
		InstallRoot:         result.InstallRoot,
		ExposedPath:         result.ExposedPath,
		ExposedBins:         result.ExposedBins,
		ProductCode:         result.ProductCode,
		LinkType:            result.LinkType,
	}
}

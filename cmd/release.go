package cmd

import (
	"context"

	"github.com/kusutori/deca/internal/config"
	"github.com/kusutori/deca/internal/engine"
	"github.com/kusutori/deca/internal/github"
)

func releaseForPackage(ctx context.Context, ghClient *github.Client, owner, repo string, pkg *config.Package, forcePrerelease bool) (*github.ReleaseInfo, error) {
	return engine.ResolveRelease(ctx, ghClient, owner, repo, pkg, forcePrerelease)
}

func candidateTags(version string) []string {
	return engine.CandidateTags(version)
}

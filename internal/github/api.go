package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kusutori/deca/internal/config"
	decaerrors "github.com/kusutori/deca/internal/errors"
	"golang.org/x/sync/errgroup"
)

const (
	defaultAPIBaseURL = "https://api.github.com"
	defaultTimeout    = 30 * time.Second
)

// Client interacts with the GitHub REST API (or a compatible mirror/test server).
type Client struct {
	httpClient    *http.Client
	baseURL       string
	token         string
	mirror        *config.Mirror
	downloadProxy string
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithHTTPClient sets a custom http.Client.
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithBaseURL overrides the GitHub API base URL (e.g. for testing or GHE).
func WithBaseURL(baseURL string) ClientOption {
	return func(c *Client) {
		if strings.TrimSpace(baseURL) != "" {
			c.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		}
	}
}

// WithToken overrides the GitHub bearer token.
func WithToken(token string) ClientOption {
	return func(c *Client) {
		c.token = token
	}
}

// WithMirror configures an explicit mirror instead of reading mirrors.toml from disk.
func WithMirror(mirror *config.Mirror) ClientOption {
	return func(c *Client) {
		c.mirror = mirror
	}
}

// WithDownloadProxy configures a generic URL prefix proxy for release asset downloads.
func WithDownloadProxy(proxy string) ClientOption {
	return func(c *Client) {
		c.downloadProxy = strings.TrimSpace(proxy)
	}
}

// NewClient creates a new GitHub API client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: defaultTimeout},
		baseURL:    defaultAPIBaseURL,
		token:      os.Getenv("GITHUB_TOKEN"),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.mirror == nil {
		c.mirror = config.LoadCurrentMirror()
	}
	if c.baseURL == defaultAPIBaseURL && c.mirror != nil && c.mirror.APIURL != "" {
		// Only apply GitHub-compatible API URLs (skip GitLab v4 endpoints).
		if !strings.Contains(c.mirror.APIURL, "/api/v4") {
			c.baseURL = strings.TrimRight(c.mirror.APIURL, "/")
		}
	}
	return c
}

// SetBaseURL updates the client's API base URL (useful for tests).
func (c *Client) SetBaseURL(raw string) {
	c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

// ReleaseInfo contains normalized metadata about a GitHub Release.
type ReleaseInfo struct {
	TagName    string      `json:"tag_name"`
	Assets     []AssetInfo `json:"assets"`
	Repo       string      `json:"repo"`
	Owner      string      `json:"owner"`
	URL        string      `json:"url"`
	Published  string      `json:"published_at"`
	Prerelease bool        `json:"prerelease,omitempty"`
}

// AssetInfo contains normalized metadata about a release asset.
type AssetInfo struct {
	ID          int64  `json:"id,omitempty"`
	Name        string `json:"name"`
	DownloadURL string `json:"browser_download_url"`
	Size        int64  `json:"size"`
	Digest      string `json:"digest,omitempty"` // Native GitHub API digest, e.g. "sha256:..."
}

type apiRelease struct {
	TagName     string     `json:"tag_name"`
	HTMLURL     string     `json:"html_url"`
	PublishedAt string     `json:"published_at"`
	Draft       bool       `json:"draft"`
	Prerelease  bool       `json:"prerelease"`
	Assets      []apiAsset `json:"assets"`
}

type apiAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
}

func (c *Client) doJSON(ctx context.Context, reqURL string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "deca")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0") {
		return resp.Header, decaerrors.NewRateLimitedError()
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		msg := strings.TrimSpace(string(body))
		if msg != "" {
			return resp.Header, fmt.Errorf("GitHub API returned HTTP %d: %s", resp.StatusCode, msg)
		}
		return resp.Header, fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.Header, fmt.Errorf("decode response: %w", err)
	}
	return resp.Header, nil
}

// GetLatestRelease returns the latest stable release for a repository.
func (c *Client) GetLatestRelease(ctx context.Context, owner, repo string) (*ReleaseInfo, error) {
	reqURL := fmt.Sprintf("%s/repos/%s/%s/releases/latest", c.baseURL, url.PathEscape(owner), url.PathEscape(repo))
	var rel apiRelease
	if _, err := c.doJSON(ctx, reqURL, &rel); err != nil {
		return nil, fmt.Errorf("failed to get latest release: %w", err)
	}
	return c.toReleaseInfo(&rel, owner, repo), nil
}

// GetLatestReleaseWithOptions returns the latest release, optionally including pre-releases.
func (c *Client) GetLatestReleaseWithOptions(ctx context.Context, owner, repo string, includePrerelease bool) (*ReleaseInfo, error) {
	if !includePrerelease {
		return c.GetLatestRelease(ctx, owner, repo)
	}

	for page := 1; page <= 10; page++ {
		reqURL := fmt.Sprintf("%s/repos/%s/%s/releases?per_page=30&page=%d",
			c.baseURL, url.PathEscape(owner), url.PathEscape(repo), page)
		var releases []apiRelease
		headers, err := c.doJSON(ctx, reqURL, &releases)
		if err != nil {
			return nil, fmt.Errorf("failed to list releases: %w", err)
		}
		for i := range releases {
			if releases[i].Draft {
				continue
			}
			return c.toReleaseInfo(&releases[i], owner, repo), nil
		}
		if len(releases) == 0 || !hasNextPage(headers.Get("Link")) {
			break
		}
	}

	return nil, fmt.Errorf("no releases found")
}

func hasNextPage(linkHeader string) bool {
	return strings.Contains(linkHeader, `rel="next"`)
}

// GetReleaseByTag returns a specific release by tag name.
func (c *Client) GetReleaseByTag(ctx context.Context, owner, repo, tag string) (*ReleaseInfo, error) {
	reqURL := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s",
		c.baseURL, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(tag))
	var rel apiRelease
	if _, err := c.doJSON(ctx, reqURL, &rel); err != nil {
		return nil, fmt.Errorf("failed to get release %s: %w", tag, err)
	}
	return c.toReleaseInfo(&rel, owner, repo), nil
}

// GetAssetDigest fetches the SHA256 digest for a specific asset ID from GitHub API.
// Usually unnecessary because GetLatestRelease / GetReleaseByTag already decode asset.digest.
func (c *Client) GetAssetDigest(ctx context.Context, owner, repo string, assetID int64) string {
	reqURL := fmt.Sprintf("%s/repos/%s/%s/releases/assets/%d",
		c.baseURL, url.PathEscape(owner), url.PathEscape(repo), assetID)
	var result struct {
		Digest string `json:"digest"`
	}
	if _, err := c.doJSON(ctx, reqURL, &result); err != nil {
		return ""
	}
	return result.Digest
}

func (c *Client) toReleaseInfo(release *apiRelease, owner, repo string) *ReleaseInfo {
	assets := make([]AssetInfo, len(release.Assets))
	for i, asset := range release.Assets {
		dlURL := c.rewriteDownloadURL(asset.BrowserDownloadURL, owner, repo, release.TagName)
		assets[i] = AssetInfo{
			ID:          asset.ID,
			Name:        asset.Name,
			DownloadURL: dlURL,
			Size:        asset.Size,
			Digest:      asset.Digest,
		}
	}

	return &ReleaseInfo{
		TagName:    release.TagName,
		Assets:     assets,
		Repo:       repo,
		Owner:      owner,
		URL:        release.HTMLURL,
		Published:  release.PublishedAt,
		Prerelease: release.Prerelease,
	}
}

func (c *Client) rewriteDownloadURL(originalURL, owner, repo, tag string) string {
	if c.downloadProxy != "" {
		return config.ApplyDownloadProxy(c.downloadProxy, originalURL)
	}
	if c.mirror != nil {
		return c.mirror.TransformURL(originalURL, owner, repo, tag)
	}
	return originalURL
}

// TransformDownloadURL transforms a download URL using the currently configured mirror.
func TransformDownloadURL(originalURL, owner, repo, tag string) string {
	mirror := config.LoadCurrentMirror()
	return mirror.TransformURL(originalURL, owner, repo, tag)
}

// GetAssetDownloadURL returns the download URL for an asset, potentially transformed for mirror.
func GetAssetDownloadURL(assetName, owner, repo, tag string) string {
	originalURL := fmt.Sprintf("https://github.com/%s/%s/releases/download/%s/%s", owner, repo, tag, assetName)
	return TransformDownloadURL(originalURL, owner, repo, tag)
}

// ParseRepo parses an owner/repo string.
func ParseRepo(repo string) (owner, name string, err error) {
	parts := strings.SplitN(strings.TrimSpace(repo), "/", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("invalid repo format: %s (expected owner/repo)", repo)
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), nil
}

// FetchMultipleReleases fetches releases for multiple repos in parallel with bounded concurrency.
func (c *Client) FetchMultipleReleases(ctx context.Context, repos []struct{ Owner, Repo string }) ([]*ReleaseInfo, []error) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	var mu sync.Mutex
	results := make([]*ReleaseInfo, len(repos))
	var errs []error

	for i, r := range repos {
		i, r := i, r
		g.Go(func() error {
			release, err := c.GetLatestReleaseWithOptions(ctx, r.Owner, r.Repo, false)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", r.Owner, r.Repo, err))
				return nil
			}
			results[i] = release
			return nil
		})
	}

	_ = g.Wait()
	return results, errs
}

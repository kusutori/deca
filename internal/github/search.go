package github

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// RepositoryResult represents a repository search result.
type RepositoryResult struct {
	FullName  string `json:"full_name"`
	Name      string `json:"name"`
	Desc      string `json:"description"`
	Stars     int    `json:"stars"`
	UpdatedAt string `json:"updated_at"`
}

// SearchRepositories searches GitHub repositories matching query.
func (c *Client) SearchRepositories(ctx context.Context, query string) ([]RepositoryResult, error) {
	reqURL := fmt.Sprintf("%s/search/repositories?q=%s&per_page=10", c.baseURL, url.QueryEscape(query))

	var resp struct {
		Items []struct {
			FullName        string `json:"full_name"`
			Name            string `json:"name"`
			Description     string `json:"description"`
			StargazersCount int    `json:"stargazers_count"`
			UpdatedAt       string `json:"updated_at"`
		} `json:"items"`
	}

	if _, err := c.doJSON(ctx, reqURL, &resp); err != nil {
		return nil, fmt.Errorf("search failed: %w", err)
	}

	repos := make([]RepositoryResult, 0, len(resp.Items))
	for _, r := range resp.Items {
		updated := r.UpdatedAt
		if parsed, err := time.Parse(time.RFC3339, r.UpdatedAt); err == nil {
			updated = parsed.Format("2006-01-02")
		}
		repos = append(repos, RepositoryResult{
			FullName:  r.FullName,
			Name:      r.Name,
			Desc:      r.Description,
			Stars:     r.StargazersCount,
			UpdatedAt: updated,
		})
	}

	return repos, nil
}

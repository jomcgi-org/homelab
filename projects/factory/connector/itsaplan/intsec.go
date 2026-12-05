package itsaplan

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// Me is the user ID of the coordinator key's identity. The INTSEC audit job
// (HOME-235) trusts only issues and comments that this user wrote.
func (c *Client) Me(ctx context.Context) (string, error) {
	var out struct {
		Authenticated bool `json:"authenticated"`
		User          *struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := c.do(ctx, c.Coordinator, http.MethodGet, "/me", nil, &out); err != nil {
		return "", err
	}
	if !out.Authenticated || out.User == nil || out.User.ID == "" {
		return "", errors.New("itsaplan: the key identifies no user")
	}
	return out.User.ID, nil
}

// ArchivedIssues reads the project's archived issues, which the board omits.
func (c *Client) ArchivedIssues(ctx context.Context, key string) ([]Issue, error) {
	var out []Issue
	err := c.do(ctx, c.Coordinator, http.MethodGet, "/projects/"+url.PathEscape(key)+"/issues/archived", nil, &out)
	return out, err
}

// FindComment reads an issue's comments newest first, a page at a time, and
// returns the first that matches. It reads at most ten pages of 100; past
// that it fails, so a caller never mistakes a hidden comment for none.
func (c *Client) FindComment(ctx context.Context, issueID int64, matches func(FeedItem) bool) (*FeedItem, error) {
	return c.FindCommentPaged(ctx, issueID, nil, matches)
}

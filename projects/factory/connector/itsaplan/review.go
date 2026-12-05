package itsaplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

func (c *Client) GetIssueByNumber(ctx context.Context, project string, number int64) (*Issue, error) {
	var out Issue
	path := "/projects/" + url.PathEscape(project) + "/issues/" + strconv.FormatInt(number, 10)
	if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.Identifier != project+"-"+strconv.FormatInt(number, 10) {
		return nil, errors.New("itsaplan: invalid or moved issue")
	}
	return &out, nil
}

// FindIssue resolves a decision link without fetching another issue body. The
// v1.10.0 search ranks an exact identifier first; still require an exact match.
func (c *Client) FindIssue(ctx context.Context, identifier string) (*Issue, error) {
	var out []Issue
	q := url.Values{"q": {identifier}, "limit": {"1"}, "perProjectLimit": {"1"}}
	if err := c.do(ctx, c.Coordinator, http.MethodGet, "/issues/search?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if len(out) != 1 || out[0].Identifier != identifier || out[0].ID <= 0 {
		return nil, ErrNotFound
	}
	// Search returns metadata only, never a second issue description.
	out[0].Description = ""
	return &out[0], nil
}

type FeedItem struct {
	ID          int64           `json:"id"`
	IssueID     int64           `json:"issueId"`
	Kind        string          `json:"kind"`
	Action      string          `json:"action"`
	ActorUserID string          `json:"actorUserId"`
	Body        string          `json:"body"`
	EditedAt    json.RawMessage `json:"editedAt"`
	// CreatedAt is an RFC 3339 time from the API.
	CreatedAt string `json:"createdAt"`
	Payload   struct {
		From *struct {
			ID json.RawMessage `json:"id"`
		} `json:"from"`
		To *feedSide `json:"to"`
		// Set on "created" only: the text the issue was filed with
		// (croffasia/itsaplan#979). Older creation events carry neither.
		Title       *feedSide `json:"title"`
		Description *feedSide `json:"description"`
	} `json:"payload"`
}

type feedSide struct {
	Value *string `json:"value"`
}

// textSide reports whether the entry set field, and the value it set. A
// "created" entry sets both fields; a nil side gives no value.
func (f *FeedItem) textSide(field string) (*feedSide, bool) {
	switch {
	case f.Action == field:
		return f.Payload.To, true
	case f.Action == "created" && field == "title":
		return f.Payload.Title, true
	case f.Action == "created" && field == "description":
		return f.Payload.Description, true
	}
	return nil, false
}

// OriginalComment requires the API's explicit null stamp. An edited comment
// retains its original author, and the API supplies no authenticated editor.
func (f *FeedItem) OriginalComment() bool {
	return string(f.EditedAt) == "null"
}

// IssueTextAuthors authenticates current text against immutable change-log
// snapshots, never against the issue's creator alone. The creation event's
// snapshot attributes a never-edited field to the creator; a creation event
// without one grants no authority. Read newest first so an older trusted value
// cannot mask a later untrusted edit of the same field.
// invariant: HOME-538-1
func (c *Client) IssueTextAuthors(ctx context.Context, issue *Issue, beforePage func(int) error) ([]string, error) {
	q := url.Values{"filter": {"history"}, "order": {"desc"}, "limit": {"100"}}
	fields := []string{"title", "description"}
	want := map[string]string{"title": issue.Title, "description": issue.Description}
	seen := map[string]bool{}
	authors := map[string]string{}
	for page := range 10 {
		if beforePage != nil {
			if err := beforePage(page); err != nil {
				return nil, err
			}
		}
		var out feedPage
		path := "/issues/" + strconv.FormatInt(issue.ID, 10) + "/feed?" + q.Encode()
		if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		for _, item := range out.Items {
			if item.Kind != "activity" || item.IssueID != issue.ID {
				continue
			}
			for _, field := range fields {
				side, sets := item.textSide(field)
				if !sets || seen[field] {
					continue
				}
				seen[field] = true
				if side != nil && side.Value != nil && *side.Value == want[field] {
					authors[field] = item.ActorUserID
				}
			}
		}
		if len(seen) == 2 || out.NextCursor == nil {
			return []string{authors["title"], authors["description"]}, nil
		}
		cursor, err := json.Marshal(out.NextCursor)
		if err != nil {
			return nil, err
		}
		q.Set("cursor", string(cursor))
	}
	// The bounded history does not establish the remaining fields' provenance.
	return []string{authors["title"], authors["description"]}, nil
}

// HistorySince returns the newest activity ID and searches newer entries for a match.
// A nil predicate reads only the watermark for a new hold.
func (c *Client) HistorySince(ctx context.Context, issueID, after int64, match func(FeedItem) bool) (int64, bool, error) {
	q := url.Values{"filter": {"history"}, "order": {"desc"}, "limit": {"100"}}
	var newest int64
	for {
		var page feedPage
		if err := c.do(ctx, c.Coordinator, http.MethodGet, "/issues/"+strconv.FormatInt(issueID, 10)+"/feed?"+q.Encode(), nil, &page); err != nil {
			return 0, false, err
		}
		for _, f := range page.Items {
			if f.Kind != "activity" || f.IssueID != issueID {
				continue
			}
			newest = max(newest, f.ID)
			if f.ID <= after || match == nil {
				return newest, false, nil
			}
			if match(f) {
				return newest, true, nil
			}
		}
		if page.NextCursor == nil {
			return newest, false, nil
		}
		cursor, err := json.Marshal(page.NextCursor)
		if err != nil {
			return 0, false, err
		}
		q.Set("cursor", string(cursor))
	}
}

type feedCursor struct {
	TS string `json:"ts"`
	ID int64  `json:"id"`
}

type feedPage struct {
	Items      []FeedItem  `json:"items"`
	NextCursor *feedCursor `json:"nextCursor"`
}

// IssueAuthor reads the creation event. Issues themselves have no author field
// in v1.10.0. A missing creation event grants no authority.
func (c *Client) IssueAuthor(ctx context.Context, id int64) (string, error) {
	var out feedPage
	path := "/issues/" + strconv.FormatInt(id, 10) + "/feed?filter=history&order=asc&limit=1"
	if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	if len(out.Items) != 1 || out.Items[0].IssueID != id || out.Items[0].Kind != "activity" || out.Items[0].Action != "created" {
		return "", errors.New("itsaplan: no creation event")
	}
	return out.Items[0].ActorUserID, nil
}

// LinkedComment reads at most ten feed pages. v1.10.0 has no GET /comments/:id;
// comments (including replies) can only be read through their issue's feed.
// Missing comments and exhaustion both return no evidence.
func (c *Client) LinkedComment(ctx context.Context, issueID, commentID int64) (*FeedItem, error) {
	item, err := c.FindCommentPaged(ctx, issueID, nil, func(item FeedItem) bool { return item.ID == commentID })
	if item == nil && err == nil {
		return nil, ErrNotFound
	}
	return item, err
}

func (c *Client) HasComment(ctx context.Context, issueID int64, body string, beforePage func(int) error) (bool, error) {
	item, err := c.FindCommentPaged(ctx, issueID, beforePage, func(item FeedItem) bool { return item.Body == body })
	return item != nil, err
}

func (c *Client) FindCommentPaged(ctx context.Context, issueID int64, beforePage func(int) error, matches func(FeedItem) bool) (*FeedItem, error) {
	return c.findFeedItem(ctx, issueID, "comments", beforePage, func(item FeedItem) bool {
		return item.Kind == "comment" && matches(item)
	})
}

// FindFeedItemPaged reads comments and activity together, newest first.
func (c *Client) FindFeedItemPaged(ctx context.Context, issueID int64, beforePage func(int) error, matches func(FeedItem) bool) (*FeedItem, error) {
	return c.findFeedItem(ctx, issueID, "", beforePage, matches)
}

// ErrFeedBound means another page exists after the lookup budget is spent.
var ErrFeedBound = errors.New("itsaplan: comment lookup exceeded feed bound")

func (c *Client) findFeedItem(ctx context.Context, issueID int64, filter string, beforePage func(int) error, matches func(FeedItem) bool) (*FeedItem, error) {
	q := url.Values{"order": {"desc"}, "limit": {"100"}}
	if filter != "" {
		q.Set("filter", filter)
	}
	for page := range 10 {
		if beforePage != nil {
			if err := beforePage(page); err != nil {
				return nil, err
			}
		}
		var out feedPage
		path := "/issues/" + strconv.FormatInt(issueID, 10) + "/feed?" + q.Encode()
		if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		for _, item := range out.Items {
			if item.IssueID == issueID && matches(item) {
				return &item, nil
			}
		}
		if out.NextCursor == nil {
			return nil, nil
		}
		// Cursor timestamps come from the API, never from the PR.
		cursor, err := json.Marshal(out.NextCursor)
		if err != nil {
			return nil, err
		}
		q.Set("cursor", string(cursor))
	}
	return nil, ErrFeedBound
}

// GoalReplyMarker binds a ticket comment to one repository, PR and commit.
func GoalReplyMarker(repo string, pr int, head string) string {
	return fmt.Sprintf("<!-- factory-goal-reply v1 %s#%d@%s ", repo, pr, head)
}

// GoalReplyReviewed binds the service's acknowledgement to the reply revision.
func GoalReplyReviewed(revision int64) string {
	return fmt.Sprintf("<!-- factory-review:ticket-reply-reviewed %d -->", revision)
}

// RecentComments reads the newest comments from the issue's API feed.
func (c *Client) RecentComments(ctx context.Context, issueID int64) ([]FeedItem, error) {
	var out feedPage
	path := "/issues/" + strconv.FormatInt(issueID, 10) + "/feed?filter=comments&order=desc&limit=100"
	if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

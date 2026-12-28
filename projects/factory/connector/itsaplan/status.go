package itsaplan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
	goldhtml "github.com/yuin/goldmark/v2/renderer/html"
	"golang.org/x/net/html"
)

// IssueSummary deliberately cannot hold an issue body or its activity.
type IssueSummary struct {
	HandoffID      int64    `json:"handoffId,omitempty"`
	ChoiceRevision string   `json:"choiceRevision,omitempty"`
	Choices        []string `json:"choices,omitempty"`
	ID             int64    `json:"id"`
	Identifier     string   `json:"identifier"`
	Title          string   `json:"title"`
	Priority       *string  `json:"priority"`
	CreatedAt      string   `json:"createdAt"`
	ColumnID       int64    `json:"columnId"`
	AssigneeUserID *string  `json:"assigneeUserId"`
	DelegateUserID *string  `json:"delegateUserId"`
	Archived       bool     `json:"archived"`
}

// NeedsYouCache caches parsed choices and delegation handoffs keyed by issue
// updatedAt so periodic status refreshes avoid N+1 detail reads.
type NeedsYouCache struct {
	mu      sync.Mutex
	entries map[string]map[int64]cachedNeedsYou
}

type cachedNeedsYou struct {
	updatedAt       string
	identifier      string
	choices         []string
	choiceRevision  string
	handoffResolved bool
	handoffEventID  int64
	handoffFromID   string
}

// ErrNotMember means the bound project has no member with the task owner's
// username. The status snapshot then marks only Needs you unavailable.
var ErrNotMember = errors.New("itsaplan: task owner is not a project member")

// NeedsYou reads the bound project's scaffold and at most 500 assigned issues
// as the coordinator. v1.10.0 has no null-delegate or active-state list filter,
// so those predicates are checked locally (excluding backlog, completed, and
// canceled columns). A full page fails rather than presenting an incomplete
// count as all of Joe's tasks. Parsed choices and delegation handoffs are
// cached per issue by updatedAt when NeedsYouCache is set.
// The pinned upstream routes and schemas are linked in factory/ARCHITECTURE.md,
// "Factory front page". Resolve the member each time instead of pinning a user ID.
func (c *Client) NeedsYou(ctx, feedCtx context.Context, project, username string) ([]IssueSummary, error) {
	scaffold, err := c.GetProject(ctx, project)
	if err != nil {
		return nil, err
	}
	userID := scaffold.memberID(username)
	if userID == "" {
		return nil, ErrNotMember
	}
	path := "/projects/" + url.PathEscape(project)
	q := url.Values{"assigneeUserId": {userID}, "limit": {"500"}, "includeArchived": {"false"}}
	var issues []struct {
		IssueSummary
		UpdatedAt string `json:"updatedAt"`
	}
	if err := c.do(ctx, c.Coordinator, http.MethodGet, path+"/issues?"+q.Encode(), nil, &issues); err != nil {
		return nil, err
	}
	if len(issues) >= 500 {
		return nil, fmt.Errorf("itsaplan: assigned issue listing reached its limit")
	}
	out := make([]IssueSummary, 0, len(issues))
	seen := make(map[int64]struct{}, len(issues))
	for _, entry := range issues {
		issue := entry.IssueSummary
		if issue.AssigneeUserID == nil || *issue.AssigneeUserID != userID || issue.DelegateUserID != nil || issue.Archived || !scaffold.activeColumn(issue.ColumnID) {
			continue
		}
		issue.HandoffID = 0
		cached, hit := c.NeedsYouCache.lookup(project, issue.ID, entry.UpdatedAt, issue.Identifier)
		if hit {
			issue.Choices = slices.Clone(cached.choices)
			issue.ChoiceRevision = cached.choiceRevision
		} else {
			detail, err := c.GetIssue(ctx, issue.ID)
			if err != nil {
				return nil, err
			}
			if detail.AssigneeUserID != userID || detail.DelegateUserID != nil || detail.ArchivedAt != nil || !scaffold.activeColumn(detail.ColumnID) || detail.Identifier != issue.Identifier {
				c.NeedsYouCache.delete(project, issue.ID)
				continue
			}
			issue.Choices = parseChoices(detail.Description)
			issue.ChoiceRevision = choiceRevision(issue.Choices)
			cached = cachedNeedsYou{
				updatedAt:       entry.UpdatedAt,
				identifier:      issue.Identifier,
				choices:         slices.Clone(issue.Choices),
				choiceRevision:  issue.ChoiceRevision,
				handoffResolved: len(issue.Choices) == 0,
			}
			if entry.UpdatedAt != "" {
				c.NeedsYouCache.store(project, issue.ID, cached)
			}
		}
		if len(issue.Choices) > 0 {
			if cached.handoffResolved {
				if cached.handoffEventID != 0 && scaffold.hasAgent(cached.handoffFromID) {
					issue.HandoffID = cached.handoffEventID
				}
			} else if feedCtx.Err() == nil {
				event, err := c.findFeedItem(feedCtx, issue.ID, "", nil, func(item FeedItem) bool {
					return item.Kind == "activity" && item.Action == "delegate"
				})
				if err == nil {
					var fromID string
					if event != nil {
						fromID = delegateFromID(*event)
						if scaffold.hasAgent(fromID) {
							issue.HandoffID = event.ID
						}
					}
					if entry.UpdatedAt != "" {
						cached.handoffResolved = true
						if event != nil {
							cached.handoffEventID = event.ID
							cached.handoffFromID = fromID
						}
						c.NeedsYouCache.store(project, issue.ID, cached)
					}
				}
			}
		}
		seen[issue.ID] = struct{}{}
		out = append(out, issue)
	}
	c.NeedsYouCache.prune(project, seen)
	return out, nil
}

func (c *NeedsYouCache) lookup(project string, id int64, updatedAt, identifier string) (cachedNeedsYou, bool) {
	if c == nil || updatedAt == "" {
		return cachedNeedsYou{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[project][id]
	if !ok || entry.updatedAt != updatedAt || entry.identifier != identifier {
		return cachedNeedsYou{}, false
	}
	return entry, true
}

func (c *NeedsYouCache) store(project string, id int64, entry cachedNeedsYou) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]map[int64]cachedNeedsYou{}
	}
	if c.entries[project] == nil {
		c.entries[project] = map[int64]cachedNeedsYou{}
	}
	c.entries[project][id] = entry
}

func (c *NeedsYouCache) delete(project string, id int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries[project], id)
}

func (c *NeedsYouCache) prune(project string, seen map[int64]struct{}) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	proj := c.entries[project]
	for id := range proj {
		if _, ok := seen[id]; !ok {
			delete(proj, id)
		}
	}
}

// GetIssueSummary reads only the fields used by the factory front page.
func (c *Client) GetIssueSummary(ctx context.Context, id int64) (*IssueSummary, error) {
	var out IssueSummary
	if err := c.do(ctx, c.Coordinator, http.MethodGet, "/issues/"+strconv.FormatInt(id, 10), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RecentIssueTitles reads one page of recently updated titles. Callers can
// look up individual issues outside the page by ID.
func (c *Client) RecentIssueTitles(ctx context.Context, project string) (map[int64]string, error) {
	q := url.Values{"limit": {"500"}, "includeArchived": {"true"}}
	path := "/projects/" + url.PathEscape(project) + "/issues?" + q.Encode()
	var issues []struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	if err := c.do(ctx, c.Coordinator, http.MethodGet, path, nil, &issues); err != nil {
		return nil, err
	}
	titles := make(map[int64]string, len(issues))
	for _, issue := range issues {
		titles[issue.ID] = issue.Title
	}
	return titles, nil
}

func (p *Project) memberID(username string) string {
	for _, member := range p.Assignees {
		if member.Kind == "member" && member.Username == username {
			return member.UserID
		}
	}
	return ""
}

func (p *Project) activeColumn(id int64) bool {
	for _, col := range p.Columns {
		if col.ID == id {
			return col.StateType == "unstarted" || col.StateType == "started"
		}
	}
	return false
}

// The digest binds the decision to every displayed label and its position.
func choiceRevision(choices []string) string {
	if len(choices) == 0 {
		return ""
	}
	data, _ := json.Marshal(choices)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

var (
	choiceParser   = parser.New()
	choiceRenderer = goldhtml.New()
)

func parseChoices(description string) []string {
	source := []byte(description)
	doc := choiceParser.Parse(source)
	var list *ast.List
	found, active := false, false
	for block := doc.FirstChild(); block != nil; block = block.NextSibling() {
		if heading, ok := block.(*ast.Heading); ok {
			active = heading.Level == 2 && len(heading.Source()) == 1 && choiceText(heading, source) == "Choices"
			if active && found {
				return nil
			}
			found = found || active
			continue
		}
		if active {
			if list != nil {
				return nil
			}
			list, _ = block.(*ast.List)
			if list == nil || !list.IsOrdered() {
				return nil
			}
		}
	}
	if list == nil || list.ChildCount() < 2 || list.ChildCount() > 4 {
		return nil
	}
	var choices []string
	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		block, ok := item.FirstChild().(*ast.Paragraph)
		if item.ChildCount() != 1 || !ok || len(block.Source()) != 1 {
			return nil
		}
		line := block.Source()[0]
		start := bytes.LastIndexByte(source[:line.Start], '\n') + 1
		if !bytes.HasPrefix(source[start:line.Start], []byte(strconv.Itoa(len(choices)+1)+". ")) {
			return nil
		}
		label, recommended := strings.CutSuffix(strings.TrimSpace(line.Str(source)), "(Recommended)")
		label = strings.TrimSpace(label)
		if recommended != (len(choices) == 0) || !hasChoiceText(block, source, recommended) || strings.Contains(label, "(Recommended)") {
			return nil
		}
		choices = append(choices, label)
	}
	return choices
}

// Inspect the rendered text while keeping the original Markdown for submissions.
func choiceText(block ast.Node, source []byte) string {
	var rawHTML bool
	_ = ast.Walk(block, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if n.Kind() == ast.KindRawHTML {
			rawHTML = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	if rawHTML {
		return ""
	}
	var rendered bytes.Buffer
	if err := choiceRenderer.Render(&rendered, source, block); err != nil {
		return ""
	}
	var visible strings.Builder
	tokens := html.NewTokenizer(&rendered)
	for token := tokens.Next(); token != html.ErrorToken; token = tokens.Next() {
		if token == html.TextToken {
			visible.Write(tokens.Text())
		}
	}
	return strings.TrimSpace(visible.String())
}

func hasChoiceText(block ast.Node, source []byte, recommended bool) bool {
	label := choiceText(block, source)
	if recommended {
		label = strings.TrimSpace(strings.TrimSuffix(label, "(Recommended)"))
	}
	return label != "" && !strings.Contains(label, "(Recommended)")
}

// invariant: HOME-72-1
package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const opReview = "review_comments"

// MaxReviewComments bounds one publish. GitHub gets one write for each
// comment, so this also bounds the time of a request.
const MaxReviewComments = 25

const (
	maxFindingID  = 512
	maxReviewPath = 4096
)

// maxReviewRequest bounds the request: each body and its other text, escaped.
const maxReviewRequest = MaxReviewComments*(jsonExpansion*(MaxCommentBody+maxFindingID+maxReviewPath)+1024) + 4096

// The results of one comment.
const (
	reviewCreated   = "created"
	reviewUpdated   = "updated"
	reviewUnchanged = "unchanged"
	// reviewRejected: GitHub answered 422, as it does for a line outside the
	// diff. The caller puts the finding in its summary comment.
	reviewRejected = "rejected"
)

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type reviewRequest struct {
	Repository string          `json:"repository"`
	Number     int             `json:"number"`
	CommitID   string          `json:"commit_id"`
	Comments   []reviewComment `json:"comments"`
}

type reviewComment struct {
	FindingID string `json:"finding_id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line"`
	StartSide string `json:"start_side"`
	Body      string `json:"body"`
}

// reviewResult is the answer for one comment, in the order of the request.
type reviewResult struct {
	FindingID string `json:"finding_id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	Status    string `json:"status"`
	ID        int64  `json:"id,omitempty"`
	URL       string `json:"url,omitempty"`
}

// reviewPlace identifies a comment on one head.
type reviewPlace struct {
	key, path, side string
	line            int
}

// ghReviewComment has the original position: GitHub moves or clears the
// current one when the head changes.
type ghReviewComment struct {
	ghComment
	Path             string `json:"path"`
	Side             string `json:"side"`
	OriginalLine     int    `json:"original_line"`
	OriginalCommitID string `json:"original_commit_id"`
	InReplyToID      int64  `json:"in_reply_to_id"`
}

// findingKey is a digest, so no text of a finding ID can end the marker. The
// marker is the one that inline reads, which can thus resolve these threads.
func findingKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func (c reviewComment) place() reviewPlace {
	return reviewPlace{key: findingKey(c.FindingID), path: c.Path, side: c.Side, line: c.Line}
}

func (c reviewComment) markedBody() string {
	return inlinePrefix + findingKey(c.FindingID) + " -->\n" + c.Body
}

func validSide(s string) bool { return s == "LEFT" || s == "RIGHT" }

func (c reviewComment) valid() bool {
	if strings.TrimSpace(c.FindingID) == "" || len(c.FindingID) > maxFindingID ||
		c.Path == "" || len(c.Path) > maxReviewPath || strings.ContainsFunc(c.Path, unicode.IsControl) ||
		c.Line < 1 || !validSide(c.Side) ||
		strings.TrimSpace(c.Body) == "" || !validBody(c.markedBody()) {
		return false
	}
	if c.StartLine == 0 {
		return c.StartSide == ""
	}
	// Lines of different sides have no common order.
	return c.StartLine > 0 && (c.StartSide == "" || validSide(c.StartSide)) &&
		(c.StartSide != "" && c.StartSide != c.Side || c.StartLine <= c.Line)
}

func (in reviewRequest) valid() bool {
	if in.Number <= 0 || !commitSHA.MatchString(in.CommitID) || len(in.Comments) == 0 || len(in.Comments) > MaxReviewComments {
		return false
	}
	seen := map[reviewPlace]bool{}
	for _, c := range in.Comments {
		if !c.valid() || seen[c.place()] {
			return false
		}
		seen[c.place()] = true
	}
	return true
}

// PublishReviewComments serves POST {repository, number, commit_id,
// comments}: comments on lines of the diff of the PR's current head.
//
// It sends one POST /pulls/{n}/comments for each comment. POST
// /pulls/{n}/reviews takes them in one call, but it refuses all of them when
// one line is outside the diff, and it does not give a usable name for the
// bad one. The single call also has no event field, so it cannot approve.
//
// A publish is idempotent on one head: a comment that Author already wrote
// for the same finding, path, line and side stays, and gets the new body when
// that differs. Comments on earlier heads are not changed.
//
// A 422 rejects one comment and the others continue. Each other error ends
// the publish with an error status. The caller sends the same request again,
// and the comments that GitHub has are then unchanged.
func (p *CommentProxy) PublishReviewComments(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var in reviewRequest
	if !p.decode(w, r, opReview, &in) {
		return
	}
	if !in.valid() {
		p.fail(w, opReview, in.Repository, http.StatusBadRequest, "bad_request", nil)
		return
	}
	// The lock of inline: two publishes must not both find a comment absent.
	defer p.lockInline(inlinePR{strings.ToLower(in.Repository), in.Number})()
	results, err := p.publishReview(r.Context(), in)
	if err != nil {
		p.failCall(w, opReview, in.Repository, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commit_id": in.CommitID, "comments": results})
}

func (p *CommentProxy) publishReview(ctx context.Context, in reviewRequest) ([]reviewResult, error) {
	pull := "/pulls/" + strconv.Itoa(in.Number)
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := p.call(ctx, in.Repository, http.MethodGet, pull, nil, &pr); err != nil {
		if errors.Is(err, errGitHubNotFound) {
			err = errNotAPR
		}
		return nil, err
	}
	if pr.Head.SHA != in.CommitID {
		return nil, errHeadChanged
	}
	existing, err := p.reviewCommentsOn(ctx, in, pull)
	if err != nil {
		return nil, err
	}
	results := make([]reviewResult, 0, len(in.Comments))
	counts := map[string]int{}
	for _, c := range in.Comments {
		status, out, err := p.publishOne(ctx, in, pull, c, existing[c.place()])
		if err != nil {
			return nil, err
		}
		counts[status]++
		results = append(results, reviewResult{
			FindingID: c.FindingID, Path: c.Path, Line: c.Line, Side: c.Side,
			Status: status, ID: out.ID, URL: out.HTMLURL,
		})
	}
	p.logger().InfoContext(ctx, "reviewer line comments published", "repository", in.Repository, "pr", in.Number,
		reviewCreated, counts[reviewCreated], reviewUpdated, counts[reviewUpdated],
		reviewUnchanged, counts[reviewUnchanged], reviewRejected, counts[reviewRejected])
	return results, nil
}

func (p *CommentProxy) publishOne(ctx context.Context, in reviewRequest, pull string, c reviewComment, have *ghComment) (string, ghComment, error) {
	body := c.markedBody()
	var out ghComment
	if have != nil {
		if sameBody(have.Body, body) {
			return reviewUnchanged, *have, nil
		}
		err := p.call(ctx, in.Repository, http.MethodPatch, "/pulls/comments/"+strconv.FormatInt(have.ID, 10), map[string]string{"body": body}, &out)
		return reviewUpdated, out, err
	}
	payload := map[string]any{"commit_id": in.CommitID, "path": c.Path, "line": c.Line, "side": c.Side, "body": body}
	startSide := c.StartSide
	if startSide == "" {
		startSide = c.Side
	}
	// GitHub refuses a range of one line.
	if c.StartLine > 0 && (c.StartLine != c.Line || startSide != c.Side) {
		payload["start_line"], payload["start_side"] = c.StartLine, startSide
	}
	err := p.call(ctx, in.Repository, http.MethodPost, pull+"/comments", payload, &out)
	if refused := (unprocessable{}); errors.As(err, &refused) {
		return reviewRejected, ghComment{}, nil
	}
	return reviewCreated, out, err
}

// sameBody ignores the changes that GitHub can make to stored text.
func sameBody(a, b string) bool {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return norm(a) == norm(b)
}

// reviewCommentsOn finds the comments of the request that Author already
// wrote on the head. A listing that does not end within FindPages is an
// error, because a comment that it misses would be posted twice.
func (p *CommentProxy) reviewCommentsOn(ctx context.Context, in reviewRequest, pull string) (map[reviewPlace]*ghComment, error) {
	wanted := map[reviewPlace]bool{}
	for _, c := range in.Comments {
		wanted[c.place()] = true
	}
	found := map[reviewPlace]*ghComment{}
	for page := 1; page <= FindPages; page++ {
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		next, err := eachOnPage(ctx, p, in.Repository, pull+"/comments?"+q.Encode(), func(c ghReviewComment) {
			marker, _, _ := strings.Cut(c.Body, "\n")
			key, ok := strings.CutPrefix(strings.TrimSuffix(marker, "\r"), inlinePrefix)
			if !ok || c.InReplyToID != 0 || c.OriginalCommitID != in.CommitID || !strings.EqualFold(c.User.Login, p.Author) {
				return
			}
			at := reviewPlace{key: strings.TrimSuffix(key, " -->"), path: c.Path, side: c.Side, line: c.OriginalLine}
			if wanted[at] && found[at] == nil {
				found[at] = &c.ghComment
			}
		})
		if err != nil {
			return nil, err
		}
		if !next {
			return found, nil
		}
	}
	return nil, errors.New("incomplete review comment listing")
}

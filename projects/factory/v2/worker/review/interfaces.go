package review

import (
	"context"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

// TokenSource mints short-lived GitHub installation tokens for a repository
// (owner/repo) via factory-review-broker (HOME-294-1).
type TokenSource interface {
	Token(ctx context.Context, repository string) (string, error)
}

// GitHubReader performs strictly read-only GitHub queries used in both shadow
// and active publisher modes.
type GitHubReader interface {
	GetPullRequest(ctx context.Context, owner, repo string, prNumber int) (*PullRequest, error)
	ListPullRequestFiles(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestFile, error)
	ListPullRequestComments(ctx context.Context, owner, repo string, prNumber int) ([]Comment, error)
	ListPullRequestReviews(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestReview, error)
	ListPullRequestCommits(ctx context.Context, owner, repo string, prNumber int, headSHA string) ([]Commit, error)
	ListCheckRuns(ctx context.Context, owner, repo, headSHA string) ([]CheckRun, error)
	CompareCommits(ctx context.Context, owner, repo, base, head string) (*CommitComparison, error)
	GetCommitTree(ctx context.Context, owner, repo, sha string) (string, error)
	GetFileContent(ctx context.Context, owner, repo, filePath, ref string) ([]byte, error)
	ListHeadRefActivity(ctx context.Context, owner, repo, headRef string) ([]RefActivity, error)
	ListOpenPRsForHead(ctx context.Context, owner, repo, headSHA string) ([]int, error)
}

// GitHubWriter performs authoritative GitHub check-run and review-comment writes.
// In shadow mode (ShadowMode == true), ReviewApplyActivities guarantees zero calls
// to any method on GitHubWriter.
type GitHubWriter interface {
	CreateCheckRun(ctx context.Context, owner, repo string, req CheckRunWrite) (*CheckRun, error)
	// PublishLineComments writes findings on lines of the diff of commitID. A second
	// call with the same comments writes nothing. ErrHeadChanged says that commitID
	// is not the head of the PR, and then nothing was written.
	PublishLineComments(ctx context.Context, owner, repo string, prNumber int, commitID string, comments []LineComment) ([]LineCommentResult, error)
	UpsertReviewComment(ctx context.Context, owner, repo string, prNumber int, req CommentWrite) (int64, error)
}

// BlobReader reads the blobs of a turn.
type BlobReader interface {
	GetBlob(ctx context.Context, turnID, name string) ([]byte, error)
}

// ArtifactsStore accesses factory-artifacts internal storage endpoints for
// turn input staging, committed blob reading, candidate_review_v1 caching,
// and shadow-diff persistence.
type ArtifactsStore interface {
	BlobReader
	PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (activities.InputRef, error)
	PutBlob(ctx context.Context, turnID, name string, data []byte, contentType string) (string, error)
	FetchCandidate(ctx context.Context, basisHash string) (*CandidateReview, bool, error)
	SaveCandidate(ctx context.Context, cand CandidateReview) error
	RecordShadowDiff(ctx context.Context, rec ShadowDiffRecord) (string, error)
	FetchCandidateCI(ctx context.Context, key CandidateCIKey) (*CandidateCI, bool, error)
}

// ClaudeQuota says until when factory-broker or the provider refuses the Claude
// calls of an atespace. Zero: a turn can start now, or nobody knows.
type ClaudeQuota interface {
	ClaudeShedUntil(ctx context.Context, atespace string) time.Time
}

// ModelVerifier calls the loopback model-verifier sidecar to corroborate
// TLA+ / Everystate model-check runs independently of the sandboxed agent.
type ModelVerifier interface {
	Verify(ctx context.Context, req ModelVerifyRequest) (*ModelVerifyReceipt, error)
}

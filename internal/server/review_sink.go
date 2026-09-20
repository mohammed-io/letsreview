package server

import (
	"context"
	"fmt"
)

// ReviewSink receives each submitted review. The server always records the
// review in its in-memory session store — the adapter the CLI
// (`letsreview comments`) and the MCP agent read. Additional sinks can
// deliver the same review to other targets; failures there are logged and
// never fail the reviewer's submit.
type ReviewSink interface {
	PublishReview(ctx context.Context, projectID string, review SubmittedReview) error
}

// GitHubReviewSink will post review comments directly onto a GitHub pull
// request. Reserved for the GitHub integration: until implemented it
// reports a clear error so misconfiguration stays visible instead of
// silently dropping reviews.
type GitHubReviewSink struct {
	// Repo is "owner/name"; PR is the pull-request number.
	Repo string
	PR   int
}

func (s *GitHubReviewSink) PublishReview(ctx context.Context, projectID string, review SubmittedReview) error {
	return fmt.Errorf("github review sink: posting %d comments to %s#%d is not implemented yet",
		len(review.Comments), s.Repo, s.PR)
}

// WithReviewSink attaches an auxiliary review delivery target.
func WithReviewSink(sink ReviewSink) Option {
	return func(s *Server) { s.reviewSinks = append(s.reviewSinks, sink) }
}

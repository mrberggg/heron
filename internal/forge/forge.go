// Package forge is what heron needs from a code host: merge requests, their
// threads, approvals and pipelines, and the few writes heron makes. GitLab is the
// one implementation; the types follow GitLab's shapes, and another host maps
// its own onto them.
package forge

import (
	"context"
	"time"
)

type Forge interface {
	CurrentUser(ctx context.Context) (User, error)
	ProjectID(ctx context.Context, path string) (int, error)

	AuthoredOpenMRs(ctx context.Context, username string) ([]MergeRequest, error)
	ReviewRequestedMRs(ctx context.Context, username string) ([]MergeRequest, error)
	// OpenMRs lists the open MRs among iids in one project.
	OpenMRs(ctx context.Context, projectID int, iids []int) ([]MergeRequest, error)
	// LatestMRForBranch is the most recently updated MR from a branch in any state, or nil.
	LatestMRForBranch(ctx context.Context, projectID int, branch string) (*MergeRequest, error)
	MergeRequest(ctx context.Context, projectID, iid int) (MergeRequest, error)
	Approvals(ctx context.Context, projectID, iid int) (Approvals, error)
	Discussions(ctx context.Context, projectID, iid int) ([]Discussion, error)
	// LatestPush is when the MR's newest commits were pushed.
	LatestPush(ctx context.Context, projectID, iid int) (time.Time, error)
	// MyEvents lists the user's events of one action (commented, approved) since a day.
	MyEvents(ctx context.Context, action string, since time.Time) ([]Event, error)

	// MergedMRs lists the user's MRs merged since a time.
	MergedMRs(ctx context.Context, username string, since time.Time) ([]MergeRequest, error)
	// LatestPipeline is the newest pipeline for a commit on a branch, or nil.
	LatestPipeline(ctx context.Context, projectID int, sha, ref string) (*Pipeline, error)
	Environments(ctx context.Context, projectID int) ([]Environment, error)
	// Deployments lists an environment's deployments updated since a time.
	Deployments(ctx context.Context, projectID int, environment string, since time.Time) ([]Deployment, error)
	// AuthoredAt is when a commit was written; rebasing keeps it.
	AuthoredAt(ctx context.Context, projectID int, sha string) (time.Time, error)
	// IsAncestor reports whether commit is in the history of descendant.
	IsAncestor(ctx context.Context, projectID int, commit, descendant string) (bool, error)

	FailedJobs(ctx context.Context, projectID, pipelineID int) ([]Job, error)
	JobTrace(ctx context.Context, projectID, jobID int) (string, error)

	// Writes are never retried.
	CreateMergeRequest(ctx context.Context, projectID int, req NewMergeRequest) (MergeRequest, error)
	// Merge pins to sha, so a newer push makes the host refuse it.
	Merge(ctx context.Context, projectID, iid int, sha string, whenPipelineSucceeds bool) error
	Comment(ctx context.Context, projectID, iid int, body string) error
	Reply(ctx context.Context, projectID, iid int, discussionID, body string) error
	// SetTitle renames an MR; a "Draft:" prefix marks it a draft.
	SetTitle(ctx context.Context, projectID, iid int, title string) error
	AddReviewer(ctx context.Context, projectID, iid int, username string) error
	CreateBranch(ctx context.Context, projectID int, branch, ref string) error
	// RevertCommit commits the revert of sha onto branch.
	RevertCommit(ctx context.Context, projectID int, sha, branch string) error
	// RequestBotReview makes a review bot a reviewer and mentions it, so it
	// reviews the latest commit.
	RequestBotReview(ctx context.Context, projectID, iid int, user, mention string) error
}

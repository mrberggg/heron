// Package gitlab is a small GitLab REST client covering what heron reads and writes.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

// The client decodes GitLab's responses straight into heron's forge types.
type (
	Environment     = forge.Environment
	Deployment      = forge.Deployment
	User            = forge.User
	Pipeline        = forge.Pipeline
	MergeRequest    = forge.MergeRequest
	Approvals       = forge.Approvals
	Note            = forge.Note
	Discussion      = forge.Discussion
	Event           = forge.Event
	Job             = forge.Job
	NewMergeRequest = forge.NewMergeRequest
	StatusError     = forge.StatusError
)

var _ forge.Forge = (*Client)(nil)

type Client struct {
	base  string
	token string
	http  *http.Client
	slots chan struct{}
}

// New resolves a token from GITLAB_TOKEN, falling back to glab's stored login.
func New(host string) (*Client, error) {
	token := os.Getenv("GITLAB_TOKEN")
	if token == "" {
		out, err := exec.Command("glab", "config", "get", "token", "--host", host).Output()
		if err == nil {
			token = strings.TrimSpace(string(out))
		}
	}
	if token == "" {
		return nil, fmt.Errorf("no GitLab token for %s: set GITLAB_TOKEN or run `glab auth login`", host)
	}
	return &Client{
		base:  "https://" + host + "/api/v4/",
		token: token,
		http:  &http.Client{Timeout: 30 * time.Second},
		slots: make(chan struct{}, 6),
	}, nil
}

func retryable(err error) bool {
	var status *StatusError
	if errors.As(err, &status) {
		return status.Code == http.StatusTooManyRequests || status.Code >= 500
	}
	return !errors.Is(err, context.Canceled)
}

// do sends one request, holding a concurrency slot so polling never floods GitLab.
func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-c.slots }()

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 300 {
		return resp, nil, &StatusError{Forge: "GitLab", Code: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	return resp, raw, nil
}

// get retries network errors, 429s and 5xx with backoff; reads are safe to repeat.
func (c *Client) get(ctx context.Context, path string, out any) (*http.Response, error) {
	var lastErr error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt*attempt) * 500 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		resp, raw, err := c.do(ctx, http.MethodGet, path, nil)
		if err == nil {
			return resp, json.Unmarshal(raw, out)
		}
		lastErr = err
		if !retryable(err) {
			break
		}
	}
	return nil, lastErr
}

// getAll follows GitLab's X-Next-Page pagination.
func getAll[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var all []T
	page := "1"
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page != "" {
		var batch []T
		resp, err := c.get(ctx, path+sep+"per_page=100&page="+page, &batch)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		page = resp.Header.Get("X-Next-Page")
	}
	return all, nil
}

func mrPath(projectID, iid int) string {
	return fmt.Sprintf("projects/%d/merge_requests/%d", projectID, iid)
}

func (c *Client) CurrentUser(ctx context.Context) (User, error) {
	var user User
	_, err := c.get(ctx, "user", &user)
	return user, err
}

func (c *Client) AuthoredOpenMRs(ctx context.Context, username string) ([]MergeRequest, error) {
	return getAll[MergeRequest](ctx, c, "merge_requests?state=opened&scope=all&author_username="+url.QueryEscape(username))
}

func (c *Client) ReviewRequestedMRs(ctx context.Context, username string) ([]MergeRequest, error) {
	return getAll[MergeRequest](ctx, c, "merge_requests?state=opened&scope=all&reviewer_username="+url.QueryEscape(username))
}

// OpenMRs lists the open MRs among iids in one project.
func (c *Client) OpenMRs(ctx context.Context, projectID int, iids []int) ([]MergeRequest, error) {
	query := url.Values{"state": {"opened"}}
	for _, iid := range iids {
		query.Add("iids[]", fmt.Sprint(iid))
	}
	return getAll[MergeRequest](ctx, c, fmt.Sprintf("projects/%d/merge_requests?%s", projectID, query.Encode()))
}

// MyEvents lists the token owner's events of one action (commented, approved) since a day.
func (c *Client) MyEvents(ctx context.Context, action string, since time.Time) ([]Event, error) {
	return getAll[Event](ctx, c, "events?action="+url.QueryEscape(action)+"&after="+since.Format("2006-01-02"))
}

// LatestPush is when the MR's newest diff version was pushed.
func (c *Client) LatestPush(ctx context.Context, projectID, iid int) (time.Time, error) {
	var versions []struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if _, err := c.get(ctx, mrPath(projectID, iid)+"/versions?per_page=1", &versions); err != nil || len(versions) == 0 {
		return time.Time{}, err
	}
	return versions[0].CreatedAt, nil
}

func (c *Client) MergeRequest(ctx context.Context, projectID, iid int) (MergeRequest, error) {
	var mr MergeRequest
	_, err := c.get(ctx, mrPath(projectID, iid), &mr)
	return mr, err
}

func (c *Client) Approvals(ctx context.Context, projectID, iid int) (Approvals, error) {
	var approvals Approvals
	_, err := c.get(ctx, mrPath(projectID, iid)+"/approvals", &approvals)
	return approvals, err
}

func (c *Client) Discussions(ctx context.Context, projectID, iid int) ([]Discussion, error) {
	return getAll[Discussion](ctx, c, mrPath(projectID, iid)+"/discussions")
}

// Merge never retries: a repeated merge request is not something to guess about.
// sha pins the merge to the commit the caller saw, so a newer push makes GitLab refuse it.
func (c *Client) Merge(ctx context.Context, projectID, iid int, sha string, whenPipelineSucceeds bool) error {
	path := mrPath(projectID, iid) + "/merge?sha=" + url.QueryEscape(sha)
	if whenPipelineSucceeds {
		path += "&merge_when_pipeline_succeeds=true"
	}
	_, _, err := c.do(ctx, http.MethodPut, path, nil)
	return err
}

func (c *Client) FailedJobs(ctx context.Context, projectID, pipelineID int) ([]Job, error) {
	return getAll[Job](ctx, c, fmt.Sprintf("projects/%d/pipelines/%d/jobs?scope[]=failed", projectID, pipelineID))
}

// JobTrace returns a job's raw log.
func (c *Client) JobTrace(ctx context.Context, projectID, jobID int) (string, error) {
	_, raw, err := c.do(ctx, http.MethodGet, fmt.Sprintf("projects/%d/jobs/%d/trace", projectID, jobID), nil)
	return string(raw), err
}

// Comment posts a top-level note on an MR. Writes are never retried.
func (c *Client) Comment(ctx context.Context, projectID, iid int, body string) error {
	_, _, err := c.do(ctx, http.MethodPost, mrPath(projectID, iid)+"/notes", map[string]string{"body": body})
	return err
}

// Reply adds a note to an existing discussion thread. Writes are never retried.
func (c *Client) Reply(ctx context.Context, projectID, iid int, discussionID, body string) error {
	path := mrPath(projectID, iid) + "/discussions/" + url.PathEscape(discussionID) + "/notes"
	_, _, err := c.do(ctx, http.MethodPost, path, map[string]string{"body": body})
	return err
}

// SetTitle renames an MR; GitLab reads a "Draft:" prefix as draft status. Writes are never retried.
func (c *Client) SetTitle(ctx context.Context, projectID, iid int, title string) error {
	_, _, err := c.do(ctx, http.MethodPut, mrPath(projectID, iid), map[string]string{"title": title})
	return err
}

func (c *Client) userID(ctx context.Context, username string) (int, error) {
	var users []User
	if _, err := c.get(ctx, "users?username="+url.QueryEscape(username), &users); err != nil {
		return 0, err
	}
	if len(users) == 0 {
		return 0, fmt.Errorf("no GitLab user named %s", username)
	}
	return users[0].ID, nil
}

// AddReviewer adds a user to an MR's reviewers. GitLab replaces the whole list
// on update, so the current reviewers are sent along; nothing changes if the
// user is already one.
func (c *Client) AddReviewer(ctx context.Context, projectID, iid int, username string) error {
	mr, err := c.MergeRequest(ctx, projectID, iid)
	if err != nil {
		return err
	}
	ids := []int{}
	for _, r := range mr.Reviewers {
		if r.Username == username {
			return nil
		}
		ids = append(ids, r.ID)
	}
	id, err := c.userID(ctx, username)
	if err != nil {
		return err
	}
	_, _, err = c.do(ctx, http.MethodPut, mrPath(projectID, iid), map[string][]int{"reviewer_ids": append(ids, id)})
	return err
}

// LatestMRForBranch is the most recently updated MR from a branch in any state, or nil.
func (c *Client) LatestMRForBranch(ctx context.Context, projectID int, branch string) (*MergeRequest, error) {
	var mrs []MergeRequest
	path := fmt.Sprintf("projects/%d/merge_requests?state=all&order_by=updated_at&per_page=1&source_branch=%s", projectID, url.QueryEscape(branch))
	if _, err := c.get(ctx, path, &mrs); err != nil || len(mrs) == 0 {
		return nil, err
	}
	return &mrs[0], nil
}

func (c *Client) ProjectID(ctx context.Context, path string) (int, error) {
	var project struct {
		ID int `json:"id"`
	}
	_, err := c.get(ctx, "projects/"+url.PathEscape(path), &project)
	return project.ID, err
}

// CreateMergeRequest opens an MR. Writes are never retried.
func (c *Client) CreateMergeRequest(ctx context.Context, projectID int, req NewMergeRequest) (MergeRequest, error) {
	var mr MergeRequest
	_, raw, err := c.do(ctx, http.MethodPost, fmt.Sprintf("projects/%d/merge_requests", projectID), req)
	if err != nil {
		return mr, err
	}
	return mr, json.Unmarshal(raw, &mr)
}

// RequestBotReview makes a review bot a reviewer and mentions it, so it
// reviews the latest commit.
func (c *Client) RequestBotReview(ctx context.Context, projectID, iid int, user, mention string) error {
	if err := c.AddReviewer(ctx, projectID, iid, user); err != nil {
		return fmt.Errorf("adding %s as a reviewer: %w", user, err)
	}
	return c.Comment(ctx, projectID, iid, mention)
}

func (c *Client) MergedMRs(ctx context.Context, username string, since time.Time) ([]MergeRequest, error) {
	query := url.Values{"state": {"merged"}, "scope": {"all"}, "author_username": {username}, "updated_after": {since.UTC().Format(time.RFC3339)}}
	all, err := getAll[MergeRequest](ctx, c, "merge_requests?"+query.Encode())
	var merged []MergeRequest
	for _, mr := range all {
		if mr.MergedAt != nil && mr.MergedAt.After(since) {
			merged = append(merged, mr)
		}
	}
	return merged, err
}

func (c *Client) LatestPipeline(ctx context.Context, projectID int, sha, ref string) (*Pipeline, error) {
	var pipelines []Pipeline
	query := url.Values{"sha": {sha}, "ref": {ref}, "per_page": {"1"}}
	if _, err := c.get(ctx, fmt.Sprintf("projects/%d/pipelines?%s", projectID, query.Encode()), &pipelines); err != nil || len(pipelines) == 0 {
		return nil, err
	}
	return &pipelines[0], nil
}

func (c *Client) Environments(ctx context.Context, projectID int) ([]Environment, error) {
	return getAll[Environment](ctx, c, fmt.Sprintf("projects/%d/environments?states=available", projectID))
}

func (c *Client) Deployments(ctx context.Context, projectID int, environment string, since time.Time) ([]Deployment, error) {
	query := url.Values{"environment": {environment}, "updated_after": {since.UTC().Format(time.RFC3339)}, "order_by": {"updated_at"}, "sort": {"desc"}}
	return getAll[Deployment](ctx, c, fmt.Sprintf("projects/%d/deployments?%s", projectID, query.Encode()))
}

func (c *Client) IsAncestor(ctx context.Context, projectID int, commit, descendant string) (bool, error) {
	var base struct {
		ID string `json:"id"`
	}
	query := url.Values{"refs[]": {commit, descendant}}
	if _, err := c.get(ctx, fmt.Sprintf("projects/%d/repository/merge_base?%s", projectID, query.Encode()), &base); err != nil {
		return false, err
	}
	return base.ID == commit, nil
}

// CreateBranch is a write and never retried.
func (c *Client) CreateBranch(ctx context.Context, projectID int, branch, ref string) error {
	_, _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("projects/%d/repository/branches", projectID), map[string]string{"branch": branch, "ref": ref})
	return err
}

// RevertCommit is a write and never retried. GitLab reverts a merge commit
// against its first parent, as the web UI's revert button does.
func (c *Client) RevertCommit(ctx context.Context, projectID int, sha, branch string) error {
	_, _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("projects/%d/repository/commits/%s/revert", projectID, url.PathEscape(sha)), map[string]string{"branch": branch})
	return err
}

func (c *Client) AuthoredAt(ctx context.Context, projectID int, sha string) (time.Time, error) {
	var commit struct {
		AuthoredDate time.Time `json:"authored_date"`
	}
	_, err := c.get(ctx, fmt.Sprintf("projects/%d/repository/commits/%s", projectID, url.PathEscape(sha)), &commit)
	return commit.AuthoredDate, err
}

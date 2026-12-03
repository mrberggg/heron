package pilot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

const (
	// mergedLookback is how far back the Merged tab's history goes.
	mergedLookback = 30 * 24 * time.Hour
	// mergedWatch is how long after merging heron follows the pipeline and deploys.
	mergedWatch = 3 * 24 * time.Hour
	// settledAfter moves a live MR out of the way into Earlier.
	settledAfter = 24 * time.Hour
)

// Deploy is the newest deployment of an MR to one environment.
type Deploy struct {
	Env  string `json:"env"`
	Tier string `json:"tier"`
	// Status is GitLab's: created, running, success, failed, canceled, skipped or blocked.
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// MergedState is what happened to an MR after it merged.
type MergedState struct {
	MergedAt time.Time `json:"mergedAt"`
	// Commit is what a revert undoes: the merge commit, or the squashed commit
	// of a fast-forward merge. Empty when the MR fast-forwarded several commits.
	Commit string `json:"commit,omitempty"`
	// Watched is set while heron follows the pipeline and deploys; older
	// MRs are history only.
	Watched  bool            `json:"watched"`
	Pipeline *forge.Pipeline `json:"pipeline,omitempty"`
	Deploys  []Deploy        `json:"deploys,omitempty"`
	// HasProduction says the project has a production environment, so live
	// means deployed there rather than a passing pipeline.
	HasProduction bool `json:"hasProduction"`
}

func (s MergedState) production() (Deploy, bool) {
	for _, d := range s.Deploys {
		if d.Tier == "production" {
			return d, true
		}
	}
	return Deploy{}, false
}

func (s MergedState) failed() bool {
	if s.Pipeline != nil && s.Pipeline.Status == "failed" {
		return true
	}
	d, ok := s.production()
	return ok && d.Status == "failed"
}

func (s MergedState) live() bool {
	if s.HasProduction {
		d, ok := s.production()
		return ok && d.Status == "success"
	}
	return s.Pipeline != nil && s.Pipeline.Status == "success"
}

func (m MR) mergedGroup() Group {
	s := m.Merged
	switch {
	case !s.Watched:
		return GroupEarlier
	case s.failed():
		return GroupFailed
	case s.live() && time.Since(s.MergedAt) > settledAfter:
		return GroupEarlier
	case s.live():
		return GroupLive
	}
	return GroupRollingOut
}

func (m MR) mergedGlyph() (string, Tone) {
	switch m.mergedGroup() {
	case GroupFailed:
		return "✗", ToneBad
	case GroupRollingOut:
		return "↑", ToneInfo
	case GroupLive:
		return "✓", ToneOK
	}
	return "·", ToneIdle
}

// rollout says where an MR that isn't live yet has got to.
func (s MergedState) rollout(target string) string {
	if s.Pipeline != nil && s.Pipeline.Status != "success" {
		return "ci " + statusWord(s.Pipeline.Status) + " on " + target
	}
	if d, ok := s.production(); ok {
		switch d.Status {
		case "created", "blocked", "manual":
			return d.Env + ": waiting for a manual deploy"
		case "running":
			return "deploying to " + d.Env
		}
	}
	for _, d := range s.Deploys {
		if d.Status == "success" {
			return "on " + d.Env
		}
	}
	switch {
	case s.Pipeline == nil:
		return "no pipeline on " + target + " yet"
	case s.HasProduction:
		return "not in production yet"
	}
	return "waiting for a deploy"
}

func (m MR) mergedReason() (string, Tone) {
	s := m.Merged
	switch m.mergedGroup() {
	case GroupFailed:
		if s.Pipeline != nil && s.Pipeline.Status == "failed" {
			return "ci failed on " + m.TargetBranch, ToneBad
		}
		d, _ := s.production()
		return d.Env + " deploy failed", ToneBad
	case GroupRollingOut:
		return s.rollout(m.TargetBranch), ToneInfo
	case GroupLive:
		if d, ok := s.production(); ok {
			return "live in " + d.Env, ToneOK
		}
		return "ci passed on " + m.TargetBranch, ToneOK
	}
	return "merged " + AgoText(s.MergedAt), ToneIdle
}

func (m MR) mergedSummary() (string, Tone) {
	s := m.Merged
	merged := fmt.Sprintf("Merged into %s %s.", m.TargetBranch, AgoText(s.MergedAt))
	switch m.mergedGroup() {
	case GroupFailed:
		reason, _ := m.mergedReason()
		return merged + " Then " + reason + ". r opens a revert MR if production needs it.", ToneBad
	case GroupRollingOut:
		return merged + " " + upper(s.rollout(m.TargetBranch)) + ".", ToneInfo
	case GroupLive:
		reason, _ := m.mergedReason()
		return merged + " " + upper(reason) + ".", ToneOK
	}
	return merged, ToneIdle
}

// AgoText is Ago for a sentence: "3h ago", or "just now".
func AgoText(t time.Time) string {
	ago := Ago(t)
	if ago == "just now" || ago == "never" {
		return ago
	}
	return ago + " ago"
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func statusWord(status string) string {
	return map[string]string{"created": "pending", "waiting_for_resource": "pending", "preparing": "pending", "pending": "pending",
		"running": "running", "failed": "failed", "canceled": "canceled", "skipped": "skipped", "manual": "waiting on a manual job"}[status]
}

// fetchMerged lists the user's recently merged MRs. Those still within the
// watch window get their pipeline on the target branch and their deploys.
func fetchMerged(ctx context.Context, client forge.Forge, me string, previous []MR) ([]MR, error) {
	now := time.Now()
	// Once live, an MR stays live: no need to ask again.
	live := map[string]*MergedState{}
	for _, mr := range previous {
		if mr.Merged != nil && mr.Merged.live() {
			live[mr.Key] = mr.Merged
		}
	}
	listed, err := client.MergedMRs(ctx, me, now.Add(-mergedLookback))
	if err != nil {
		return nil, err
	}
	out := make([]MR, len(listed))
	watched := map[int][]int{}
	for i, item := range listed {
		project, _, _ := strings.Cut(item.References.Full, "!")
		state := &MergedState{MergedAt: *item.MergedAt, Commit: item.MergeCommitSHA}
		if state.Commit == "" {
			state.Commit = item.SquashCommitSHA
		}
		state.Watched = now.Sub(state.MergedAt) < mergedWatch
		if known, ok := live[fmt.Sprintf("%d-%d", item.ProjectID, item.IID)]; ok {
			state.Pipeline, state.Deploys, state.HasProduction = known.Pipeline, known.Deploys, known.HasProduction
		}
		out[i] = MR{Key: fmt.Sprintf("%d-%d", item.ProjectID, item.IID), ProjectID: item.ProjectID, IID: item.IID, Project: project,
			Title: strings.TrimSpace(draftPrefix.ReplaceAllString(item.Title, "")), WebURL: item.WebURL,
			SourceBranch: item.SourceBranch, TargetBranch: item.TargetBranch, UpdatedAt: state.MergedAt, Merged: state}
		out[i].Pipeline = state.Pipeline
		if state.Watched && !state.live() {
			watched[item.ProjectID] = append(watched[item.ProjectID], i)
		}
	}

	var wg sync.WaitGroup
	for projectID, indexes := range watched {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var pipelines sync.WaitGroup
			for _, i := range indexes {
				pipelines.Add(1)
				go func() {
					defer pipelines.Done()
					if s := out[i].Merged; s.Commit != "" {
						s.Pipeline, _ = client.LatestPipeline(ctx, projectID, s.Commit, out[i].TargetBranch)
					}
				}()
			}
			pipelines.Wait()
			for _, i := range indexes {
				out[i].Pipeline = out[i].Merged.Pipeline
			}
			oldest := now
			for _, i := range indexes {
				if out[i].Merged.MergedAt.Before(oldest) {
					oldest = out[i].Merged.MergedAt
				}
			}
			addDeploys(ctx, client, projectID, oldest.Add(-time.Hour), out, indexes)
		}()
	}
	wg.Wait()
	slices.SortFunc(out, func(a, b MR) int { return b.Merged.MergedAt.Compare(a.Merged.MergedAt) })
	return out, ctx.Err()
}

// addDeploys finds each MR's deployment to every production environment.
// A pending, running or failed deployment belongs to an MR when it came from
// the pipeline on the MR's merge commit. Deployed means the environment's
// newest successful deployment has the merge commit in its history.
func addDeploys(ctx context.Context, client forge.Forge, projectID int, since time.Time, mrs []MR, indexes []int) {
	envs, err := client.Environments(ctx, projectID)
	if err != nil {
		return
	}
	byPipeline := map[int]int{}
	for _, i := range indexes {
		if p := mrs[i].Merged.Pipeline; p != nil {
			byPipeline[p.ID] = i
		}
	}
	var latest []forge.Deployment
	hasProduction := false
	for _, e := range envs {
		// Staging and review apps are left out: a monorepo can have hundreds.
		if e.Tier != "production" {
			continue
		}
		hasProduction = true
		deployments, err := client.Deployments(ctx, projectID, e.Name, since)
		if err != nil {
			continue
		}
		success := false
		for _, d := range deployments {
			d.Environment.Tier = e.Tier
			if d.Status == "success" {
				if !success {
					latest = append(latest, d)
					success = true
				}
				continue
			}
			if d.Deployable != nil && d.Deployable.Pipeline != nil {
				if i, ok := byPipeline[d.Deployable.Pipeline.ID]; ok {
					mrs[i].Merged.addDeploy(d)
				}
			}
		}
	}
	slices.SortFunc(latest, func(a, b forge.Deployment) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	var wg sync.WaitGroup
	for _, i := range indexes {
		s := mrs[i].Merged
		s.HasProduction = hasProduction
		if s.Commit == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, d := range latest {
				if d.UpdatedAt.Before(s.MergedAt) {
					break
				}
				if in, err := client.IsAncestor(ctx, projectID, s.Commit, d.SHA); err == nil && (in || d.SHA == s.Commit) {
					s.addDeploy(d)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// addDeploy keeps the newest deployment per environment.
func (s *MergedState) addDeploy(d forge.Deployment) {
	deploy := Deploy{Env: d.Environment.Name, Tier: d.Environment.Tier, Status: d.Status, At: d.UpdatedAt}
	for j, have := range s.Deploys {
		if have.Env == deploy.Env {
			if deploy.At.After(have.At) {
				s.Deploys[j] = deploy
			}
			return
		}
	}
	s.Deploys = append(s.Deploys, deploy)
}

// mergedEvents notifies when a merged MR fails after merging or goes live.
func mergedEvents(prev, next Snapshot) []Event {
	if prev.Merged == nil {
		return nil
	}
	before := make(map[string]Group, len(prev.Merged))
	for _, mr := range prev.Merged {
		before[mr.Key] = mr.Group()
	}
	var events []Event
	for _, mr := range next.Merged {
		group := mr.Group()
		if old, seen := before[mr.Key]; seen && old == group || group != GroupFailed && group != GroupLive {
			continue
		}
		text, _ := mr.mergedReason()
		if group == GroupLive {
			text = "is " + text
		}
		events = append(events, Event{At: next.FetchedAt, Key: mr.Key, Ref: fmt.Sprintf("!%d", mr.IID), Title: mr.Title, WebURL: mr.WebURL, Text: text, Notify: true})
	}
	return events
}

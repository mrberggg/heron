package pilot

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

// reviewLookback is how far back your comments and approvals pull an MR into the review queue.
const reviewLookback = 30 * 24 * time.Hour

// ReviewState is where you stand on someone else's MR.
type ReviewState struct {
	Author   string `json:"author"`
	Reviewer bool   `json:"reviewer"`
	Approved bool   `json:"approved"`
	// ActedAt is your latest note or approval; PushedAt the MR's latest push.
	ActedAt  time.Time `json:"actedAt"`
	PushedAt time.Time `json:"pushedAt"`
	// Replies counts open threads you're in where someone else spoke last.
	Replies int `json:"replies"`
}

// NewCommits reports a push after your last review.
func (r ReviewState) NewCommits() bool {
	return !r.ActedAt.IsZero() && r.PushedAt.After(r.ActedAt)
}

func (m MR) reviewGroup() Group {
	r := m.Review
	switch {
	case r.ActedAt.IsZero():
		return GroupToReview
	case r.NewCommits() || r.Replies > 0:
		return GroupBackToYou
	}
	return GroupReviewed
}

func (m MR) reviewGlyph() (string, Tone) {
	switch m.reviewGroup() {
	case GroupToReview:
		return "◆", ToneWarn
	case GroupBackToYou:
		return "↻", ToneWarn
	}
	return "✓", ToneIdle
}

func (m MR) reviewReason() (string, Tone) {
	r := m.Review
	text, t := "", ToneWarn
	switch m.reviewGroup() {
	case GroupToReview:
		text = r.Author
	case GroupBackToYou:
		switch {
		case r.NewCommits() && r.Replies > 0:
			text = fmt.Sprintf("new commits · %d repl%s", r.Replies, ies(r.Replies))
		case r.NewCommits():
			text = "new commits"
		default:
			text = fmt.Sprintf("%d repl%s to you", r.Replies, ies(r.Replies))
		}
	default:
		text, t = "commented", ToneIdle
		if r.Approved {
			text = "approved"
		}
		text += " " + Ago(r.ActedAt)
	}
	if m.Draft {
		return "draft · " + text, ToneIdle
	}
	return text, t
}

func (m MR) reviewSummary() (string, Tone) {
	r := m.Review
	var text string
	switch m.reviewGroup() {
	case GroupToReview:
		text = r.Author + " asked you to review it."
	case GroupBackToYou:
		switch {
		case r.NewCommits() && r.Replies > 0:
			text = fmt.Sprintf("%s pushed since your review, and there %s %d repl%s to you.", r.Author, isAre(r.Replies), r.Replies, ies(r.Replies))
		case r.NewCommits():
			text = fmt.Sprintf("%s pushed new commits %s, after your review.", r.Author, Ago(r.PushedAt))
		default:
			text = fmt.Sprintf("%d of your threads %s a reply.", r.Replies, map[bool]string{true: "has", false: "have"}[r.Replies == 1])
		}
	default:
		verb := "commented"
		if r.Approved {
			verb = "approved it"
		}
		text = fmt.Sprintf("You %s %s. Nothing new since.", verb, Ago(r.ActedAt))
	}
	if m.Draft {
		return "Draft. " + text, ToneIdle
	}
	if m.reviewGroup() == GroupReviewed {
		return text, ToneIdle
	}
	return text, ToneWarn
}

func ies(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// reviewState reads where you stand from the MR's discussions: any note of
// yours (approving leaves a system note too) counts as acting on it.
func reviewState(discussions []forge.Discussion, me string) (actedAt time.Time, replies int) {
	for _, d := range discussions {
		mine := false
		for _, n := range d.Notes {
			if n.Author.Username == me {
				mine = true
				if n.CreatedAt.After(actedAt) {
					actedAt = n.CreatedAt
				}
			}
		}
		if !mine || len(d.Notes) == 0 || !d.Notes[0].Resolvable {
			continue
		}
		open := slices.ContainsFunc(d.Notes, func(n forge.Note) bool { return n.Resolvable && !n.Resolved })
		if open && d.Notes[len(d.Notes)-1].Author.Username != me {
			replies++
		}
	}
	return actedAt, replies
}

// fetchReviews lists open MRs by others where you're a reviewer, or that you
// commented on or approved recently.
func fetchReviews(ctx context.Context, client forge.Forge, me string, opts Options) ([]MR, error) {
	requested, err := client.ReviewRequestedMRs(ctx, me)
	if err != nil {
		return nil, err
	}
	reviewer := map[string]bool{}
	candidates := map[string]forge.MergeRequest{}
	for _, item := range requested {
		key := fmt.Sprintf("%d-%d", item.ProjectID, item.IID)
		reviewer[key] = true
		candidates[key] = item
	}

	since := time.Now().Add(-reviewLookback)
	byProject := map[int][]int{}
	for _, action := range []string{"commented", "approved"} {
		events, err := client.MyEvents(ctx, action, since)
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			iid := e.MRIID()
			if iid == 0 || slices.Contains(byProject[e.ProjectID], iid) {
				continue
			}
			if _, ok := candidates[fmt.Sprintf("%d-%d", e.ProjectID, iid)]; !ok {
				byProject[e.ProjectID] = append(byProject[e.ProjectID], iid)
			}
		}
	}
	for project, iids := range byProject {
		for chunk := range slices.Chunk(iids, 100) {
			open, err := client.OpenMRs(ctx, project, chunk)
			if err != nil {
				return nil, err
			}
			for _, item := range open {
				candidates[fmt.Sprintf("%d-%d", item.ProjectID, item.IID)] = item
			}
		}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	reviews := []MR{}
	for key, item := range candidates {
		if item.Author.Username == me {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var pushedAt time.Time
			var pushErr error
			var push sync.WaitGroup
			push.Add(1)
			go func() { defer push.Done(); pushedAt, pushErr = client.LatestPush(ctx, item.ProjectID, item.IID) }()
			mr, discussions := fetchDetail(ctx, client, item, me, opts)
			push.Wait()
			state := &ReviewState{Author: item.Author.Username, Reviewer: reviewer[key], PushedAt: pushedAt}
			state.ActedAt, state.Replies = reviewState(discussions, me)
			if mr.Approvals != nil {
				state.Approved = slices.Contains(mr.Approvals.By, me)
			}
			mr.Review = state
			mr.Partial = mr.Partial || pushErr != nil
			mu.Lock()
			reviews = append(reviews, mr)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return reviews, nil
}

// CarryReviews keeps what's known about a review when the newest fetch of it
// was incomplete, so one failed request doesn't send a reviewed MR back to
// To Review.
func CarryReviews(prev, next []MR) []MR {
	known := map[string]*ReviewState{}
	for _, mr := range prev {
		if mr.Review != nil {
			known[mr.Key] = mr.Review
		}
	}
	out := slices.Clone(next)
	for i, mr := range out {
		if mr.Partial && known[mr.Key] != nil {
			out[i].Review = known[mr.Key]
		}
	}
	return out
}

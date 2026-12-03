// Package pilot turns GitLab data into heron's view of your merge requests.
package pilot

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

type Thread struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Body    string `json:"body"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Replies int    `json:"replies"`
	// Bot names the review bot that started the thread, empty for a person.
	Bot string `json:"bot,omitempty"`
	// Notes lists who wrote each note, so a reviewer answering in an existing
	// thread counts as new feedback while the user's own replies don't.
	Notes []NoteRef `json:"notes"`
}

type NoteRef struct {
	ID     int    `json:"id"`
	Author string `json:"author"`
}

type ApprovalState struct {
	Approved bool     `json:"approved"`
	Left     int      `json:"left"`
	By       []string `json:"by"`
}

type MR struct {
	Key          string          `json:"key"`
	ProjectID    int             `json:"projectId"`
	IID          int             `json:"iid"`
	Project      string          `json:"project"`
	Title        string          `json:"title"`
	Draft        bool            `json:"draft"`
	WebURL       string          `json:"webUrl"`
	SourceBranch string          `json:"sourceBranch"`
	TargetBranch string          `json:"targetBranch"`
	SHA          string          `json:"sha"`
	MergeStatus  string          `json:"mergeStatus"`
	HasConflicts bool            `json:"hasConflicts"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	Pipeline     *forge.Pipeline `json:"pipeline,omitempty"`
	Approvals    *ApprovalState  `json:"approvals,omitempty"`
	// Threads are unresolved threads waiting on you; Waiting are unresolved
	// threads you (or an agent, as you) answered last, waiting on the reviewer.
	Threads []Thread      `json:"threads"`
	Waiting []Thread      `json:"waiting,omitempty"`
	Scores  []BotScore    `json:"scores,omitempty"`
	Checks  []CheckResult `json:"checks,omitempty"`
	Partial bool          `json:"partial,omitempty"`
	// Review is set on someone else's MR that's in your review queue.
	Review *ReviewState `json:"review,omitempty"`
	// Merged is set on your MRs that have merged.
	Merged *MergedState `json:"merged,omitempty"`
	// Parked marks an MR nobody has worked on for a while; Quiet is when
	// someone last did.
	Parked bool      `json:"parked,omitempty"`
	Quiet  time.Time `json:"quiet,omitzero"`
	// Stacked marks an MR in a stack: targeting a branch other than its
	// project's base, or with other open MRs built on it. Stack names the
	// stack when it shares one with other open MRs.
	Stacked bool   `json:"stacked,omitempty"`
	Stack   string `json:"stack,omitempty"`
	// Epic is the Dev epic whose part this MR is, found by its branch name.
	Epic string `json:"epic,omitempty"`
}

// Flagged is the comment checks that count as something to fix.
func (m MR) Flagged() []CheckResult {
	var out []CheckResult
	for _, c := range m.Checks {
		if c.Flagged {
			out = append(out, c)
		}
	}
	return out
}

// ChecksFlagged reports whether any comment check flags the MR.
func (m MR) ChecksFlagged() bool { return len(m.Flagged()) > 0 }

// Ref is the short form people type: project!iid.
func (m MR) Ref() string { return fmt.Sprintf("%s!%d", m.Project, m.IID) }

type Snapshot struct {
	FetchedAt time.Time `json:"fetchedAt"`
	User      string    `json:"user"`
	MRs       []MR      `json:"mrs"`
	Reviews   []MR      `json:"reviews"`
	Merged    []MR      `json:"merged"`
	// MergedFailed says the merged MRs couldn't be read this time, so the
	// last list should stand.
	MergedFailed bool `json:"mergedFailed,omitempty"`
}

// Options is what a fetch needs from the settings.
type Options struct {
	// Checks are the comment checks to read.
	Checks []Check
	// Bots are the review bots to recognize.
	Bots []Bot
	// Previous lets a fetch reuse what it read last time for MRs that haven't
	// changed since, unless Full asks to read everything again.
	Previous Snapshot
	Full     bool
}

func Fetch(ctx context.Context, client forge.Forge, username string, opts Options) (Snapshot, error) {
	var mrs, reviews, merged []MR
	var authoredErr, reviewsErr, mergedErr error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		merged, mergedErr = fetchMerged(ctx, client, username, opts.Previous.Merged)
	}()
	go func() {
		defer wg.Done()
		listed, err := client.AuthoredOpenMRs(ctx, username)
		if err != nil {
			authoredErr = err
			return
		}
		mrs = make([]MR, len(listed))
		previous := map[string]MR{}
		for _, mr := range opts.Previous.MRs {
			previous[mr.Key] = mr
		}
		var details sync.WaitGroup
		for i, item := range listed {
			details.Add(1)
			go func() {
				defer details.Done()
				if p, ok := previous[fmt.Sprintf("%d-%d", item.ProjectID, item.IID)]; ok && !opts.Full && !p.Partial && p.UpdatedAt.Equal(item.UpdatedAt) {
					mrs[i] = refreshStatus(ctx, client, item, p)
					return
				}
				mrs[i], _ = fetchDetail(ctx, client, item, username, opts)
			}()
		}
		details.Wait()
	}()
	go func() {
		defer wg.Done()
		reviews, reviewsErr = fetchReviews(ctx, client, username, opts)
	}()
	wg.Wait()
	if err := cmp.Or(ctx.Err(), authoredErr, reviewsErr); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{FetchedAt: time.Now(), User: username, MRs: mrs, Reviews: reviews, Merged: merged, MergedFailed: mergedErr != nil}, nil
}

// refreshStatus updates an MR nobody has touched since the last fetch: new
// notes and approvals move updated_at, but the pipeline and merge status
// don't, so only those are read again.
func refreshStatus(ctx context.Context, client forge.Forge, item forge.MergeRequest, prev MR) MR {
	mr := prev
	mr.Title = strings.TrimSpace(draftPrefix.ReplaceAllString(item.Title, ""))
	mr.Draft, mr.HasConflicts = item.Draft, item.HasConflicts
	detail, err := client.MergeRequest(ctx, item.ProjectID, item.IID)
	if err != nil {
		mr.Partial = true
		return mr
	}
	mr.Pipeline, mr.SHA, mr.MergeStatus = detail.HeadPipeline, detail.SHA, detail.DetailedMergeStatus
	return mr
}

// fetchDetail fills in an MR and returns its discussions, which are nil when they couldn't be read.
func fetchDetail(ctx context.Context, client forge.Forge, item forge.MergeRequest, me string, opts Options) (MR, []forge.Discussion) {
	project, _, _ := strings.Cut(item.References.Full, "!")
	mr := MR{
		Key:          fmt.Sprintf("%d-%d", item.ProjectID, item.IID),
		ProjectID:    item.ProjectID,
		IID:          item.IID,
		Project:      project,
		Title:        strings.TrimSpace(draftPrefix.ReplaceAllString(item.Title, "")),
		Draft:        item.Draft,
		WebURL:       item.WebURL,
		SourceBranch: item.SourceBranch,
		TargetBranch: item.TargetBranch,
		SHA:          item.SHA,
		MergeStatus:  item.DetailedMergeStatus,
		HasConflicts: item.HasConflicts,
		UpdatedAt:    item.UpdatedAt,
		Threads:      []Thread{},
	}

	var wg sync.WaitGroup
	var detail forge.MergeRequest
	var approvals forge.Approvals
	var discussions []forge.Discussion
	var detailErr, approvalsErr, discussionsErr error
	wg.Add(3)
	go func() { defer wg.Done(); detail, detailErr = client.MergeRequest(ctx, item.ProjectID, item.IID) }()
	go func() { defer wg.Done(); approvals, approvalsErr = client.Approvals(ctx, item.ProjectID, item.IID) }()
	go func() {
		defer wg.Done()
		discussions, discussionsErr = client.Discussions(ctx, item.ProjectID, item.IID)
	}()
	wg.Wait()

	if detailErr == nil {
		mr.Pipeline = detail.HeadPipeline
		mr.SHA = detail.SHA
		mr.MergeStatus = detail.DetailedMergeStatus
	}
	if approvalsErr == nil {
		state := &ApprovalState{Approved: approvals.Approved, Left: approvals.ApprovalsLeft, By: []string{}}
		for _, a := range approvals.ApprovedBy {
			state.By = append(state.By, a.User.Username)
		}
		mr.Approvals = state
	}
	if discussionsErr == nil {
		mr.Threads, mr.Waiting = openThreads(discussions, me, opts.Bots)
		mr.Scores = botScores(discussions, opts.Bots)
		mr.Checks = readChecks(discussions, opts.Checks)
	}
	mr.Partial = detailErr != nil || approvalsErr != nil || discussionsErr != nil
	return mr, discussions
}

var (
	draftPrefix   = regexp.MustCompile(`^(?i)(draft:\s*)+`)
	htmlComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlTag       = regexp.MustCompile(`<[^>]+>`)
	whitespace    = regexp.MustCompile(`\s+`)
	markdownMarks = strings.NewReplacer("**", "", "__", "", "`", "")
)

// Plain flattens a GitLab comment body to one readable line.
func Plain(body string, limit int) string {
	text := htmlComment.ReplaceAllString(body, "")
	text = htmlTag.ReplaceAllString(text, "")
	text = markdownMarks.Replace(text)
	text = strings.TrimSpace(whitespace.ReplaceAllString(text, " "))
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

// openThreads splits unresolved threads by whose turn it is: the last note being
// the MR author's (me) means the reply is waiting on the reviewer.
func openThreads(discussions []forge.Discussion, me string, bots []Bot) (yours, waiting []Thread) {
	yours = []Thread{}
	for _, d := range discussions {
		if len(d.Notes) == 0 || !d.Notes[0].Resolvable {
			continue
		}
		open := slices.ContainsFunc(d.Notes, func(n forge.Note) bool { return n.Resolvable && !n.Resolved })
		if !open {
			continue
		}
		first := d.Notes[0]
		thread := Thread{ID: d.ID, Author: first.Author.Username, Body: Plain(first.Body, 2000), Replies: len(d.Notes) - 1}
		if bot, ok := botFor(bots, first.Author.Username); ok {
			thread.Bot = bot.Name
		}
		for _, n := range d.Notes {
			thread.Notes = append(thread.Notes, NoteRef{ID: n.ID, Author: n.Author.Username})
		}
		if first.Position != nil {
			thread.Path = first.Position.NewPath
			thread.Line = first.Position.NewLine
		}
		if d.Notes[len(d.Notes)-1].Author.Username == me {
			waiting = append(waiting, thread)
		} else {
			yours = append(yours, thread)
		}
	}
	return yours, waiting
}

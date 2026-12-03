package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
)

// epicEvery is how often heron rereads epics' parts from git: they come from
// the epic's Claude session, which heron doesn't drive.
const epicEvery = 20 * time.Second

func (e *Engine) epicLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.epicNow:
		case <-time.After(epicEvery):
		}
		e.refreshEpics()
	}
}

// requestEpics rereads epics soon, after something that may have changed their parts.
func (e *Engine) requestEpics() {
	select {
	case e.epicNow <- struct{}{}:
	default:
	}
}

func (e *Engine) refreshEpics() {
	if !e.hasEpics() {
		return
	}
	snap := e.View().Snapshot
	var mrs []space.PartMR
	add := func(mr pilot.MR, merged bool) {
		mrs = append(mrs, space.PartMR{Project: mr.Project, Branch: mr.SourceBranch, Target: mr.TargetBranch, Key: mr.Key,
			URL: mr.WebURL, Title: mr.Title, ProjectID: mr.ProjectID, IID: mr.IID, Draft: mr.Draft, Merged: merged})
	}
	for _, mr := range snap.MRs {
		add(mr, false)
	}
	for _, mr := range snap.Merged {
		add(mr, true)
	}
	for _, s := range e.spaces.RefreshEpics(mrs) {
		desktopNotify(s.Epic+" is done", "Every part merged, so heron removed its home checkout.")
	}
}

func (e *Engine) hasEpics() bool {
	for _, s := range e.spaces.Spaces() {
		if s.IsEpic() {
			return true
		}
	}
	return false
}

// markEpics tags the MRs that are parts of an epic, so the Board can point
// back to it and auto agents leave them to the user.
func markEpics(mrs []pilot.MR, spaces []space.Space) {
	for i := range mrs {
		for _, s := range spaces {
			if s.IsEpic() && space.InEpic(mrs[i].SourceBranch, s.Epic) {
				mrs[i].Epic = s.Epic
				break
			}
		}
	}
}

// NewEpic starts an epic: its home checkout, and a Claude session the TUI opens next.
func (e *Engine) NewEpic(text, repo string) (space.Space, error) {
	s, err := e.spaces.NewEpic(text, repo)
	if err == nil {
		e.requestEpics()
	}
	return s, err
}

// EpicSend opens the send sheet for one of an epic's parts.
func (e *Engine) EpicSend(id, repo, branch string) (space.Space, error) {
	return e.spaces.SendPart(id, repo, branch)
}

// EpicMerge merges a part's changed base into it.
func (e *Engine) EpicMerge(id, repo, branch string) error {
	return e.spaces.MergePartBase(id, repo, branch)
}

// epicNotices says when one of an epic's waiting parts falls behind what it builds on.
func epicNotices(before, after space.Space) []string {
	var out []string
	for _, p := range after.Parts {
		old, _ := before.Part(p.Repo, p.Branch)
		if p.BaseChanged && !old.BaseChanged && !p.Sent() {
			out = append(out, fmt.Sprintf("%s needs %s merged in", p.Slug(after.Epic), p.On))
		}
	}
	return out
}

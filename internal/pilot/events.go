package pilot

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type Event struct {
	At     time.Time `json:"at"`
	Key    string    `json:"key"`
	Ref    string    `json:"ref"`
	Title  string    `json:"title"`
	WebURL string    `json:"webUrl"`
	Text   string    `json:"text"`
	Notify bool      `json:"notify"`
}

// Diff lists what changed between two snapshots. Drafts and MRs with partial
// data are skipped so a flaky fetch never reads as a change.
func Diff(prev, next Snapshot) []Event {
	if prev.FetchedAt.IsZero() {
		return nil
	}
	before := make(map[string]MR, len(prev.MRs))
	for _, mr := range prev.MRs {
		before[mr.Key] = mr
	}
	var events []Event
	for _, mr := range next.MRs {
		if mr.Draft || mr.Partial {
			continue
		}
		add := func(text string, notify bool) {
			// A parked MR's news stays in the log without interrupting you.
			events = append(events, Event{At: next.FetchedAt, Key: mr.Key, Ref: fmt.Sprintf("!%d", mr.IID), Title: mr.Title, WebURL: mr.WebURL, Text: text, Notify: notify && !mr.Parked})
		}
		old, seen := before[mr.Key]
		if !seen {
			add("opened", false)
			continue
		}
		if old.Partial {
			continue
		}
		if mr.PipelineFailed() && !old.PipelineFailed() {
			add("pipeline failed", true)
		}
		if mr.Pipeline != nil && mr.Pipeline.Status == "success" && (old.Pipeline == nil || old.Pipeline.Status != "success") {
			add("pipeline passed", false)
		}
		if mr.Approvals != nil && mr.Approvals.Approved && (old.Approvals == nil || !old.Approvals.Approved) {
			add("approved", true)
		}
		if fresh := newThreads(old.Threads, mr.Threads); len(fresh) > 0 {
			add(fmt.Sprintf("%d new thread%s from %s", len(fresh), plural(len(fresh)), authors(fresh)), true)
		}
		for _, score := range mr.Scores {
			if !slices.ContainsFunc(old.Scores, func(o BotScore) bool { return o.Name == score.Name && o.At.Equal(score.At) }) {
				add(fmt.Sprintf("%s scored %s", score.Name, score), !score.Perfect())
			}
		}
		if mr.NeedsRebase() && !old.NeedsRebase() {
			add("needs a rebase", true)
		}
		if mr.MergeStatus == "mergeable" && old.MergeStatus != "mergeable" {
			add("is ready to merge", true)
		}
		for _, c := range mr.Flagged() {
			if !slices.ContainsFunc(old.Flagged(), func(o CheckResult) bool { return o.Name == c.Name }) {
				add(c.Short(), true)
			}
		}
	}
	return slices.Concat(events, reviewEvents(prev, next), mergedEvents(prev, next))
}

// reviewEvents flags MRs arriving in To review or coming back to you. A
// snapshot from before heron knew about reviews has none, and is skipped.
func reviewEvents(prev, next Snapshot) []Event {
	if prev.Reviews == nil {
		return nil
	}
	before := make(map[string]MR, len(prev.Reviews))
	for _, mr := range prev.Reviews {
		before[mr.Key] = mr
	}
	var events []Event
	for _, mr := range next.Reviews {
		old, seen := before[mr.Key]
		if mr.Draft || mr.Partial || seen && old.Partial {
			continue
		}
		group := mr.Group()
		if seen && old.Group() == group {
			continue
		}
		var text string
		switch {
		case group == GroupToReview && mr.Review.Reviewer:
			text = mr.Review.Author + " requested your review"
		case group == GroupBackToYou:
			text, _ = mr.reviewReason()
		default:
			continue
		}
		events = append(events, Event{At: next.FetchedAt, Key: mr.Key, Ref: fmt.Sprintf("!%d", mr.IID), Title: mr.Title, WebURL: mr.WebURL, Text: text, Notify: true})
	}
	return events
}

func newThreads(old, current []Thread) []Thread {
	var fresh []Thread
	for _, t := range current {
		if !slices.ContainsFunc(old, func(o Thread) bool { return o.ID == t.ID }) {
			fresh = append(fresh, t)
		}
	}
	return fresh
}

func authors(threads []Thread) string {
	var names []string
	for _, t := range threads {
		if !slices.Contains(names, t.Author) {
			names = append(names, t.Author)
		}
	}
	return strings.Join(names, ", ")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

package pilot

import (
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

func note(author string, at time.Time) forge.Note {
	return forge.Note{Author: forge.User{Username: author}, CreatedAt: at, Resolvable: true}
}

func TestReviewState(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	discussions := []forge.Discussion{
		{ID: "replied", Notes: []forge.Note{note("me", t0), note("author", t0.Add(time.Hour))}},
		{ID: "answered", Notes: []forge.Note{note("author", t0), note("me", t0.Add(2*time.Hour))}},
		{ID: "not mine", Notes: []forge.Note{note("someone", t0.Add(5*time.Hour))}},
	}
	resolved := forge.Discussion{ID: "resolved", Notes: []forge.Note{note("me", t0), note("author", t0)}}
	for i := range resolved.Notes {
		resolved.Notes[i].Resolved = true
	}
	discussions = append(discussions, resolved)

	actedAt, replies := reviewState(discussions, "me")
	if want := t0.Add(2 * time.Hour); !actedAt.Equal(want) {
		t.Errorf("actedAt = %v, want %v", actedAt, want)
	}
	if replies != 1 {
		t.Errorf("replies = %d, want 1 (only the open thread you started that someone answered)", replies)
	}
}

func TestReviewGroup(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		state  ReviewState
		group  Group
		reason string
	}{
		{"requested and untouched", ReviewState{Author: "rodrigo", Reviewer: true, PushedAt: t0}, GroupToReview, "rodrigo"},
		{"commented, nothing pushed since", ReviewState{ActedAt: t0, PushedAt: t0.Add(-time.Hour)}, GroupReviewed, "commented " + Ago(t0)},
		{"approved, nothing pushed since", ReviewState{Approved: true, ActedAt: t0, PushedAt: t0.Add(-time.Hour)}, GroupReviewed, "approved " + Ago(t0)},
		{"pushed after your review", ReviewState{ActedAt: t0, PushedAt: t0.Add(time.Hour)}, GroupBackToYou, "new commits"},
		{"replied to your thread", ReviewState{ActedAt: t0, PushedAt: t0.Add(-time.Hour), Replies: 2}, GroupBackToYou, "2 replies to you"},
	}
	for _, c := range cases {
		mr := MR{Review: &c.state}
		reason, _ := mr.Reason()
		if got := mr.Group(); got != c.group || reason != c.reason {
			t.Errorf("%s: got (%s, %q), want (%s, %q)", c.name, GroupNames[got], reason, GroupNames[c.group], c.reason)
		}
	}
}

func TestReviewEvents(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reviewed := MR{Key: "1-1", Review: &ReviewState{Author: "a", ActedAt: t0, PushedAt: t0.Add(-time.Hour)}}
	pushed := MR{Key: "1-1", Review: &ReviewState{Author: "a", ActedAt: t0, PushedAt: t0.Add(time.Hour)}}
	requested := MR{Key: "1-2", Review: &ReviewState{Author: "b", Reviewer: true}}

	prev := Snapshot{FetchedAt: t0, Reviews: []MR{reviewed}}
	next := Snapshot{FetchedAt: t0.Add(time.Minute), Reviews: []MR{pushed, requested}}
	events := reviewEvents(prev, next)
	if len(events) != 2 || events[0].Text != "new commits" || events[1].Text != "b requested your review" {
		t.Fatalf("events = %+v", events)
	}
	if got := reviewEvents(Snapshot{FetchedAt: t0}, next); got != nil {
		t.Errorf("a snapshot from before reviews existed should raise nothing, got %+v", got)
	}
}

func TestCarryReviewsKeepsStateWhenAFetchFailed(t *testing.T) {
	acted := &ReviewState{Author: "sam", ActedAt: time.Now()}
	prev := []MR{{Key: "1-1", Review: acted}}
	next := CarryReviews(prev, []MR{{Key: "1-1", Partial: true, Review: &ReviewState{Author: "sam"}}})
	if next[0].Review != acted {
		t.Fatalf("a partial fetch should keep the earlier review state, got %+v", next[0].Review)
	}
}

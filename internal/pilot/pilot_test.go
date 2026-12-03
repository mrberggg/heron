package pilot

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

func texts(events []Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Text)
	}
	return out
}

func TestDiff(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	base := MR{Key: "155-1", IID: 1, MergeStatus: "not_approved",
		Pipeline:  &forge.Pipeline{Status: "running"},
		Approvals: &ApprovalState{Approved: false, Left: 1},
		Threads:   []Thread{{ID: "a", Author: "lucas"}}}
	prev := Snapshot{FetchedAt: t0, MRs: []MR{base}}

	changed := base
	changed.MergeStatus = "mergeable"
	changed.Pipeline = &forge.Pipeline{Status: "failed"}
	changed.Approvals = &ApprovalState{Approved: true}
	changed.Threads = []Thread{{ID: "a", Author: "lucas"}, {ID: "b", Author: "greptile", Bot: "Greptile"}}
	changed.Scores = []BotScore{{Name: "Greptile", Score: 4, Max: 5, At: t0}}

	got := texts(Diff(prev, Snapshot{FetchedAt: t0.Add(time.Minute), MRs: []MR{changed}}))
	want := []string{"pipeline failed", "approved", "1 new thread from greptile", "Greptile scored 4/5", "is ready to merge"}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestDiffIgnoresNoiseAndFirstSnapshot(t *testing.T) {
	mr := MR{Key: "155-1", Pipeline: &forge.Pipeline{Status: "failed"}}
	if got := Diff(Snapshot{}, Snapshot{FetchedAt: time.Now(), MRs: []MR{mr}}); got != nil {
		t.Fatalf("first snapshot produced events: %q", texts(got))
	}

	prev := Snapshot{FetchedAt: time.Now(), MRs: []MR{{Key: "155-1", Pipeline: &forge.Pipeline{Status: "success"}}}}
	partial := mr
	partial.Partial = true
	draft := mr
	draft.Draft = true
	for name, next := range map[string]MR{"partial": partial, "draft": draft} {
		if got := Diff(prev, Snapshot{FetchedAt: time.Now(), MRs: []MR{next}}); len(got) != 0 {
			t.Errorf("%s MR produced events: %q", name, texts(got))
		}
	}
}

var testBots = []Bot{{Name: "Greptile", User: "greptile", Score: regexp.MustCompile(`greptile_confidence_score:(\d)`), Max: 5}}

func TestBotScoreUsesLatestSummary(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	discussions := []forge.Discussion{
		{Notes: []forge.Note{{Author: forge.User{Username: "greptile"}, Body: "<!-- greptile_confidence_score:3 -->", UpdatedAt: t0}}},
		{Notes: []forge.Note{{Author: forge.User{Username: "someone"}, Body: "<!-- greptile_confidence_score:1 -->", UpdatedAt: t0.Add(2 * time.Hour)}}},
		{Notes: []forge.Note{{Author: forge.User{Username: "greptile"}, Body: "Confidence Score: 5/5 <!-- greptile_confidence_score:5 -->", UpdatedAt: t0.Add(time.Hour)}}},
	}
	got := botScores(discussions, testBots)
	if len(got) != 1 || got[0].Score != 5 || got[0].String() != "5/5" {
		t.Fatalf("scores = %+v, want Greptile 5/5", got)
	}
}

func TestOpenThreadsSkipsResolvedAndPlainComments(t *testing.T) {
	discussions := []forge.Discussion{
		{ID: "open", Notes: []forge.Note{{Resolvable: true, Body: "<b>Fix</b> **this**", Author: forge.User{Username: "lucas"}}}},
		{ID: "done", Notes: []forge.Note{{Resolvable: true, Resolved: true}}},
		{ID: "chat", Notes: []forge.Note{{Resolvable: false}}},
	}
	got, waiting := openThreads(discussions, "me", testBots)
	if len(got) != 1 || got[0].ID != "open" || got[0].Body != "Fix this" || len(waiting) != 0 {
		t.Fatalf("threads = %+v, waiting = %+v", got, waiting)
	}
}

func TestOpenThreadsWaitingOnReviewer(t *testing.T) {
	discussions := []forge.Discussion{{ID: "answered", Notes: []forge.Note{
		{Resolvable: true, Author: forge.User{Username: "aagno"}},
		{Resolvable: true, Author: forge.User{Username: "me"}},
	}}}
	yours, waiting := openThreads(discussions, "me", testBots)
	if len(yours) != 0 || len(waiting) != 1 {
		t.Fatalf("yours = %+v, waiting = %+v", yours, waiting)
	}
	if (MR{Waiting: waiting}).Group() == GroupYourMove {
		t.Error("a thread waiting on the reviewer put the MR in Your move")
	}
}

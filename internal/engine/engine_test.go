package engine

import (
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
)

func TestSettleReviews(t *testing.T) {
	asked := time.Now().Add(-5 * time.Minute)
	requested := map[string]time.Time{
		"waiting":  asked,
		"answered": asked,
		"stale":    time.Now().Add(-2 * reviewWait),
		"merged":   asked,
	}
	snap := pilot.Snapshot{MRs: []pilot.MR{
		{Key: "waiting", Scores: []pilot.BotScore{{Name: "Greptile", Score: 4, Max: 5, At: asked.Add(-time.Hour)}}},
		{Key: "answered", Scores: []pilot.BotScore{{Name: "Greptile", Score: 5, Max: 5, At: asked.Add(time.Minute)}}},
		{Key: "stale"},
	}}
	got := settleReviews(requested, snap)
	if _, ok := got["waiting"]; !ok || len(got) != 1 {
		t.Fatalf("still waiting = %v, want only \"waiting\"", got)
	}
}

func TestAfterPushLeavesYourMove(t *testing.T) {
	mr := pilot.MR{
		Threads:     []pilot.Thread{{ID: "t1", Author: "reviewer"}, {ID: "t2", Author: "greptile", Bot: "Greptile"}},
		Pipeline:    &forge.Pipeline{ID: 7, Status: "failed"},
		MergeStatus: "discussions_not_resolved",
	}
	run := agent.Run{Commits: 1, Report: &agent.Report{Threads: []agent.ThreadReply{
		{ID: "t1", Action: "fixed", Reply: "Done."},
		{ID: "t2", Action: "fixed", Reply: "Fixed the null check."},
	}}}
	got := afterPush(mr, run)
	if got.Group() == pilot.GroupYourMove {
		t.Fatalf("an approved push that answered every thread should leave Your move: %+v", got)
	}
	if len(got.Threads) != 0 || len(got.Waiting) != 2 || got.Pipeline.Status != "pending" || mr.Pipeline.Status != "failed" {
		t.Fatalf("threads should wait on the reviewer and the pipeline restart, without touching the original: %+v", got)
	}

	unanswered := afterPush(mr, agent.Run{Report: &agent.Report{Threads: []agent.ThreadReply{{ID: "t1", Reply: "Done."}}}})
	if len(unanswered.Threads) != 1 || unanswered.Pipeline.Status != "failed" {
		t.Fatalf("a reply-only run keeps the unanswered thread and the failed pipeline: %+v", unanswered)
	}
}

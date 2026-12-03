package pilot

import (
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

func TestMergedGroup(t *testing.T) {
	now := time.Now()
	prod := func(status string) []Deploy {
		return []Deploy{{Env: "prod/web", Tier: "production", Status: status, At: now}}
	}
	pipe := func(status string) *forge.Pipeline { return &forge.Pipeline{Status: status} }
	cases := []struct {
		name   string
		state  MergedState
		group  Group
		reason string
	}{
		{"pipeline running on main", MergedState{Watched: true, Pipeline: pipe("running")}, GroupRollingOut, "ci running on main"},
		{"pipeline failed after merge", MergedState{Watched: true, Pipeline: pipe("failed")}, GroupFailed, "ci failed on main"},
		{"production deploy failed", MergedState{Watched: true, HasProduction: true, Pipeline: pipe("success"), Deploys: prod("failed")}, GroupFailed, "prod/web deploy failed"},
		{"waiting for a manual deploy", MergedState{Watched: true, HasProduction: true, Pipeline: pipe("success"), Deploys: prod("blocked")}, GroupRollingOut, "prod/web: waiting for a manual deploy"},
		{"passed but not deployed", MergedState{Watched: true, HasProduction: true, Pipeline: pipe("success")}, GroupRollingOut, "not in production yet"},
		{"deployed to production", MergedState{Watched: true, HasProduction: true, Pipeline: pipe("success"), Deploys: prod("success")}, GroupLive, "live in prod/web"},
		{"no environments: passing is live", MergedState{Watched: true, Pipeline: pipe("success")}, GroupLive, "ci passed on main"},
		{"live for over a day settles", MergedState{Watched: true, MergedAt: now.Add(-30 * time.Hour), Pipeline: pipe("success")}, GroupEarlier, "merged 1d ago"},
		{"history only", MergedState{MergedAt: now.Add(-10 * 24 * time.Hour)}, GroupEarlier, "merged 10d ago"},
	}
	for _, c := range cases {
		if c.state.MergedAt.IsZero() {
			c.state.MergedAt = now.Add(-time.Hour)
		}
		mr := MR{TargetBranch: "main", Merged: &c.state}
		reason, _ := mr.Reason()
		if mr.Group() != c.group || reason != c.reason {
			t.Errorf("%s: got %s %q, want %s %q", c.name, GroupNames[mr.Group()], reason, GroupNames[c.group], c.reason)
		}
	}
}

func TestTrackActivity(t *testing.T) {
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	mr := MR{Key: "1-1", SHA: "a", UpdatedAt: old}
	act := TrackActivity(nil, []MR{mr}, nil, nil, now)
	if !act["1-1"].At.Equal(old) {
		t.Fatalf("first sight should start from updated_at, got %v", act["1-1"].At)
	}
	mr.SHA = "rebased"
	act = TrackActivity(act, []MR{mr}, map[string]bool{"rebased": true}, nil, now)
	if !act["1-1"].At.Equal(old) {
		t.Fatal("heron's own rebase push isn't activity")
	}
	mrs := []MR{mr}
	MarkParked(mrs, act, 14*24*time.Hour, now)
	if !mrs[0].Parked || mrs[0].Group() != GroupParked {
		t.Fatal("thirty quiet days should park it")
	}
	mr.Threads = []Thread{{ID: "t", Notes: []NoteRef{{ID: 9, Author: "dana"}}}}
	act = TrackActivity(act, []MR{mr}, nil, nil, now)
	mrs = []MR{mr}
	MarkParked(mrs, act, 14*24*time.Hour, now)
	if mrs[0].Parked {
		t.Fatal("a reviewer's new comment should bring it back")
	}
}

func TestMarkStacks(t *testing.T) {
	isBase := func(_, branch string) bool { return branch == "stage" || branch == "master" }
	mrs := []MR{
		{Key: "a", Project: "acme/api", SourceBranch: "helpers", TargetBranch: "epic"},
		{Key: "b", Project: "acme/api", SourceBranch: "mapper-1", TargetBranch: "helpers"},
		{Key: "c", Project: "acme/api", SourceBranch: "mapper-2", TargetBranch: "helpers"},
		{Key: "d", Project: "acme/api", SourceBranch: "fix", TargetBranch: "stage"},
		{Key: "e", Project: "acme/web", SourceBranch: "base-change", TargetBranch: "master"},
		{Key: "f", Project: "acme/web", SourceBranch: "on-top", TargetBranch: "base-change"},
		{Key: "g", Project: "acme/web", SourceBranch: "lonely", TargetBranch: "someone-elses"},
	}
	MarkStacks(mrs, isBase)
	got := map[string][2]any{}
	for _, mr := range mrs {
		got[mr.Key] = [2]any{mr.Stacked, mr.Stack}
	}
	want := map[string][2]any{
		"a": {true, "epic"}, "b": {true, "epic"}, "c": {true, "epic"},
		"d": {false, ""},
		"e": {true, "base-change"}, "f": {true, "base-change"},
		"g": {true, ""},
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got stacked=%v stack=%q, want %v %q", k, got[k][0], got[k][1], w[0], w[1])
		}
	}
}

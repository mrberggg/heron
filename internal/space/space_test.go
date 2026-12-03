package space

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/claude"
	"github.com/mrberggg/heron/internal/config"
)

func TestColumn(t *testing.T) {
	cases := []struct {
		name  string
		space Space
		want  Column
	}{
		{"planning turn running", Space{State: StateChat, Busy: true}, ColumnWorking},
		{"agent answered the chat", Space{State: StateChat}, ColumnNeedsYou},
		{"parked chat", Space{State: StateParked}, ColumnParked},
		{"agent asked while building", Space{State: StateNeedsYou, Worktree: "/wt"}, ColumnNeedsYou},
		{"agent finished", Space{State: StateReady, Worktree: "/wt"}, ColumnReady},
		{"a failed turn waits on you", Space{State: StateNeedsYou, Worktree: "/wt", Error: "boom"}, ColumnNeedsYou},
	}
	for _, c := range cases {
		if got := c.space.Column(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, ColumnNames[got], ColumnNames[c.want])
		}
	}
}

func TestLabelFallsBackToFirstMessage(t *testing.T) {
	s := Space{Messages: []Message{{Who: WhoYou, Text: "ABC-5084\nmore detail"}}}
	if got := s.Label(); got != "ABC-5084" {
		t.Errorf("Label() = %q", got)
	}
	s.Title = "Show win-back offers"
	if got := s.Label(); got != "Show win-back offers" {
		t.Errorf("Label() = %q", got)
	}
}

func TestParkIdle(t *testing.T) {
	t.Setenv("HERON_HOME", t.TempDir())
	now := time.Now()
	m := NewManager(context.Background(), nil, claude.Coder{}, nil, func() {})
	m.spaces = map[string]*Space{
		"stale":   {ID: "stale", State: StateReady, Worktree: "/wt", UpdatedAt: now.Add(-8 * 24 * time.Hour)},
		"fresh":   {ID: "fresh", State: StateNeedsYou, Worktree: "/wt", UpdatedAt: now.Add(-6 * 24 * time.Hour)},
		"busy":    {ID: "busy", State: StateWorking, Busy: true, UpdatedAt: now.Add(-30 * 24 * time.Hour)},
		"shipped": {ID: "shipped", State: StateShipped, UpdatedAt: now.Add(-30 * 24 * time.Hour)},
	}
	m.ParkIdle(now, 7*24*time.Hour)
	states := map[string]State{}
	for _, s := range m.Spaces() {
		states[s.ID] = s.State
	}
	if states["stale"] != StateParked || states["fresh"] != StateNeedsYou || states["busy"] != StateWorking || states["shipped"] != StateShipped {
		t.Fatalf("states = %v", states)
	}
	if err := m.Park("stale"); err != nil {
		t.Fatal(err)
	}
	if s, _ := m.get("stale"); s.State != StateReady || s.IdleParked {
		t.Fatalf("unparking should restore ready, got %s (idle %v)", s.State, s.IdleParked)
	}
}

func TestAdoptKeepsTheWorktree(t *testing.T) {
	t.Setenv("HERON_HOME", t.TempDir())
	dir := t.TempDir()
	run := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = in
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	origin, clone, tree := filepath.Join(dir, "origin.git"), filepath.Join(dir, "clone"), filepath.Join(dir, "feature")
	run(dir, "init", "--bare", "-b", "master", origin)
	run(dir, "clone", origin, clone)
	run(clone, "commit", "--allow-empty", "-m", "base")
	run(clone, "push", "origin", "master")
	run(clone, "worktree", "add", "-b", "ABC-1-feature", tree)
	run(tree, "commit", "--allow-empty", "-m", "mine")

	cfg := config.Config{Repos: map[string]config.Repo{"group/app": {Path: clone}}}
	m := NewManager(context.Background(), nil, claude.Coder{}, func(string) (config.Config, config.Profile) { return cfg, config.Profile{ID: "p"} }, func() {})
	s, err := m.Adopt(WorktreeRef{Repo: "group/app", Path: tree, Branch: "ABC-1-feature", Remote: "ABC-1-feature"})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Adopted || s.Base != "master" || s.Commits != 1 || s.Ticket != "ABC-1" || s.State != StateNeedsYou {
		t.Fatalf("adopted space = %+v", s)
	}
	if again, _ := m.Adopt(WorktreeRef{Repo: "group/app", Path: tree, Branch: "ABC-1-feature", Remote: "ABC-1-feature"}); again.ID != s.ID {
		t.Fatal("adopting the same worktree twice should return the open space")
	}
	if err := m.Discard(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tree); err != nil {
		t.Fatalf("discarding an adopted space removed the worktree: %v", err)
	}
	run(clone, "rev-parse", "--verify", "ABC-1-feature")
}

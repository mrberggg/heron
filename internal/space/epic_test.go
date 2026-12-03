package space

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/config"
)

func TestGuardBranches(t *testing.T) {
	for command, blocked := range map[string]bool{
		"git -C ~/code/app worktree add -b RWD-5060-shipping ../wt origin/master": false,
		"git checkout -b rwd-5060-lowercase-is-fine":                              false,
		"cd ../x && git switch -c 'RWD-5060-quoted'":                              false,
		"git worktree add -b feature/shipping ../wt origin/master":                true,
		"git status && git checkout -b fix-thing":                                 true,
		"git checkout -B RWD-50600-similar-key":                                   true,
		"git checkout master && git pull":                                         false,
		"grep -b foo file.txt":                                                    false,
	} {
		if got := GuardBranches(command, "RWD-5060") != ""; got != blocked {
			t.Errorf("GuardBranches(%q) blocked = %v, want %v", command, got, blocked)
		}
	}
}

func TestPartTreeNestsPartsUnderWhatTheyBuildOn(t *testing.T) {
	rows := PartTree([]Part{
		{Branch: "K-wire", On: ""},
		{Branch: "K-zones", On: "K-attrs"},
		{Branch: "K-attrs"},
		{Branch: "K-incentive", On: "K-zones"},
	})
	var got []string
	for _, r := range rows {
		got = append(got, strings.Repeat(" ", r.Depth)+r.Part.Branch)
	}
	if want := "K-attrs,  K-zones,   K-incentive, K-wire"; strings.Join(got, ", ") != want {
		t.Fatalf("PartTree = %q, want %q", strings.Join(got, ", "), want)
	}
}

func TestEpicColumn(t *testing.T) {
	now := time.Now()
	old := now.Add(-time.Hour)
	epic := func(parts ...Part) Space {
		return Space{Epic: "K", CreatedAt: old, Parts: parts}
	}
	for name, c := range map[string]struct {
		s    Space
		want Column
	}{
		"nothing yet":                     {epic(), ColumnNeedsYou},
		"quiet for a day":                 {Space{Epic: "K", CreatedAt: now.Add(-48 * time.Hour)}, ColumnParked},
		"talking":                         {Space{Epic: "K", CreatedAt: old, SessionAt: now}, ColumnWorking},
		"building":                        {epic(Part{Branch: "K-a", Worktree: "/w", ChangedAt: now}), ColumnWorking},
		"built, not sent":                 {epic(Part{Branch: "K-a", Worktree: "/w", Commits: 2, ChangedAt: old}), ColumnReady},
		"base changed":                    {epic(Part{Branch: "K-b", On: "K-a", BaseChanged: true, ChangedAt: now, Worktree: "/w"}), ColumnNeedsYou},
		"all on the Board":                {epic(Part{Branch: "K-a", MRKey: "1-1"}, Part{Branch: "K-b", MRKey: "1-2", Merged: true}), ColumnShipped},
		"a draft isn't sent":              {epic(Part{Branch: "K-a", MRKey: "1-1", Draft: true, Commits: 1, ChangedAt: old}), ColumnReady},
		"sent base change is the Board's": {epic(Part{Branch: "K-b", On: "K-a", MRKey: "1-2", BaseChanged: true}), ColumnShipped},
	} {
		if got := c.s.Column(); got != c.want {
			t.Errorf("%s: column %s, want %s (%s)", name, ColumnNames[got], ColumnNames[c.want], c.s.Reason())
		}
	}
}

// TestDiscoverParts builds a repo the way an epic's Claude would: parts as
// worktrees on branches named with the key, one stacked on another.
func TestDiscoverParts(t *testing.T) {
	root := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return string(out)
	}
	commit := func(dir, file string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
		run(dir, "add", file)
		run(dir, "commit", "-qm", file)
	}
	origin, clone := filepath.Join(root, "origin.git"), filepath.Join(root, "app")
	run(root, "init", "-q", "--bare", "-b", "master", origin)
	run(root, "clone", "-q", origin, clone)
	commit(clone, "README")
	run(clone, "push", "-q", "origin", "master")

	wt := func(branch, from string) string {
		path := filepath.Join(root, branch)
		run(clone, "worktree", "add", "-q", "-b", branch, path, from)
		return path
	}
	attrs := wt("RWD-1-attrs", "origin/master")
	commit(attrs, "attrs")
	zones := wt("RWD-1-zones", "RWD-1-attrs")
	commit(zones, "zones")
	wt("RWD-1-empty", "origin/master")
	wt("unrelated", "origin/master")
	commit(attrs, "review-fix")
	run(clone, "worktree", "add", "-q", "--detach", filepath.Join(root, "RWD-1-home"), "origin/master")
	run(attrs, "push", "-q", "origin", "RWD-1-attrs")

	cfg := config.Config{Repos: map[string]config.Repo{"acme/app": {Path: clone, Base: "master"}}}
	mrs := []PartMR{{Project: "acme/app", Branch: "RWD-1-attrs", Target: "master", Key: "7-10", IID: 10, Title: "Attribute helpers"}}
	parts := discoverParts(context.Background(), cfg, "RWD-1", filepath.Join(root, "RWD-1-home"), mrs)

	got := map[string]Part{}
	for _, p := range parts {
		got[p.Branch] = p
	}
	if len(got) != 3 {
		raw, _ := json.MarshalIndent(parts, "", "  ")
		t.Fatalf("want the 3 RWD-1 parts, got %s", raw)
	}
	if p := got["RWD-1-attrs"]; !p.Sent() || p.On != "" || p.Commits != 2 {
		t.Errorf("attrs = %+v, want sent, on the base, 2 commits", p)
	}
	if p := got["RWD-1-zones"]; p.On != "RWD-1-attrs" || p.Commits != 1 || !p.BaseChanged || p.Sent() {
		t.Errorf("zones = %+v, want built on attrs with 1 commit and a changed base", p)
	}
	if p := got["RWD-1-empty"]; p.On != "" || p.Commits != 0 {
		t.Errorf("empty = %+v, want on the base with nothing yet", p)
	}

	if err := os.WriteFile(filepath.Join(zones, "wip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range discoverParts(context.Background(), cfg, "RWD-1", "", mrs) {
		if p.Branch == "RWD-1-zones" && (p.Dirty != 1 || !p.Building()) {
			t.Errorf("zones with a fresh edit = %+v, want 1 dirty file and building", p)
		}
	}
}

// TestFinishedEpicKeepsAHomeWithNotes: an epic whose parts all merged only
// finishes once it's quiet, and never deletes files left in its home.
func TestFinishedEpicKeepsAHomeWithNotes(t *testing.T) {
	t.Setenv("HERON_HOME", t.TempDir())
	root := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	clone, home := filepath.Join(root, "app"), filepath.Join(root, "K-home")
	run(root, "init", "-q", "-b", "master", clone)
	run(clone, "commit", "-q", "--allow-empty", "-m", "init")
	run(clone, "worktree", "add", "-q", "--detach", home, "master")
	if err := os.WriteFile(filepath.Join(home, "plan.md"), []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Repos: map[string]config.Repo{"acme/app": {Path: clone, Base: "master"}}}
	m := NewManager(context.Background(), nil, nil, func(string) (config.Config, config.Profile) { return cfg, config.Profile{} }, func() {})
	add := func(id string, created time.Time) {
		m.spaces[id] = &Space{ID: id, Epic: "K", Repo: "acme/app", Worktree: home, CreatedAt: created}
	}
	add("quiet", time.Now().Add(-48*time.Hour))
	merged := []PartMR{{Project: "acme/app", Branch: "K-done", Key: "1-1", IID: 1, Merged: true}}

	m.RefreshEpics(merged)
	if s, ok := m.get("quiet"); !ok || !strings.Contains(s.Error, "uncommitted files") {
		t.Fatalf("a home with notes should stay, with the reason: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(home, "plan.md")); err != nil {
		t.Fatal("the notes in the home were deleted")
	}

	if err := os.Remove(filepath.Join(home, "plan.md")); err != nil {
		t.Fatal(err)
	}
	add("busy", time.Now())
	m.RefreshEpics(merged)
	if _, ok := m.get("busy"); !ok {
		t.Fatal("an epic active today isn't finished just because its parts so far merged")
	}
	if _, ok := m.get("quiet"); ok {
		t.Fatal("a quiet epic with every part merged and a clean home should finish")
	}
}

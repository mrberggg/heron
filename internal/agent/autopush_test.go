package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// conflictedRebase sets up a feature branch and main that both change a.txt,
// starts the rebase, and returns the run once resolution is applied.
func conflictedRebase(t *testing.T, resolution string) Run {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_EDITOR=true")
		out, err := cmd.CombinedOutput()
		if err != nil && args[0] != "rebase" {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("const alpha = 1\nconst beta = 2\nconst gamma = 3\n")
	git("add", ".")
	git("commit", "-qm", "base")
	oldBase := git("rev-parse", "HEAD")
	git("checkout", "-qb", "feature")
	write("const alpha = 1\nconst beta = 20\nconst gamma = 3\n")
	git("commit", "-qam", "feature")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	write("const alpha = 1\nconst beta = 2\nconst delta = 4\n")
	git("commit", "-qam", "main adds delta and drops gamma")
	newBase := git("rev-parse", "HEAD")
	git("checkout", "-q", "feature")
	git("rebase", "main")
	write(resolution)
	git("add", "a.txt")
	git("rebase", "--continue")
	return Run{Worktree: dir, OldBase: oldBase, NewBase: newBase, BaseSHA: head, Target: "main", Conflicts: []string{"a.txt"}, Commits: 1}
}

func TestLostTargetChanges(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, resolution, want string
	}{
		{"both sides kept", "const alpha = 1\nconst beta = 20\nconst delta = 4\n", ""},
		{"main's new line dropped", "const alpha = 1\nconst beta = 20\nconst gamma = 3\n", "gone after the merge: const delta = 4"},
		{"main's removed line back", "const alpha = 1\nconst beta = 20\nconst delta = 4\nconst gamma = 3\n", "came back after the merge: const gamma = 3"},
	}
	for _, c := range cases {
		run := conflictedRebase(t, c.resolution)
		got := lostTargetChanges(ctx, run, run.Conflicts)
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAutoPushVerdict(t *testing.T) {
	ctx := context.Background()
	passed := []Check{{Command: "pnpm typecheck", Passed: true}}
	cases := []struct {
		name string
		run  Run
		rep  Report
		want bool
	}{
		{"clean rebase", Run{Commits: 2}, Report{Risk: "low"}, true},
		{"lockfile-only conflict with checks", Run{Commits: 2, Conflicts: []string{"pnpm-lock.yaml"}}, Report{Risk: "low", Checks: passed}, true},
		{"conflict without checks", Run{Commits: 2, Conflicts: []string{"pnpm-lock.yaml"}}, Report{Risk: "low"}, false},
		{"a failed check", Run{Commits: 2}, Report{Risk: "low", Checks: []Check{{Command: "pnpm lint", Passed: false}}}, false},
		{"agent added a commit", Run{Commits: 3}, Report{Risk: "low"}, false},
		{"agent unsure", Run{Commits: 2}, Report{Risk: "high", RiskReasons: []string{"unsure how to merge"}}, false},
		{"too many conflicts", Run{Commits: 2, Conflicts: []string{"a", "b", "c", "d"}}, Report{Risk: "low", Checks: passed}, false},
	}
	for _, c := range cases {
		if ok, why := autoPushVerdict(ctx, c.run, &c.rep, 2, false); ok != c.want {
			t.Errorf("%s: got %v (%s), want %v", c.name, ok, why, c.want)
		}
	}
	if ok, _ := autoPushVerdict(ctx, Run{Commits: 2}, &Report{Risk: "low"}, 2, true); ok {
		t.Error("uncommitted changes must ask")
	}
}

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoWithBranch makes an origin with main and a feature branch, plus a clone
// checked out on feature. targetChange is what main gains after feature forked.
func repoWithBranch(t *testing.T, targetChange string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(cwd string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seed := filepath.Join(dir, "seed")
	run(dir, "init", "-q", "-b", "main", seed)
	write(filepath.Join(seed, "a.txt"), "base\n")
	run(seed, "add", ".")
	run(seed, "commit", "-qm", "base")
	run(seed, "checkout", "-qb", "feature")
	write(filepath.Join(seed, "a.txt"), "feature\n")
	run(seed, "commit", "-qam", "feature change")
	run(seed, "checkout", "-q", "main")
	write(filepath.Join(seed, targetChange), "main\n")
	run(seed, "add", ".")
	run(seed, "commit", "-qm", "main moves on")

	origin := filepath.Join(dir, "origin.git")
	run(dir, "clone", "-q", "--bare", seed, origin)
	clone := filepath.Join(dir, "clone")
	run(dir, "clone", "-q", origin, clone)
	run(clone, "checkout", "-q", "feature")
	run(clone, "config", "user.name", "t")
	run(clone, "config", "user.email", "t@t")
	return clone
}

func TestStartRebaseClean(t *testing.T) {
	clone := repoWithBranch(t, "b.txt")
	oldBase, newBase, conflicts, err := startRebase(context.Background(), clone, "main")
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("clean rebase: conflicts=%v err=%v", conflicts, err)
	}
	if oldBase == newBase {
		t.Fatal("fork point didn't move")
	}
	if busy, _ := rebaseInProgress(context.Background(), clone); busy {
		t.Fatal("rebase left in progress")
	}
}

func TestStartRebaseConflict(t *testing.T) {
	clone := repoWithBranch(t, "a.txt")
	_, _, conflicts, err := startRebase(context.Background(), clone, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(conflicts, []string{"a.txt"}) {
		t.Fatalf("conflicts = %v, want [a.txt]", conflicts)
	}
	if busy, _ := rebaseInProgress(context.Background(), clone); !busy {
		t.Fatal("expected the rebase to stay in progress for the agent")
	}
}

func TestStartMergeKeepsHistory(t *testing.T) {
	ctx := context.Background()
	clone := repoWithBranch(t, "b.txt")
	before, _ := git(ctx, clone, "rev-parse", "HEAD")
	newBase, conflicts, err := startMerge(ctx, clone, "main")
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("clean merge: conflicts=%v err=%v", conflicts, err)
	}
	// The old head must stay an ancestor, so pushing is a fast-forward.
	if _, err := git(ctx, clone, "merge-base", "--is-ancestor", strings.TrimSpace(before), "HEAD"); err != nil {
		t.Fatal("merging rewrote the branch")
	}
	if _, err := git(ctx, clone, "merge-base", "--is-ancestor", newBase, "HEAD"); err != nil {
		t.Fatal("the target isn't merged in")
	}
}

func TestStartMergeConflict(t *testing.T) {
	ctx := context.Background()
	clone := repoWithBranch(t, "a.txt")
	_, conflicts, err := startMerge(ctx, clone, "main")
	if err != nil || !slices.Equal(conflicts, []string{"a.txt"}) {
		t.Fatalf("conflicts = %v, err = %v; want [a.txt]", conflicts, err)
	}
	if _, err := git(ctx, clone, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err != nil {
		t.Fatal("expected the merge to stay in progress for the agent")
	}
}

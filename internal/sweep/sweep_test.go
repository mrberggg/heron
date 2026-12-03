package sweep

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mrberggg/heron/internal/config"
)

type repo struct {
	t   *testing.T
	dir string
}

func (r repo) git(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes a clone of an origin with main, plus a worktree on a pushed branch.
func newRepo(t *testing.T) (repo, string) {
	r := repo{t: t, dir: t.TempDir()}
	origin := filepath.Join(r.dir, "origin.git")
	r.git(r.dir, "init", "-q", "--bare", "-b", "main", origin)
	clone := filepath.Join(r.dir, "clone")
	r.git(r.dir, "clone", "-q", origin, clone)
	os.WriteFile(filepath.Join(clone, "a.txt"), []byte("a\n"), 0o644)
	r.git(clone, "add", ".")
	r.git(clone, "commit", "-qm", "base")
	r.git(clone, "push", "-q", "origin", "main")
	wt := filepath.Join(r.dir, "feature")
	r.git(clone, "worktree", "add", "-q", "-b", "feature", wt)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	r.git(wt, "add", ".")
	r.git(wt, "commit", "-qm", "feature")
	r.git(wt, "push", "-q", "origin", "feature")
	return r, clone
}

func TestInspect(t *testing.T) {
	ctx := context.Background()
	r, clone := newRepo(t)
	wt := filepath.Join(r.dir, "feature")
	heads := remoteHeads(ctx, clone)

	w := Worktree{Path: wt, Branch: "feature", Remote: "feature"}
	inspect(ctx, &w, heads["feature"], "main")
	if w.Dirty != 0 || w.Unpushed != 0 || w.Group() != GroupPushed {
		t.Fatalf("a clean, pushed branch with no MR: %+v (%s)", w, w.Status())
	}

	os.WriteFile(filepath.Join(wt, "c.txt"), []byte("c\n"), 0o644)
	r.git(wt, "add", ".")
	r.git(wt, "commit", "-qm", "local only")
	os.WriteFile(filepath.Join(wt, "d.txt"), []byte("d\n"), 0o644)
	w = Worktree{Path: wt, Branch: "feature", Remote: "feature"}
	inspect(ctx, &w, heads["feature"], "main")
	if w.Dirty != 1 || w.Unpushed != 1 || w.Group() != GroupWork {
		t.Fatalf("one untracked file and one unpushed commit: %+v (%s)", w, w.Status())
	}
}

func TestMergedBranchIsSafeEvenAfterGitLabDeletesIt(t *testing.T) {
	ctx := context.Background()
	r, _ := newRepo(t)
	wt := filepath.Join(r.dir, "feature")
	head := r.git(wt, "rev-parse", "HEAD")
	w := Worktree{Path: wt, Branch: "feature", Remote: "feature", MR: &MR{IID: 7, State: "merged", SHA: head}}
	inspect(ctx, &w, "", "main")
	w.Safe = w.Dirty == 0 && w.Unpushed == 0
	if w.Unpushed != 0 || w.Group() != GroupSafe || w.Status() != "!7 merged · clean" {
		t.Fatalf("got %+v (%s)", w, w.Status())
	}
}

func TestRemove(t *testing.T) {
	ctx := context.Background()
	r, clone := newRepo(t)
	wt := filepath.Join(r.dir, "feature")
	cfg := config.Config{Repos: map[string]config.Repo{"p": {Path: clone}}}

	os.WriteFile(filepath.Join(wt, "d.txt"), []byte("d\n"), 0o644)
	w := Worktree{Repo: "p", Path: wt, Branch: "feature", MR: &MR{State: "merged", SHA: r.git(wt, "rev-parse", "HEAD")}}
	if err := Remove(ctx, cfg, w, false); err == nil {
		t.Fatal("uncommitted changes must block removal without force")
	}
	os.Remove(filepath.Join(wt, "d.txt"))
	if err := Remove(ctx, cfg, w, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatal("worktree still there")
	}
	if branches := r.git(clone, "branch", "--list", "feature"); branches != "" {
		t.Fatalf("a merged MR's local branch should go too, still have %q", branches)
	}
}

func TestRemoveKeepsABranchCommittedToSinceTheList(t *testing.T) {
	ctx := context.Background()
	r, clone := newRepo(t)
	wt := filepath.Join(r.dir, "feature")
	cfg := config.Config{Repos: map[string]config.Repo{"p": {Path: clone}}}
	w := Worktree{Repo: "p", Path: wt, Branch: "feature", MR: &MR{State: "merged", SHA: r.git(wt, "rev-parse", "HEAD")}}
	os.WriteFile(filepath.Join(wt, "late.txt"), []byte("late\n"), 0o644)
	r.git(wt, "add", ".")
	r.git(wt, "commit", "-qm", "after the list loaded")
	if err := Remove(ctx, cfg, w, false); err != nil {
		t.Fatal(err)
	}
	if branches := r.git(clone, "branch", "--list", "feature"); branches == "" {
		t.Fatal("the branch has a commit the MR never saw; it must stay")
	}
}

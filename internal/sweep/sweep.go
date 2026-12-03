// Package sweep finds the git worktrees of the configured repos and works out
// which are safe to remove: clean, nothing unpushed, and their MR merged or closed.
package sweep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/forge"
)

type MR struct {
	IID    int    `json:"iid"`
	State  string `json:"state"`
	WebURL string `json:"webUrl"`
	SHA    string `json:"sha"`
}

type Worktree struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	// Branch is the local branch; Remote the GitLab branch it stands for
	// (heron's worktrees check MR branches out under heron/ and space/).
	Branch string `json:"branch"`
	Remote string `json:"remote"`
	// Owner names what in heron uses it, empty for the user's own.
	Owner      string    `json:"owner,omitempty"`
	Missing    bool      `json:"missing,omitempty"`
	Dirty      int       `json:"dirty"`
	Unpushed   int       `json:"unpushed"`
	MR         *MR       `json:"mr,omitempty"`
	LastCommit time.Time `json:"lastCommit"`
	// Kept says why it can't be removed at all.
	Kept string `json:"kept,omitempty"`
	Safe bool   `json:"safe"`
}

// Group sorts worktrees for the sweep screen.
type Group int

const (
	// GroupSafe: clean, nothing unpushed, MR merged or closed.
	GroupSafe Group = iota
	// GroupPushed: clean and all on GitLab, but the MR is open or there is none.
	GroupPushed
	// GroupWork: uncommitted changes or commits GitLab doesn't have.
	GroupWork
	// GroupKept: never removed.
	GroupKept
)

func (w Worktree) Group() Group {
	switch {
	case w.Safe:
		return GroupSafe
	case w.Kept != "":
		return GroupKept
	case w.Dirty == 0 && w.Unpushed == 0:
		return GroupPushed
	}
	return GroupWork
}

// Status is the worktree's one-line state.
func (w Worktree) Status() string {
	var parts []string
	switch {
	case w.Missing:
		return "directory is gone · prune"
	case w.Kept != "":
		return w.Kept
	case w.MR != nil:
		state := w.MR.State
		if state == "opened" {
			state = "open"
		}
		parts = append(parts, fmt.Sprintf("!%d %s", w.MR.IID, state))
	default:
		parts = append(parts, "no MR")
	}
	if w.Dirty > 0 {
		parts = append(parts, fmt.Sprintf("%d uncommitted", w.Dirty))
	}
	switch {
	case w.Unpushed > 0:
		parts = append(parts, fmt.Sprintf("%d unpushed", w.Unpushed))
	case w.Unpushed < 0:
		parts = append(parts, "never pushed")
	}
	if w.Dirty == 0 && w.Unpushed == 0 {
		parts = append(parts, "clean")
	}
	return strings.Join(parts, " · ")
}

// Owners maps heron-owned worktree paths to a description, and flags the ones
// an agent is working in right now.
type Owners struct {
	Names map[string]string
	Busy  map[string]bool
}

// List reads every worktree of the configured repos. It takes a while: one
// git status per worktree and one GitLab lookup per branch.
func List(ctx context.Context, cfg config.Config, client forge.Forge, owners Owners) ([]Worktree, error) {
	var all []Worktree
	var errs []error
	for project, repo := range cfg.Repos {
		found, err := listRepo(ctx, project, repo, cfg.Worktrees.Keep, client, owners)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", project, err))
		}
		all = append(all, found...)
	}
	slices.SortFunc(all, func(a, b Worktree) int {
		if a.Safe != b.Safe {
			return map[bool]int{true: -1, false: 1}[a.Safe]
		}
		return b.LastCommit.Compare(a.LastCommit)
	})
	return all, errors.Join(errs...)
}

// Local lists the worktrees of the configured repos from git alone, with
// each one's last commit date, newest first. It's quick: nothing asks GitLab
// or reads git status.
func Local(ctx context.Context, cfg config.Config, owners Owners) ([]Worktree, error) {
	var all []Worktree
	var errs []error
	for project, repo := range cfg.Repos {
		trees, err := parseRepo(ctx, project, repo, cfg.Worktrees.Keep, owners)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", project, err))
		}
		all = append(all, trees...)
	}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if date, err := git(ctx, all[i].Path, "log", "-1", "--format=%cI"); err == nil {
				all[i].LastCommit, _ = time.Parse(time.RFC3339, strings.TrimSpace(date))
			}
		}()
	}
	wg.Wait()
	slices.SortFunc(all, func(a, b Worktree) int { return b.LastCommit.Compare(a.LastCommit) })
	return all, errors.Join(errs...)
}

func listRepo(ctx context.Context, project string, repo config.Repo, keepList []string, client forge.Forge, owners Owners) ([]Worktree, error) {
	trees, err := parseRepo(ctx, project, repo, keepList, owners)
	if err != nil {
		return nil, err
	}
	remote := remoteHeads(ctx, config.Expand(repo.Path))

	projectID, idErr := client.ProjectID(ctx, project)
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range trees {
		w := &trees[i]
		if w.Missing {
			w.Safe = true
			continue
		}
		if w.Kept != "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if idErr == nil {
				w.MR = latestMR(ctx, client, projectID, w.Remote)
			}
			inspect(ctx, w, remote[w.Remote], repo.BaseBranch())
			w.Safe = w.Dirty == 0 && w.Unpushed == 0 && w.MR != nil && (w.MR.State == "merged" || w.MR.State == "closed")
		}()
	}
	wg.Wait()
	return trees, idErr
}

func parseRepo(ctx context.Context, project string, repo config.Repo, keepList []string, owners Owners) ([]Worktree, error) {
	dir := config.Expand(repo.Path)
	out, err := git(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	rdDir := filepath.Join(config.DataDir(), "worktrees") + string(filepath.Separator)
	keep := map[string]bool{}
	for _, k := range keepList {
		keep[filepath.Clean(config.Expand(k))] = true
	}
	var trees []Worktree
	main := ""
	for _, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		w := Worktree{Repo: project}
		bare := false
		for _, line := range strings.Split(block, "\n") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				w.Path = value
			case "branch":
				w.Branch = strings.TrimPrefix(value, "refs/heads/")
			case "bare":
				bare = true
			case "prunable":
				w.Missing = true
			}
		}
		if main == "" {
			main = w.Path
		}
		if bare {
			continue
		}
		w.Remote = w.Branch
		if strings.HasPrefix(w.Path, rdDir) {
			for _, prefix := range []string{"heron/", "rd/", "space/"} {
				w.Remote = strings.TrimPrefix(w.Remote, prefix)
			}
		}
		w.Owner = owners.Names[w.Path]
		switch {
		case w.Path == main || w.Path == dir:
			w.Kept = "main checkout"
		case w.Branch == "":
			w.Kept = "detached HEAD"
		case w.Branch == repo.BaseBranch() || w.Branch == "master" || w.Branch == "main" || w.Branch == "stage":
			w.Kept = "on " + w.Branch
		case owners.Busy[w.Path]:
			w.Kept = "heron is using it"
		case keep[w.Path]:
			w.Kept = "on your keep list"
		}
		trees = append(trees, w)
	}
	return trees, nil
}

// inspect fills in uncommitted files, unpushed commits and the last commit date.
func inspect(ctx context.Context, w *Worktree, remoteSHA, base string) {
	status, _ := git(ctx, w.Path, "status", "--porcelain")
	if status = strings.TrimSpace(status); status != "" {
		w.Dirty = len(strings.Split(status, "\n"))
	}
	if date, err := git(ctx, w.Path, "log", "-1", "--format=%cI"); err == nil {
		w.LastCommit, _ = time.Parse(time.RFC3339, strings.TrimSpace(date))
	}
	head, _ := git(ctx, w.Path, "rev-parse", "HEAD")
	head = strings.TrimSpace(head)
	// What GitLab has: the branch, or the commit its MR last saw (the branch
	// is usually deleted once the MR merges).
	pushed := []string{remoteSHA}
	if w.MR != nil {
		pushed = append(pushed, w.MR.SHA)
	}
	for _, sha := range pushed {
		if sha == "" {
			continue
		}
		if sha == head || isAncestor(ctx, w.Path, head, sha) {
			return
		}
	}
	for _, sha := range pushed {
		if sha == "" {
			continue
		}
		if n, err := git(ctx, w.Path, "rev-list", "--count", sha+".."+head); err == nil {
			w.Unpushed, _ = strconv.Atoi(strings.TrimSpace(n))
			return
		}
	}
	w.Unpushed = -1
}

func isAncestor(ctx context.Context, dir, commit, of string) bool {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", commit, of)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// remoteHeads asks GitLab for every branch's commit; empty when it can't.
func remoteHeads(ctx context.Context, dir string) map[string]string {
	heads := map[string]string{}
	out, err := git(ctx, dir, "ls-remote", "--heads", "origin")
	if err != nil {
		return heads
	}
	for _, line := range strings.Split(out, "\n") {
		sha, ref, ok := strings.Cut(line, "\t")
		if ok {
			heads[strings.TrimPrefix(ref, "refs/heads/")] = sha
		}
	}
	return heads
}

func latestMR(ctx context.Context, client forge.Forge, projectID int, branch string) *MR {
	mr, err := client.LatestMRForBranch(ctx, projectID, branch)
	if err != nil || mr == nil {
		return nil
	}
	return &MR{IID: mr.IID, State: mr.State, WebURL: mr.WebURL, SHA: mr.SHA}
}

// Remove deletes a worktree. Its local branch goes too when its MR is merged
// or closed, since the work is in GitLab; otherwise the branch stays, so
// unpushed commits survive. force allows losing uncommitted changes.
func Remove(ctx context.Context, cfg config.Config, w Worktree, force bool) error {
	repo := config.Expand(cfg.Repos[w.Repo].Path)
	if w.Kept != "" {
		return fmt.Errorf("%s is kept: %s", w.Path, w.Kept)
	}
	if w.Missing {
		_, err := git(ctx, repo, "worktree", "prune")
		return err
	}
	if !force {
		// The list may be minutes old; look again before deleting anything.
		if status, err := git(ctx, w.Path, "status", "--porcelain"); err != nil || strings.TrimSpace(status) != "" {
			return fmt.Errorf("%s has uncommitted changes", w.Path)
		}
	}
	args := []string{"worktree", "remove", w.Path}
	if force {
		args = []string{"worktree", "remove", "--force", w.Path}
	}
	if _, err := git(ctx, repo, args...); err != nil {
		return err
	}
	if w.MR != nil && (w.MR.State == "merged" || w.MR.State == "closed") && w.Unpushed == 0 {
		// The list may be minutes old: delete the branch only if the MR still has every commit on it.
		if head, err := git(ctx, repo, "rev-parse", "refs/heads/"+w.Branch); err == nil {
			if head = strings.TrimSpace(head); head == w.MR.SHA || isAncestor(ctx, repo, head, w.MR.SHA) {
				_, _ = git(ctx, repo, "branch", "-D", w.Branch)
			}
		}
	}
	return nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), first)
	}
	return string(out), nil
}

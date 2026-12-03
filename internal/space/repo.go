package space

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/mrberggg/heron/internal/config"
)

// DetectRepo reads a local clone's GitLab project path from its origin remote,
// and its default branch, so it can be added to config.toml.
func DetectRepo(ctx context.Context, host, path string) (string, config.Repo, error) {
	dir := config.Expand(strings.TrimSpace(path))
	if _, err := os.Stat(dir); err != nil {
		return "", config.Repo{}, fmt.Errorf("no directory at %s", dir)
	}
	remote, err := git(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return "", config.Repo{}, fmt.Errorf("%s isn't a git clone with an origin remote", dir)
	}
	project, remoteHost := projectFromRemote(strings.TrimSpace(remote))
	if project == "" || remoteHost != host {
		return "", config.Repo{}, fmt.Errorf("%s's origin isn't on %s", dir, host)
	}
	return project, config.Repo{Path: path, Base: defaultBranch(ctx, dir)}, nil
}

// projectFromRemote parses git@host:group/project.git and https://host/group/project.git.
func projectFromRemote(remote string) (project, host string) {
	if rest, ok := strings.CutPrefix(remote, "git@"); ok {
		host, project, _ = strings.Cut(rest, ":")
	} else if u, err := url.Parse(remote); err == nil {
		host, project = u.Hostname(), strings.TrimPrefix(u.Path, "/")
	}
	return strings.TrimSuffix(project, ".git"), host
}

func defaultBranch(ctx context.Context, dir string) string {
	if ref, err := git(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(strings.TrimSpace(ref), "origin/")
	}
	if out, err := git(ctx, dir, "ls-remote", "--symref", "origin", "HEAD"); err == nil {
		if ref, _, ok := strings.Cut(strings.TrimPrefix(out, "ref: refs/heads/"), "\t"); ok {
			return ref
		}
	}
	return "master"
}

// cloneRoots are where people usually keep their clones.
var cloneRoots = []string{"~/code", "~/src", "~/dev", "~/projects", "~/work", "~/git", "~/repos", "~/Developer", "~"}

// FindClones looks for a clone of each project on host in the usual places,
// two levels deep, and returns the path of the first one found for each.
// Main checkouts win over worktrees.
func FindClones(ctx context.Context, host string, projects []string) map[string]string {
	want := map[string]bool{}
	for _, p := range projects {
		want[p] = true
	}
	found, worktree := map[string]string{}, map[string]string{}
	seen := map[string]bool{}
	var visit func(dir string, depth int)
	visit = func(dir string, depth int) {
		if seen[dir] || len(found) == len(want) {
			return
		}
		seen[dir] = true
		if info, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			remote, err := git(ctx, dir, "remote", "get-url", "origin")
			project, remoteHost := projectFromRemote(strings.TrimSpace(remote))
			switch {
			case err != nil || remoteHost != host || !want[project] || found[project] != "":
			case info.IsDir():
				found[project] = dir
			case worktree[project] == "":
				worktree[project] = dir
			}
			return
		}
		if depth == 0 {
			return
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				visit(filepath.Join(dir, e.Name()), depth-1)
			}
		}
	}
	for _, root := range cloneRoots {
		depth := 2
		if root == "~" {
			depth = 1
		}
		visit(config.Expand(root), depth)
	}
	for project, dir := range worktree {
		if found[project] == "" {
			found[project] = dir
		}
	}
	home, _ := os.UserHomeDir()
	for project, dir := range found {
		if rest, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
			found[project] = "~/" + rest
		}
	}
	return found
}

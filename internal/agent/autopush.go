package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// maxAutoConflicts is how many hand-merged files a rebase may have and still push unattended.
	maxAutoConflicts = 3
	// UndoWindow is how long an automatic push can be undone.
	UndoWindow = 24 * time.Hour
)

// Lockfiles and generated files are regenerated rather than hand-merged, so
// their conflicts don't need a human.
var regeneratedNames = []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock", "poetry.lock", "Pipfile.lock", "uv.lock", "go.sum", "Gemfile.lock", "composer.lock"}

func regenerated(path string) bool {
	return slices.Contains(regeneratedNames, filepath.Base(path)) ||
		strings.Contains(path, "styled-system/") || strings.Contains(path, "__generated__/") || strings.HasSuffix(path, ".snap")
}

// autoPushVerdict decides whether a rebase-only run can be pushed without
// asking. When it can't, why says what needs the human's eyes.
func autoPushVerdict(ctx context.Context, run Run, report *Report, originalCommits int, dirty bool) (ok bool, why string) {
	failed := slices.ContainsFunc(report.Checks, func(c Check) bool { return !c.Passed })
	var merged []string
	for _, f := range run.Conflicts {
		if !regenerated(f) {
			merged = append(merged, f)
		}
	}
	switch {
	case dirty:
		return false, "the agent left uncommitted changes"
	case run.Commits != originalCommits:
		return false, fmt.Sprintf("the branch had %d commits and now has %d: the agent changed more than the rebase", originalCommits, run.Commits)
	case report.Risk == "high":
		return false, "the agent flagged it: " + strings.Join(report.RiskReasons, "; ")
	case failed:
		return false, "a check failed"
	case len(run.Conflicts) == 0:
		return true, "rebased cleanly"
	case len(report.Checks) == 0:
		return false, "no checks ran after resolving the conflicts"
	case len(merged) > maxAutoConflicts:
		return false, fmt.Sprintf("conflicts in %d files is more than heron resolves unattended", len(merged))
	}
	if lost := lostTargetChanges(ctx, run, merged); lost != "" {
		return false, lost
	}
	if len(merged) == 0 {
		return true, "only lockfiles or generated files conflicted"
	}
	return true, fmt.Sprintf("resolved %d small conflict%s with %s's changes kept", len(merged), plural(len(merged)), run.Target)
}

// lostTargetChanges checks each hand-merged file for lines the target branch
// added that didn't survive, or removed that came back, beyond what the MR
// itself changed. It describes the first one, or returns "".
func lostTargetChanges(ctx context.Context, run Run, files []string) string {
	for _, f := range files {
		targetAdded, targetRemoved := diffLines(ctx, run.Worktree, run.OldBase, run.NewBase, f)
		mrAdded, mrRemoved := diffLines(ctx, run.Worktree, run.OldBase, run.BaseSHA, f)
		before := lineCounts(show(ctx, run.Worktree, run.NewBase, f))
		after := lineCounts(show(ctx, run.Worktree, "HEAD", f))
		expected := func(line string) int { return before[line] + mrAdded[line] - mrRemoved[line] }
		for line := range targetAdded {
			if after[line] < expected(line) {
				return fmt.Sprintf("%s added a line to %s that's gone after the merge: %s", run.Target, f, line)
			}
		}
		for line := range targetRemoved {
			if after[line] > expected(line) {
				return fmt.Sprintf("%s removed a line from %s that came back after the merge: %s", run.Target, f, line)
			}
		}
	}
	return ""
}

// meaningful skips lines too generic to compare, like braces and blank lines.
func meaningful(line string) (string, bool) {
	line = strings.TrimSpace(line)
	return line, len(line) >= 4
}

func diffLines(ctx context.Context, dir, from, to, file string) (added, removed map[string]int) {
	added, removed = map[string]int{}, map[string]int{}
	out, _ := git(ctx, dir, "diff", "-U0", "--no-color", from, to, "--", file)
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			if line, ok := meaningful(l[1:]); ok {
				added[line]++
			}
		case strings.HasPrefix(l, "-"):
			if line, ok := meaningful(l[1:]); ok {
				removed[line]++
			}
		}
	}
	return added, removed
}

func show(ctx context.Context, dir, rev, file string) string {
	out, _ := git(ctx, dir, "show", rev+":"+file)
	return out
}

func lineCounts(text string) map[string]int {
	counts := map[string]int{}
	for _, l := range strings.Split(text, "\n") {
		if line, ok := meaningful(l); ok {
			counts[line]++
		}
	}
	return counts
}

func countCommits(ctx context.Context, dir, from, to string) int {
	out, _ := git(ctx, dir, "rev-list", "--count", from+".."+to)
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

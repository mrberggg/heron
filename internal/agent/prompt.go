package agent

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/pilot"
)

// reportSchema is the structured result every agent run must end with.
const reportSchema = `{
  "type": "object",
  "properties": {
    "summary": {"type": "string", "description": "What you changed and why, in 2-4 sentences a reviewer can skim."},
    "risk": {"type": "string", "enum": ["low", "high"]},
    "riskReasons": {"type": "array", "items": {"type": "string"}},
    "threads": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id": {"type": "string"},
          "action": {"type": "string", "enum": ["fixed", "declined", "question"]},
          "reply": {"type": "string"}
        },
        "required": ["id", "action", "reply"]
      }
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {"command": {"type": "string"}, "passed": {"type": "boolean"}},
        "required": ["command", "passed"]
      }
    }
  },
  "required": ["summary", "risk", "riskReasons", "threads", "checks"]
}`

type FailedJob struct {
	Name, Stage, Trace string
}

func buildPrompt(mr pilot.MR, worktree string, jobs []FailedJob, conflicts []string, merging bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are addressing feedback on a GitLab merge request, in a git worktree checked out on the MR's branch. A human reviews everything you do before anything is pushed.\n\n")
	fmt.Fprintf(&b, "MR: %s: %s\nBranch: %s → %s\nWorktree: %s\n\n", mr.Ref(), mr.Title, mr.SourceBranch, mr.TargetBranch, worktree)

	if len(conflicts) > 0 && merging {
		fmt.Fprintf(&b, "## Finish merging %s in\n\nThis MR is stacked: other MRs build on its branch, so it's updated by merging origin/%s in, never by rebasing. The merge stopped on conflicts in:\n\n", mr.TargetBranch, mr.TargetBranch)
		for _, f := range conflicts {
			fmt.Fprintf(&b, "- %s\n", f)
		}
		b.WriteString("\nResolve each conflict so both sides' intent survives: keep what the target branch changed and this MR's change with it. Then `git add` the files and run `git commit --no-edit` to finish the merge. Don't abort it, don't rebase, and add any fix-up as a new commit after the merge commit.\n\n")
	} else if len(conflicts) > 0 {
		fmt.Fprintf(&b, "## Finish the rebase onto %s\n\nA rebase of this branch onto origin/%s is in progress and stopped on conflicts in:\n\n", mr.TargetBranch, mr.TargetBranch)
		for _, f := range conflicts {
			fmt.Fprintf(&b, "- %s\n", f)
		}
		b.WriteString("\nResolve each conflict so both sides' intent survives: keep what the target branch changed and reapply this MR's change on top. Then `git add` the files and run `GIT_EDITOR=true git rebase --continue`, repeating until the rebase finishes. Don't abort the rebase, don't squash or reorder commits, and add any fix-up as a new commit after the rebase completes.\n\n")
	}
	if len(mr.Threads) > 0 {
		b.WriteString("## Open review threads\n\n")
		for _, t := range mr.Threads {
			where := ""
			if t.Path != "" {
				where = fmt.Sprintf(" at %s:%d", t.Path, t.Line)
			}
			fmt.Fprintf(&b, "### Thread %s, from %s%s\n\n%s\n\n", t.ID, t.Author, where, t.Body)
		}
	}
	for _, check := range mr.Flagged() {
		fmt.Fprintf(&b, "## %s\n\nThe %s comment on the MR flags it: %s\n\n", check.Name, check.Name, check.Sentence())
		if len(check.Lines) > 0 {
			b.WriteString("```\n")
			for i, l := range check.Lines {
				if i == 20 {
					fmt.Fprintf(&b, "... and %d more\n", len(check.Lines)-i)
					break
				}
				b.WriteString(l.Text + "\n")
			}
			b.WriteString("```\n\n")
		}
		fix := check.Fix
		if fix == "" {
			fix = "Fix what this MR did to set it off. If that can't reasonably be avoided, change nothing for it, explain why in the summary and mark the run high risk."
		}
		b.WriteString(fix + "\n\n")
	}
	if len(jobs) > 0 {
		b.WriteString("## Failed pipeline jobs\n\n")
		for _, j := range jobs {
			fmt.Fprintf(&b, "### %s (%s), end of its log\n\n```\n%s\n```\n\n", j.Name, j.Stage, j.Trace)
		}
		b.WriteString("If a failure is unrelated to this MR's changes or looks flaky (timeouts, network, infrastructure, a test that fails on the target branch too), don't change code for it: say so in the summary and mark the run high risk so the human can retry the job.\n\n")
	}

	b.WriteString(`## How to work

- This worktree is fresh: if the repo's dependencies aren't installed here yet, install them with its package manager before running checks.
- Follow the repository's CLAUDE.md and conventions. Read the surrounding code before changing it.
- Make the smallest change that addresses each thread or fixes each failing job. Don't refactor or touch unrelated code.
- If a thread asks for something you think is wrong, unclear or out of scope, don't change code for it: mark it "declined" or "question" and explain why in its reply.
- Run the checks this repo uses for what you touched (formatting, lint, types, the relevant tests) and fix anything you broke.
- Work only in this worktree. You may read other directories, but don't change files, branches or state anywhere else.
- Commit your work on this branch with a message in the repo's style. Don't push, start a rebase, force anything or post to GitLab: that happens only after the human approves.

## Report

- summary: what you changed, in 2-4 sentences.
- threads: one entry per thread above, with its id, your action, and the reply to post on GitLab. Write replies in the first person, briefly, saying what changed or why not.
- risk: "high" if you weren't sure how to combine both sides of a merge conflict, changed code beyond what the threads or jobs point at, deleted or weakened tests, touched schemas, migrations, public APIs, auth, payments or config, made a large change, left a check failing, or are unsure. Name each reason in riskReasons. Otherwise "low".
- checks: every check command you ran and whether it passed.
`)
	return b.String()
}

// traceTail keeps the end of a job log, where failures usually are.
func traceTail(trace string, lines int) string {
	all := strings.Split(strings.TrimRight(trace, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return ansi.Strip(strings.Join(all, "\n"))
}

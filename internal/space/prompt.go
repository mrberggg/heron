package space

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mrberggg/heron/internal/config"
)

// planSchema is every planning turn's result.
func planSchema(repos []string) string {
	enum, _ := json.Marshal(append(repos, ""))
	return `{
  "type": "object",
  "properties": {
    "reply": {"type": "string", "description": "Your message to the user: what you found, the plan in a sentence, and any question. Plain text, no markdown headings."},
    "title": {"type": "string", "description": "Short imperative title for the change, without the ticket key."},
    "ticket": {"type": "string", "description": "The Jira key, or empty when there is none."},
    "repo": {"type": "string", "enum": ` + string(enum) + `, "description": "The repository the work belongs in, or empty while unsure."},
    "branch": {"type": "string", "description": "Branch name: TICKET-short-slug, or short-slug when there's no ticket. Empty while unsure."},
    "plan": {"type": "array", "items": {"type": "string"}, "description": "3-6 concrete steps, the last one running the checks."},
    "ready": {"type": "boolean", "description": "True when the plan has no open questions and you could start."}
  },
  "required": ["reply", "title", "ticket", "repo", "branch", "plan", "ready"]
}`
}

type planResult struct {
	Reply  string   `json:"reply"`
	Title  string   `json:"title"`
	Ticket string   `json:"ticket"`
	Repo   string   `json:"repo"`
	Branch string   `json:"branch"`
	Plan   []string `json:"plan"`
	Ready  bool     `json:"ready"`
}

// workSchema is every working turn's result.
const workSchema = `{
  "type": "object",
  "properties": {
    "status": {"type": "string", "enum": ["done", "question"]},
    "reply": {"type": "string", "description": "done: what you changed and how you checked it, in 2-4 sentences. question: the decision you need, with the options."},
    "suggestion": {"type": "string", "description": "question only: the option you'd pick, phrased as the user's answer. Empty otherwise."},
    "plan": {
      "type": "array",
      "items": {"type": "object", "properties": {"step": {"type": "string"}, "done": {"type": "boolean"}}, "required": ["step", "done"]}
    }
  },
  "required": ["status", "reply", "suggestion", "plan"]
}`

type workResult struct {
	Status     string `json:"status"`
	Reply      string `json:"reply"`
	Suggestion string `json:"suggestion"`
	Plan       []Step `json:"plan"`
}

// prepSchema is the result of getting a space ready to push.
const prepSchema = `{
  "type": "object",
  "properties": {
    "checks": {
      "type": "array",
      "items": {"type": "object", "properties": {"command": {"type": "string"}, "passed": {"type": "boolean"}}, "required": ["command", "passed"]}
    },
    "title": {"type": "string", "description": "MR title in the repo's convention, e.g. feat(ABC-123): show offers in the preview."},
    "description": {"type": "string", "description": "MR description in markdown: what changed and why, how it was tested, and the ticket key."}
  },
  "required": ["checks", "title", "description"]
}`

const prepPrompt = `Get this branch ready to push. Don't push.

1. Run the repo's pre-push checklist from its CLAUDE.md for every package you changed, one check at a time in the order it gives. Fix what fails and commit the fixes; if a fix changes code, rerun formatting.
2. Make sure everything is committed and the working tree is clean.
3. Draft the merge request: a title in the repo's convention, and a short markdown description covering what changed and why, how it was tested, and the ticket key if there is one.

Report every check command you ran last, and whether it passed in its final run.`

// agentConfig is the profile's agent config directory, which guide paths can name.
func agentConfig(profile config.Profile) string {
	if profile.ConfigDir != "" {
		return config.Expand(profile.ConfigDir)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

func planPrompt(cfg config.Config, profile config.Profile, repo, first string) string {
	var b strings.Builder
	b.WriteString("You are planning a code change with the user in a chat. Nothing is built yet: read code and tickets, but don't edit any files. The user will press a key to create a worktree once the plan is right, and an agent will build it there.\n\n")
	b.WriteString("Repositories (local clones you can read):\n")
	for project, repo := range cfg.Repos {
		fmt.Fprintf(&b, "- %s at %s, new work branches off %s\n", project, config.Expand(repo.Path), repo.BaseBranch())
	}
	b.WriteString("\nHow to plan:\n")
	if cfg.Tracker.On() {
		fmt.Fprintf(&b, "- If the user gives a %s ticket key or URL, %s. If you can't, say so and ask the user to paste the ticket's details.\n", cfg.Tracker.Name(), cfg.Tracker.HowToRead())
	} else {
		b.WriteString("- If the user gives a ticket key, ask them to paste the ticket's details: you can't read the tracker.\n")
	}
	b.WriteString(`- If there's no ticket, ask once whether there is one; if not, plan from the description and leave ticket empty.
- Pick the repository from the ticket and the code, and look at the code you'd change so the plan names real files and components.
- Branch names: TICKET-short-slug (e.g. ABC-123-offer-preview), or short-slug without a ticket.
- Ask about anything the ticket leaves open that changes what you'd build. Set ready only when nothing is open.
- Keep replies short: the user reads them in a terminal.
`)
	for _, project := range slices.Sorted(maps.Keys(cfg.Repos)) {
		if guide := config.Guide(cfg.Repos[project].PlanGuide, agentConfig(profile)); guide != "" {
			fmt.Fprintf(&b, "- When the change is in %s, plan the way %s describes, but write nothing to disk and keep the result to this chat.\n", project, guide)
		}
	}
	if repo != "" {
		fmt.Fprintf(&b, "\nThe user picked %s for this change: plan in it unless they say otherwise.\n", repo)
	}
	fmt.Fprintf(&b, "\nThe user's first message:\n\n%s\n", first)
	return b.String()
}

func workPrompt(s Space, cfg config.Config, profile config.Profile) string {
	var b strings.Builder
	switch {
	case s.FromMR():
		fmt.Fprintf(&b, "You are continuing work on merge request !%d in a git worktree on its branch %s (target %s). Its earlier commits are already pushed; the user says below what to change. A human reviews everything before anything is pushed.\n\n", s.MRIID, s.Branch, s.Base)
	case s.Adopted:
		fmt.Fprintf(&b, "You are working in the user's own git worktree on branch %s (base %s). It may already hold their commits and uncommitted changes: build on them, don't discard them. A human reviews everything before anything is pushed.\n\n", s.Branch, s.Base)
	default:
		fmt.Fprintf(&b, "You are building a change in a fresh git worktree, on branch %s off origin/%s. A human reviews everything before anything is pushed.\n\n", s.Branch, s.Base)
	}
	fmt.Fprintf(&b, "Title: %s\n", s.Title)
	switch {
	case s.Ticket != "" && cfg.Tracker.On():
		fmt.Fprintf(&b, "%s ticket: %s (%s)\n", cfg.Tracker.Name(), s.Ticket, cfg.Tracker.HowToRead())
	case s.Ticket != "":
		fmt.Fprintf(&b, "Ticket: %s\n", s.Ticket)
	}
	fmt.Fprintf(&b, "Worktree: %s\n\n", s.Worktree)
	if len(s.Plan) > 0 {
		b.WriteString("## Agreed plan\n\n")
		for i, step := range s.Plan {
			fmt.Fprintf(&b, "%d. %s\n", i+1, step.Step)
		}
		b.WriteString("\n")
	}
	b.WriteString("## The chat\n\n")
	for _, m := range s.Messages {
		fmt.Fprintf(&b, "%s: %s\n\n", m.Who, m.Text)
	}
	b.WriteString(`## How to work

- Install the repo's dependencies with its package manager before running checks if they aren't installed.
- Follow the repository's CLAUDE.md and conventions. Read the surrounding code before changing it. Don't widen scope beyond the plan.
- Run the checks the repo's CLAUDE.md lists for what you touched (formatting, lint, types, the relevant tests) and fix what you broke.
- Commit as you go, with messages in the repo's style (e.g. feat(TICKET): ...).
- Work only in this worktree. Don't push, rebase, force anything, or post to GitLab or Jira.
- When a decision isn't yours to make (product behaviour, removing something, a choice the plan didn't settle), stop and ask: finish with status "question". Don't guess.
`)
	if guide := config.Guide(cfg.Repos[s.Repo].CodeGuide, agentConfig(profile)); guide != "" {
		fmt.Fprintf(&b, "- Code the way %s describes. heron handles pushing, the MR and the ticket, so skip any of its steps about those or about saving state.\n", guide)
	}
	b.WriteString("\nFinish with status \"done\" when the plan is built and checks pass, and report each plan step's state.\n")
	return b.String()
}

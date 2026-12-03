# heron

`heron` is a terminal dashboard for your open GitLab merge requests. It groups them by what you do next (your move, ready, waiting), shows the one reason each MR is where it is, notifies you when something changes, and merges from the keyboard.

## Install

```sh
make install        # builds heron into ~/.local/bin
heron               # first run writes ~/.config/heron/config.toml
```

Needs Go 1.24+, Claude Code, and a GitLab token from `GITLAB_TOKEN` or `glab auth login`. Your GitLab user comes from the token, and a fresh config starts on the host glab is logged in to.

### Starting from a team config

A team can share one config file with its GitLab host, tracker, review bots, comment checks, and repos with their base branches and guides. `heron init team.toml` copies it into `~/.config/heron/config.toml`, points each repo at your clone (it looks two levels deep in `~/code`, `~/src`, `~/Developer` and similar), and leaves out repos you don't have. Make one from your own config by blanking the personal parts: accounts, clone paths and the never-sweep list.

## How it runs

Like tmux, heron is two processes. `heron` opens the dashboard and starts a background daemon if one isn't running; the daemon polls GitLab, sends notifications and runs agents. `q` detaches the dashboard and leaves the daemon working, so agents keep going and you can reattach with `heron` from any terminal.

- `heron stop` ends the daemon. It refuses while agents are working; `heron stop --force` kills them.
- After `make install`, the next `heron` replaces an idle daemon with the new build. If agents are working, the header says the daemon is an older build until you stop it.
- Coming from rd: your config moves to `~/.config/heron/` on first run, and an existing `~/.mr-pilot` stays the data directory (git has its worktrees registered there). A running rd daemon is replaced like any older build once its agents are idle.
- It polls every `poll_seconds` (2 minutes) while a dashboard is open or an agent is working, and every 5 minutes otherwise. MRs nobody touched since the last poll only get their pipeline and merge status read again, with a full read every fifth poll; merged MRs stop being checked once they're live. Opening the dashboard refreshes right away if the data is older than a poll.
- An MR nobody has pushed to, commented on or approved in `[board] park_after_days` (14) is parked: it moves to a PARKED column (`D` shows it), stops notifying, and gets at most one automatic rebase a day and no other automatic agents. heron's own rebases and bot comments don't count as activity; any push, comment or approval from a person brings it back.
- At most `auto_per_day` agents (15) start on their own in a day; past that, new feedback waits.
- The daemon logs to `~/.heron/daemon.log`. `HERON_HOME` points heron at a different data directory, e.g. to try a build without touching your real one.

## Configure

`,` opens settings: Claude accounts (sign in, the default for agents, and which one each repo uses), repos (add by path, base branch, remove), agents, spaces and worktrees, integrations and thresholds. A first launch opens it so you can sign in and add your repos.

Settings live in `~/.config/heron/config.toml`. heron rewrites the file when you save in the app, with a comment on every setting; editing it by hand works too, but your own comments don't survive the next save from heron. What the app remembers for itself (the default account, per-repo accounts, the last snapshot) lives in `~/.heron/`.

Integrations are off until you set them:

- **Task tracker**: Jira, Linear or GitHub Issues, and its site (the Atlassian cloud id, Linear workspace, or owner/repo). heron never calls the tracker itself: it tells agents which one, and they read tickets through their own Claude connector or CLI, so authorize that connector in Claude Code (`/mcp`) under each account agents run as.
- **Review bots**: any number, like Greptile or CodeRabbit (both fill themselves in when added by name), each with its GitLab user, the comment that asks it for a review, and optionally a pattern for its score. With none, heron hides the bot scores, `g`, and the ship sheet's review option.

Each Claude account is a separate Claude Code config directory, so agents can run under different orgs. heron works on macOS and Linux (notifications use `notify-send` there).

## Using it

`v` switches between the grouped list and the board; the detail pane beside both shows the selected MR's reason, what's off, its top thread and the keys that act on it. `enter` opens a full-screen focus with every thread. `?` lists every key.

`H` and `L` (or `shift+tab` and `tab`) move between Board (your MRs), Dev (spaces) and Review (other people's MRs). `R` refreshes. Review holds open MRs where you're a reviewer, or that you commented on or approved in the last 30 days:

- **To review**: you haven't left a note or approved yet.
- **Back to you**: the author pushed after your last note or approval, or replied in an open thread you're in.
- **Reviewed**: nothing new since you looked. Hidden until you press `D`.

A new review request, or an MR coming back to you, sends a notification. The Review tab's header count is To review plus Back to you, without drafts.

## Stacks

An MR that targets another MR's branch, or that other MRs build on, is in a stack. On the Board a stack is one card, drawn as a pile, in the column of its most urgent MR: the stack's name and counts ("8 MRs · 1 your move · 7 waiting"), then its MRs as a tree, each indented under the one it builds on. `j`/`k` move through them like any cards, every MR key works on the selected one, and the list view (`v`) shows the same tree.

heron never rebases or force-pushes a stacked MR, since rewriting it breaks the MRs above. When one conflicts with its target, heron notes it instead of starting an agent, so a parent moving doesn't set off every child. `a` then merges the target in (`git merge origin/<target>`, conflicts resolved by the agent) and, once you approve, pushes it as a normal fast-forward.

## Merged

The Merged tab follows your MRs after they merge, until they're live: FAILED (the pipeline on the target branch, or a production deploy, failed), ROLLING OUT (pipeline running, waiting for a deploy, or for someone to run a manual one) and LIVE. "Live" means a production-tier GitLab environment's newest successful deployment includes the merge commit; a project without production environments is live once the pipeline passes. Live MRs move to EARLIER after a day; `D` shows them, with 30 days of history, and `/` searches it. heron notifies you when a merged MR fails or goes live.

`r` opens a revert MR: a new branch off the target with GitLab's revert of the merge commit (or the squashed commit), assigned to you. It never merges the revert. An MR fast-forwarded without squashing has no single commit to revert, so heron says so.

## Dev spaces

The Dev tab is where work starts, before it's an MR. Each space is one change.

- `n` asks which repo the change is for: "let the agent pick" (the default), one from config.toml, "open a worktree…", "an epic…" (see Epics), or "add a repo…" (give a clone's path; heron reads its GitLab project and default branch and appends it to config.toml).
- "Open a worktree…" lists your own worktrees of the configured repos, newest commit first; type to filter. The space works in that worktree as it is, commits and uncommitted changes included, and pushes to the branch's open MR if it has one. It picks up your newest interactive Claude session in that worktree (headless runs are skipped): `ctrl+o` resumes it, and the agent continues it. The chat opens with the last few exchanges from it, dimmed under "from your Claude Code session". heron never removes an adopted worktree: closing the space (`X`) leaves it and its branch alone, and the ship sheet doesn't tick "remove the worktree".
- Then you chat. Give a Jira key or describe the change; the agent reads the ticket and code, and proposes a branch name and plan. It asks before planning around anything the ticket leaves open. Planning never edits files.
- `ctrl+s` creates a worktree under `~/.heron/worktrees`, on the branch off the repo's `base`, and the agent builds the plan there. It commits but never pushes. `ctrl+p` parks a chat for later.
- Spaces sit in Needs you, Working, Ready to ship or Parked. When the agent needs a decision it asks; `ctrl+y` takes its suggestion. `d` shows the diff, `X` discards the space, its worktree and its unpushed branch.
- The chat's input is the band at the bottom addressed "To the agent": each message is a background turn heron runs and reads back, and you're notified when it's done. The side panel names the session; `ctrl+d` shows the diff.
- `o` (`ctrl+o` in a chat) jumps in: heron hands the terminal to the space's own Claude session, in its worktree and account, and comes back when you quit it. What you said there is added to the chat.
- `ctrl+d`/`ctrl+u` scroll a diff half a page, `ctrl+f`/`ctrl+b` a page, `gg`/`G` jump to the top and bottom.
- The coding agent is a setting (`[agents] cli`). Claude Code is the only one so far; heron talks to it through one interface, so another CLI can be added beside it.
- `s` ships. The agent first runs the repo's pre-push checklist, fixing and committing what fails, and drafts the MR title and description. The sheet shows the checks; `e` edits the title, `g`, `w` and `t` toggle the bot reviews, removing the worktree, and draft. `y` pushes the branch (never forced), opens the MR assigned to you, asks the review bots, removes the worktree, and the MR moves to the Board.
- `w` on any Board card sends that MR back to Dev: a space on its branch (checked out as `space/<branch>`, so it works even if you have the branch open elsewhere). Say what to change; shipping pushes to the MR's branch, fast-forward only, instead of opening a new MR. `b` (`ctrl+b` in its chat) sends it back to the Board without pushing: the space and its worktree go, the MR stays as it was, and heron asks first if that would drop unpushed work.
- Agents read Jira through the claude.ai Atlassian connector. Without it, paste the ticket into the chat.
- A repo can name guides for agents: `plan_guide` and `code_guide` under `[repos."group/project"]` are documents they follow when planning or coding there (a team's procedure, a plugin's reference docs). `{agent_config}` in a path is the agent account's config directory. heron still owns pushing, the MR and the ticket.

## Epics

An epic is a bigger piece of work done the way you'd do it in Claude Code: one conversation, many MRs. On Dev it's one card; each MR it produces is a part.

- `n` → "An epic…" asks which repo it starts in, then its key and title (`RWD-5060 Offer condition helpers`, or a short name like `offer-conditions` when there's no ticket). heron makes the epic's home, a detached checkout of the repo's base that never gets an MR, and opens Claude there.
- Branch names are the source of truth: a part is any worktree, open MR or merged MR whose branch starts with the key and a dash (`RWD-5060-shipping-zones`). heron rereads them every 20 seconds, so parts made by the epic's Claude, its subagents, or before heron knew about the epic all show up. What a part builds on comes from its MR's target, or from git's record of the branch it was cut from.
- When heron opens the epic's session it fixes the session ID, adds the other configured clones, tells Claude the branch rule and which parts are in review, and adds a hook for that session only that turns away a new branch not named after the key, telling Claude the name to use instead.
- The card lists the parts as a tree, grouped by repo, each indented under the part it builds on. `j`/`k` select a part; the pane shows its branch, what it builds on, its MR and worktree. `enter` jumps into the epic's Claude, `o` into the selected part's worktree.
- `s` sends a part to the Board through the usual ship sheet: checks, a plain push, and an MR against what it builds on (or marks its draft MR ready), noting the epic in the description. Send parts one at a time as they're done; a part waits for the part it builds on to be sent first. Before it's sent, an epic's draft MR stays off the Board.
- When the part a waiting part builds on changes, `m` merges it in (never a rebase) and backs out on a conflict. Sent parts are the Board's: reviews, CI and stack merges happen there, and auto agents never start on an epic's MRs by themselves. `e` on a Board card opens its epic.
- An epic sits in Needs you when a part needs a merge, Working while a part's files or the conversation changed in the last few minutes, Ready to ship when a part has commits to send, and the quiet column when everything is on the Board or nothing happened for a day. When every part has merged and the epic has been quiet for a day, heron removes the home and the epic; the home is never force-removed, so files left in it keep it in place. `X` closes it sooner; the parts' worktrees, branches and MRs stay.

## Comment checks

Some pipelines post a report on each MR and keep it updated: bundle size, coverage, performance budgets. A `[[comment_checks]]` entry teaches heron to read one: `marker` is text only that comment has, each line matching `measure` gives a number (its first group), and the MR moves to Your move when one number reaches `max`, they add up to `total`, or a line matches `flag`. `fix` tells the agent what to do about it. For example:

```toml
[[comment_checks]]
name = "Bundle size"
marker = "<!-- bundle-size -->"
measure = '\(\+(\d+) KB'
unit = "KB"
max = 10
total = 15
flag = 'over (?:its|their) budget'
fix = "Find what this MR added to the bundles and cut it."
```

The thresholds also show in Settings.

## Look

Settings → Look → Theme (`[ui] theme`) picks the colors: `auto` (light or dark from the terminal's background), `terminal` (the terminal's own 16 colors, so heron follows whatever theme it has), or a Catppuccin flavor (`catppuccin-latte`, `-frappe`, `-macchiato`, `-mocha`). It switches as soon as you change it.

## Worktrees

heron cleans up after itself: once an MR merges or closes, the worktrees its agents and spaces made for it are removed, as long as nothing in them is uncommitted or unpushed.

For everything else, `W` opens the sweep (or run `heron clean`). It lists every worktree of the configured repos, yours included, grouped as:

- **Safe to remove**: the MR is merged or closed, and nothing is uncommitted or unpushed. These start selected.
- **All on GitLab**: clean and pushed, but the MR is still open or there isn't one.
- **Has work**: uncommitted changes (lost on removal, so heron asks first) or commits GitLab doesn't have (the branch is kept, so they survive).
- **Kept**: main checkouts, base branches, and worktrees an agent is working in. Never removed.

`space` selects, `a` selects every safe one, `x` removes the selection. `heron clean --yes` removes the safe ones without the screen. A removed worktree's local branch is deleted only when its MR is merged or closed.

Spaces that go a week without changes park themselves, keeping their worktree and chat; opening one brings it back.

## Agents

Press `a` on an MR in Your move to hand it to a Claude Code agent. It works on the open threads, a failing pipeline, or a comment check that flags it, in its own worktree under `~/.heron/worktrees`, on a local `heron/<branch>` branch.

- Agents run headless in auto permission mode under the repo's Claude profile. They may edit, run checks and commit; `git push`, `glab`, `gh` and `curl` are denied.
- Rebases can push without asking (`auto_rebase`, on by default): clean ones, conflicts only in lockfiles or generated files, or up to 3 hand-merged files when checks pass and a line-by-line check finds none of the target branch's changes dropped or reverted. Anything else asks, with the reason. `u` undoes an automatic push for a day (force-push back, refused if anyone pushed since).
- When one finishes, the MR shows "review" in the Agents group with the agent's summary, risk and the replies it wants to post. `d` shows the diff, `n` discards it.
- `y` pushes (fast-forward only, refused if the branch moved since the agent started), posts the thread replies, and asks the review bots again when the agent worked on their feedback. Nothing reaches GitLab before that.
- heron won't start an agent under a profile signed in to a different org than its label.

## Commands

While the dashboard runs, other processes can drive it over `~/.heron/heron.sock`:

```sh
heron status [--json]     # MRs that aren't drafts
heron refresh
heron merge 38053 --yes   # also accepts !38053 or project!38053
heron review 38053        # ask the review bots to review again
heron revert 38053 --yes  # open an MR reverting a merged one
```

`heron status` falls back to the last saved snapshot when the dashboard isn't running.

## From your phone

Start a Remote Control session in this directory and open it from the Claude mobile app:

```sh
cd ~/code/heron && claude --remote-control heron
```

The `heron` skill in `.claude/skills/` teaches that session the commands above, so you can ask "what needs me?" or "merge !38053".

## License

MIT. See [LICENSE](LICENSE).

package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Save writes the config with a comment on every setting, so the file stays
// readable whether it was last changed in heron or by hand.
func Save(cfg Config) error { return SaveTo(ConfigPath(), cfg) }

// SaveTo writes a config file anywhere, such as a shared one for a team.
func SaveTo(path string, cfg Config) error {
	cfg = withDefaults(cfg)
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := tomlQuote
	// lit keeps regular expressions readable: TOML literal strings take backslashes as they are.
	lit := func(s string) string {
		if strings.ContainsAny(s, "'\n") {
			return q(s)
		}
		return "'" + s + "'"
	}

	line("# heron settings. Change them in heron (,) or here; heron rewrites this file when you save")
	line("# in the app, keeping these comments but not any of your own.")
	line("")
	line("# The GitLab instance, and how often to poll it.")
	line("gitlab_host = %s", q(cfg.GitLabHost))
	line("poll_seconds = %d", cfg.PollSeconds)
	line("")
	line("# Claude Code accounts agents can run under. config_dir is the account's Claude")
	line("# config directory; leave it out to use ~/.claude.")
	for _, p := range cfg.Profiles {
		line("[[profiles]]")
		line("id = %s", q(p.ID))
		line("label = %s", q(p.Label))
		if p.ConfigDir != "" {
			line("config_dir = %s", q(p.ConfigDir))
		}
		line("")
	}
	line("# Local clones, keyed by GitLab project path. Projects without one are view-only.")
	line("# base is the branch new Dev spaces start from. plan_guide and code_guide are")
	line("# documents agents follow when planning or coding in the repo; {agent_config} in")
	line("# a path is the agent account's config directory.")
	for _, project := range slices.Sorted(maps.Keys(cfg.Repos)) {
		repo := cfg.Repos[project]
		line("[repos.%s]", q(project))
		line("path = %s", q(repo.Path))
		line("base = %s", q(repo.BaseBranch()))
		if repo.PlanGuide != "" {
			line("plan_guide = %s", q(repo.PlanGuide))
		}
		if repo.CodeGuide != "" {
			line("code_guide = %s", q(repo.CodeGuide))
		}
		line("")
	}
	line("[agents]")
	line("# The coding agent CLI agents and spaces run: %s.", strings.Join(CoderKinds, ", "))
	line("cli = %s", q(cfg.Agents.CLI))
	line("# Start agents on their own when new feedback lands (A pauses this for now).")
	line("auto = %t", cfg.Agents.AutoOn())
	line("# Push rebases without asking when they're safe: clean ones, lockfile-only")
	line("# conflicts, or up to 3 small conflicts where checks pass and nothing from the")
	line("# target branch went missing. u undoes one for a day.")
	line("auto_rebase = %t", cfg.Agents.AutoRebaseOn())
	line("# Automatic runs on feedback only from review bots, per MR per day.")
	line("bot_rounds = %d", cfg.Agents.BotRounds)
	line("# The most agents heron starts on its own in a day, across all MRs.")
	line("auto_per_day = %d", cfg.Agents.AutoPerDay)
	line("")
	line("[board]")
	line("# Park an MR nobody has pushed to, commented on or approved in this many days:")
	line("# it leaves Your move, stops notifying, and gets at most one automatic rebase a")
	line("# day. 0 turns parking off.")
	line("park_after_days = %d", cfg.Board.ParkDays())
	line("")
	line("[spaces]")
	line("# Park a Dev space after this many days without changes.")
	line("park_after_days = %d", cfg.Spaces.ParkAfterDays)
	line("")
	line("[worktrees]")
	line("# Worktrees the sweep (W) never offers to remove.")
	keep := make([]string, len(cfg.Worktrees.Keep))
	for i, k := range cfg.Worktrees.Keep {
		keep[i] = q(k)
	}
	line("keep = [%s]", strings.Join(keep, ", "))
	line("")
	line("# Colors: %s. terminal uses your terminal's own palette.", strings.Join(Themes, ", "))
	line("[ui]")
	line("theme = %s", q(cfg.UI.Theme))
	line("")
	line("[tracker]")
	line("# Where tickets live: jira, linear or github, or empty for none. Agents read")
	line("# tickets through their own Claude connector or CLI; heron only tells them which.")
	line("# site is the Jira cloud id, the Linear workspace, or the GitHub owner/repo.")
	line("kind = %s", q(cfg.Tracker.Kind))
	line("site = %s", q(cfg.Tracker.Site))
	line("")
	line("# Code review bots, like Greptile or CodeRabbit: the bot's GitLab user and the")
	line("# comment that asks it for a review. score_pattern is a regular expression whose")
	line("# first group is the bot's score, out of score_max; leave it out for no score.")
	for _, bot := range cfg.ReviewBots {
		line("[[review_bots]]")
		line("name = %s", q(bot.Name))
		line("user = %s", q(bot.User))
		line("mention = %s", q(bot.Mention))
		if bot.ScorePattern != "" {
			line("score_pattern = %s", q(bot.ScorePattern))
			line("score_max = %d", bot.ScoreMax)
		}
		line("")
	}

	line("# Comments a pipeline posts and keeps updating on each MR, like a bundle size or")
	line("# coverage report. marker is text only that comment has. Each line matching")
	line("# measure gives a number (its first group); the MR is flagged when one reaches")
	line("# max, they add up to total, or a line matches flag. fix tells the agent what to do.")
	for _, c := range cfg.CommentChecks {
		line("[[comment_checks]]")
		line("name = %s", q(c.Name))
		line("marker = %s", q(c.Marker))
		if c.Measure != "" {
			line("measure = %s", lit(c.Measure))
			line("unit = %s", q(c.Unit))
			line("max = %d", c.Max)
			line("total = %d", c.Total)
		}
		if c.Flag != "" {
			line("flag = %s", lit(c.Flag))
		}
		if c.Fix != "" {
			line("fix = %s", q(c.Fix))
		}
		line("")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// tomlQuote writes a TOML basic string. Go's %q isn't one: it can emit \a, \v
// and \x escapes, which TOML rejects.
func tomlQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

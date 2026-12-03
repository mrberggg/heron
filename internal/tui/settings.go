package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/pilot"
)

type rowKind int

const (
	rowProfile rowKind = iota
	rowRepo
	rowAddRepo
	rowToggle
	rowCycle
	rowNumber
	rowText
	rowKeep
	rowAddKeep
	rowBot
	rowAddBot
)

// settingRow is one line of the settings page. Editable rows change a copy of
// the config through set, which the page then saves.
type settingRow struct {
	section, label, value, note string
	kind                        rowKind
	// key is the profile id, repo project or keep path the row is about.
	key string
	// current seeds the input when the row is edited.
	current string
	set     func(cfg *config.Config, text string) error
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func nonNegative(text string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || n < 0 {
		return 0, errors.New("enter a whole number, or 0 for off")
	}
	return n, nil
}

func positive(text string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || n <= 0 {
		return 0, errors.New("enter a whole number above 0")
	}
	return n, nil
}

func (m Model) settingsRows() []settingRow {
	cfg := m.view.Config
	var rows []settingRow
	add := func(r settingRow) { rows = append(rows, r) }

	for _, p := range cfg.Profiles {
		add(settingRow{section: "CLAUDE ACCOUNTS", label: p.Label, value: m.profileState(p), kind: rowProfile, key: p.ID})
	}

	home, _ := os.UserHomeDir()
	for _, project := range slices.Sorted(maps.Keys(cfg.Repos)) {
		repo := cfg.Repos[project]
		runsAs := m.view.AgentProfile(project).Label
		if m.view.State.RepoProfiles[project] == "" {
			runsAs += " (default)"
		}
		add(settingRow{section: "REPOS", label: pilot.MR{Project: project}.RepoName(), kind: rowRepo, key: project,
			value: fmt.Sprintf("off %s · runs as %s", repo.BaseBranch(), runsAs),
			note:  strings.Replace(config.Expand(repo.Path), home, "~", 1), current: repo.BaseBranch(),
			set: func(cfg *config.Config, text string) error {
				text = strings.TrimSpace(text)
				if text == "" {
					return errors.New("the base branch can't be empty")
				}
				r := cfg.Repos[project]
				r.Base = text
				cfg.Repos[project] = r
				return nil
			}})
	}
	add(settingRow{section: "REPOS", label: "Add a repo…", kind: rowAddRepo, note: "the path to a local clone"})

	toggle := func(section, label, note string, on bool, set func(cfg *config.Config, on bool)) {
		add(settingRow{section: section, label: label, value: onOff(on), note: note, kind: rowToggle,
			set: func(cfg *config.Config, _ string) error { set(cfg, !on); return nil }})
	}
	numberWith := func(parse func(string) (int, error), section, label, note string, value int, set func(cfg *config.Config, n int)) {
		add(settingRow{section: section, label: label, value: fmt.Sprint(value), note: note, kind: rowNumber, current: fmt.Sprint(value),
			set: func(cfg *config.Config, text string) error {
				n, err := parse(text)
				if err == nil {
					set(cfg, n)
				}
				return err
			}})
	}
	number := func(section, label, note string, value int, set func(cfg *config.Config, n int)) {
		numberWith(positive, section, label, note, value, set)
	}
	text := func(section, label, note, value, empty string, set func(cfg *config.Config, s string)) {
		shown := value
		if shown == "" {
			shown = empty
		}
		add(settingRow{section: section, label: label, value: shown, note: note, kind: rowText, current: value,
			set: func(cfg *config.Config, s string) error { set(cfg, strings.TrimSpace(s)); return nil }})
	}

	add(settingRow{section: "AGENTS", label: "Coding agent", value: config.Coders[cfg.Agents.CLI], kind: rowCycle,
		note: map[bool]string{true: "the only one so far; changing it needs the daemon restarted", false: "enter switches; changing it needs the daemon restarted"}[len(config.CoderKinds) == 1],
		set: func(cfg *config.Config, _ string) error {
			next := (slices.Index(config.CoderKinds, cfg.Agents.CLI) + 1) % len(config.CoderKinds)
			cfg.Agents.CLI = config.CoderKinds[next]
			return nil
		}})
	toggle("AGENTS", "Start on their own", "when new feedback lands; A pauses for now", cfg.Agents.AutoOn(),
		func(cfg *config.Config, on bool) { cfg.Agents.Auto = &on })
	toggle("AGENTS", "Push safe rebases without asking", "u undoes one for a day", cfg.Agents.AutoRebaseOn(),
		func(cfg *config.Config, on bool) { cfg.Agents.AutoRebase = &on })
	number("AGENTS", "Automatic runs per day", "across all MRs; past it, new feedback waits", cfg.Agents.AutoPerDay,
		func(cfg *config.Config, n int) { cfg.Agents.AutoPerDay = n })
	if len(cfg.ReviewBots) > 0 {
		number("AGENTS", "Bot review rounds", "automatic runs on feedback only from review bots, per MR per day", cfg.Agents.BotRounds,
			func(cfg *config.Config, n int) { cfg.Agents.BotRounds = n })
	}

	add(settingRow{section: "LOOK", label: "Theme", value: cfg.UI.Theme, kind: rowCycle,
		note: "enter switches; terminal follows your terminal's own colors",
		set: func(cfg *config.Config, _ string) error {
			cfg.UI.Theme = config.Themes[(slices.Index(config.Themes, cfg.UI.Theme)+1)%len(config.Themes)]
			return nil
		}})

	numberWith(nonNegative, "AGENTS", "Park quiet MRs after (days)", "no push, comment or approval; 0 is off", cfg.Board.ParkDays(),
		func(cfg *config.Config, n int) { cfg.Board.ParkAfterDays = &n })
	number("SPACES AND WORKTREES", "Park spaces after (days)", "without changes", cfg.Spaces.ParkAfterDays,
		func(cfg *config.Config, n int) { cfg.Spaces.ParkAfterDays = n })
	for _, path := range cfg.Worktrees.Keep {
		add(settingRow{section: "SPACES AND WORKTREES", label: "Never sweep", value: path, kind: rowKeep, key: path})
	}
	add(settingRow{section: "SPACES AND WORKTREES", label: "Never sweep…", kind: rowAddKeep, note: "a worktree W never offers to remove, like your main checkout"})

	text("INTEGRATIONS", "GitLab host", "changing it needs the daemon restarted", cfg.GitLabHost, "",
		func(cfg *config.Config, s string) { cfg.GitLabHost = s })
	add(settingRow{section: "INTEGRATIONS", label: "Task tracker", value: cfg.Tracker.Name(), kind: rowCycle,
		note: "enter switches; agents read tickets through their own connector or CLI",
		set: func(cfg *config.Config, _ string) error {
			next := (slices.Index(config.TrackerKinds, cfg.Tracker.Kind) + 1) % len(config.TrackerKinds)
			cfg.Tracker.Kind = config.TrackerKinds[next]
			return nil
		}})
	if cfg.Tracker.On() {
		text("INTEGRATIONS", "  "+cfg.Tracker.SiteLabel(), "", cfg.Tracker.Site, "not set",
			func(cfg *config.Config, s string) { cfg.Tracker.Site = s })
	}

	for i, bot := range cfg.ReviewBots {
		edit := func(change func(b *config.ReviewBot, s string) error) func(cfg *config.Config, s string) error {
			return func(cfg *config.Config, s string) error {
				cfg.ReviewBots = slices.Clone(cfg.ReviewBots)
				return change(&cfg.ReviewBots[i], strings.TrimSpace(s))
			}
		}
		score := "no score"
		if bot.ScorePattern != "" {
			score = fmt.Sprintf("scores out of %d", bot.ScoreMax)
		}
		add(settingRow{section: "REVIEW BOTS", label: bot.Name, value: "@" + bot.User + " · " + score, kind: rowBot, key: fmt.Sprint(i)})
		add(settingRow{section: "REVIEW BOTS", label: "  GitLab user", value: bot.User, kind: rowText, current: bot.User,
			set: edit(func(b *config.ReviewBot, s string) error {
				if s == "" {
					return errors.New("a bot needs its GitLab user; x removes the bot")
				}
				b.User = s
				return nil
			})})
		add(settingRow{section: "REVIEW BOTS", label: "  Review comment", value: bot.Mention, kind: rowText, current: bot.Mention,
			note: "posted to ask for a review", set: edit(func(b *config.ReviewBot, s string) error { b.Mention = s; return nil })})
		shown := bot.ScorePattern
		if shown == "" {
			shown = "none"
		}
		add(settingRow{section: "REVIEW BOTS", label: "  Score pattern", value: shown, kind: rowText, current: bot.ScorePattern,
			note: "a regular expression whose first group is the score",
			set: edit(func(b *config.ReviewBot, s string) error {
				if _, err := regexp.Compile(s); err != nil {
					return fmt.Errorf("not a valid pattern: %w", err)
				}
				b.ScorePattern = s
				return nil
			})})
		if bot.ScorePattern != "" {
			add(settingRow{section: "REVIEW BOTS", label: "  Best score", value: fmt.Sprint(bot.ScoreMax), kind: rowNumber, current: fmt.Sprint(bot.ScoreMax),
				set: edit(func(b *config.ReviewBot, s string) error {
					n, err := positive(s)
					b.ScoreMax = n
					return err
				})})
		}
	}
	add(settingRow{section: "REVIEW BOTS", label: "Add a review bot…", kind: rowAddBot,
		note: "Greptile and CodeRabbit fill themselves in; otherwise give a name and its GitLab user"})

	number("THRESHOLDS", "Poll GitLab every (seconds)", "30 or more", cfg.PollSeconds,
		func(cfg *config.Config, n int) { cfg.PollSeconds = max(30, n) })
	for i, c := range cfg.CommentChecks {
		if c.Measure == "" {
			continue
		}
		unit := ""
		if c.Unit != "" {
			unit = " (" + c.Unit + ")"
		}
		numberWith(nonNegative, "THRESHOLDS", c.Name+": one line"+unit, "flags the MR; 0 is off", c.Max,
			func(cfg *config.Config, n int) { cfg.CommentChecks[i].Max = n })
		numberWith(nonNegative, "THRESHOLDS", c.Name+": in total"+unit, "", c.Total,
			func(cfg *config.Config, n int) { cfg.CommentChecks[i].Total = n })
	}
	return rows
}

func (m Model) profileState(p config.Profile) string {
	status := m.view.Profiles[p.ID]
	state := ""
	switch {
	case status.CheckedAt.IsZero():
		state = dim.Render("checking…")
	case status.Err != "":
		state = tone(pilot.ToneBad).Render("error: " + status.Err)
	case !status.LoggedIn:
		state = tone(pilot.ToneBad).Render("signed out")
	case status.OrgName != p.Label:
		state = tone(pilot.ToneWarn).Render("signed in to " + status.OrgName + ", not " + p.Label)
	default:
		state = tone(pilot.ToneOK).Render("signed in") + dim.Render(" · "+status.Email)
	}
	if p.ID == m.view.State.ActiveProfile {
		state += focus.Render("  default")
	}
	return state
}

// parseBot reads "CodeRabbit" (a preset) or "Name gitlab-user".
func parseBot(text string) (config.ReviewBot, error) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return config.ReviewBot{}, errors.New("give the bot a name")
	}
	if preset, ok := config.BotPresets[strings.ToLower(fields[0])]; ok {
		if len(fields) > 1 {
			preset.User = fields[1]
		}
		return preset, nil
	}
	if len(fields) < 2 {
		return config.ReviewBot{}, fmt.Errorf("heron doesn't know %s; give its GitLab user too, like: %s %s-bot", fields[0], fields[0], strings.ToLower(fields[0]))
	}
	return config.ReviewBot{Name: fields[0], User: fields[1], Mention: "@" + fields[1]}, nil
}

// cloneConfig copies the parts of a config the settings page changes.
func cloneConfig(cfg config.Config) config.Config {
	cfg.Repos = maps.Clone(cfg.Repos)
	cfg.Worktrees.Keep = slices.Clone(cfg.Worktrees.Keep)
	cfg.Profiles = slices.Clone(cfg.Profiles)
	cfg.ReviewBots = slices.Clone(cfg.ReviewBots)
	cfg.CommentChecks = slices.Clone(cfg.CommentChecks)
	return cfg
}

func (m *Model) saveSettings(change func(cfg *config.Config) error, done string) {
	cfg := cloneConfig(m.view.Config)
	if err := change(&cfg); err != nil {
		m.setFlash(err.Error(), true)
		return
	}
	if err := m.eng.SaveConfig(cfg); err != nil {
		m.setFlash(err.Error(), true)
		return
	}
	m.setFlash(done, false)
}

func (m Model) openSettings() Model {
	m.settings, m.help, m.settingsEdit = true, false, false
	return m
}

func (m Model) handleSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rows := m.settingsRows()
	m.settingsRow = min(m.settingsRow, max(0, len(rows)-1))
	if len(rows) == 0 {
		m.settings = false
		return m, nil
	}
	row := rows[m.settingsRow]
	k := msg.String()

	if m.settingsEdit {
		switch k {
		case "esc":
			m.settingsEdit = false
		case "enter":
			value := m.input.Value()
			m.settingsEdit = false
			switch row.kind {
			case rowAddRepo:
				if project, err := m.eng.AddRepo(context.Background(), value); err != nil {
					m.setFlash(err.Error(), true)
				} else {
					m.setFlash("Added "+project+".", false)
				}
			case rowAddBot:
				m.saveSettings(func(cfg *config.Config) error {
					bot, err := parseBot(value)
					if err == nil {
						cfg.ReviewBots = append(slices.Clone(cfg.ReviewBots), bot)
					}
					return err
				}, "Added the review bot.")
			case rowAddKeep:
				m.saveSettings(func(cfg *config.Config) error {
					if strings.TrimSpace(value) == "" {
						return errors.New("enter a worktree path")
					}
					cfg.Worktrees.Keep = append(cfg.Worktrees.Keep, strings.TrimSpace(value))
					return nil
				}, "The sweep will leave "+strings.TrimSpace(value)+" alone.")
			default:
				done := "Saved."
				if row.label == "GitLab host" && strings.TrimSpace(value) != m.view.Config.GitLabHost {
					done = "Saved. Restart the daemon (heron stop, then heron) to switch GitLab hosts."
				}
				m.saveSettings(func(cfg *config.Config) error { return row.set(cfg, value) }, done)
			}
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	edit := func(placeholder string) {
		m.settingsEdit, m.input = true, newInput()
		m.input.Placeholder = placeholder
		m.input.SetValue(row.current)
		m.input.CursorEnd()
	}
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "esc", ",":
		m.settings = false
	case "?":
		m.settings, m.help = false, true
	case "j", "down":
		m.settingsRow = min(m.settingsRow+1, len(rows)-1)
	case "k", "up":
		m.settingsRow = max(m.settingsRow-1, 0)
	case "enter", " ":
		switch row.kind {
		case rowProfile:
			for _, p := range m.view.Config.Profiles {
				if p.ID == row.key {
					return m, tea.ExecProcess(m.coder.Login(p), func(err error) tea.Msg { return loginDoneMsg{err: err} })
				}
			}
		case rowToggle:
			m.saveSettings(func(cfg *config.Config) error { return row.set(cfg, "") }, row.label+": "+onOff(row.value == "off")+".")
		case rowCycle:
			m.saveSettings(func(cfg *config.Config) error { return row.set(cfg, "") }, "Saved.")
		case rowNumber, rowText:
			edit("")
		case rowRepo:
			edit("base branch")
		case rowAddRepo:
			edit("~/code/my-repo")
		case rowAddKeep:
			edit("~/code/my-main-checkout")
		case rowAddBot:
			edit("CodeRabbit, or a name and GitLab user: Sourcery sourcery-ai")
		}
	case "u":
		if row.kind == rowProfile {
			m.eng.SetActiveProfile(row.key)
			m.setFlash(row.label+" is the default account for agents.", false)
		}
	case "a":
		if row.kind == rowRepo {
			m.eng.CycleRepoProfile(row.key)
		}
	case "x":
		switch row.kind {
		case rowRepo:
			project := row.key
			return m.ask(pendingAction{prompt: fmt.Sprintf("Stop using %s? The clone stays; heron just won't run agents or spaces there.", project), key: "settings", label: "saving",
				run: func() tea.Msg {
					cfg := cloneConfig(m.view.Config)
					delete(cfg.Repos, project)
					if err := m.eng.SaveConfig(cfg); err != nil {
						return doneMsg{key: "settings", err: err}
					}
					return doneMsg{key: "settings", ok: "Removed " + project + "."}
				}})
		case rowBot:
			i, _ := strconv.Atoi(row.key)
			name := row.label
			return m.ask(pendingAction{prompt: fmt.Sprintf("Remove %s from the review bots?", name), key: "settings", label: "saving",
				run: func() tea.Msg {
					cfg := cloneConfig(m.view.Config)
					cfg.ReviewBots = slices.Delete(slices.Clone(cfg.ReviewBots), i, i+1)
					if err := m.eng.SaveConfig(cfg); err != nil {
						return doneMsg{key: "settings", err: err}
					}
					return doneMsg{key: "settings", ok: "Removed " + name + "."}
				}})
		case rowKeep:
			m.saveSettings(func(cfg *config.Config) error {
				cfg.Worktrees.Keep = slices.DeleteFunc(cfg.Worktrees.Keep, func(p string) bool { return p == row.key })
				return nil
			}, "The sweep can offer "+row.key+" again.")
		}
	}
	return m, nil
}

func (m Model) viewSettings(w int) []string {
	pad := "  "
	inner := w - 4
	rows := m.settingsRows()
	lines := []string{"", pad + bright.Render("Settings") + "  " + dim.Render("saved to "+strings.Replace(config.ConfigPath(), os.Getenv("HOME"), "~", 1))}
	selectedLine := 0
	section := ""
	for i, r := range rows {
		if r.section != section {
			section = r.section
			lines = append(lines, "", pad+dim.Render(section))
		}
		marker, label := "  ", fg.Render(fit(r.label, 34)+"  ")
		if i == m.settingsRow {
			marker, label = focus.Render("▸ "), bright.Render(fit(r.label, 34)+"  ")
			selectedLine = len(lines)
		}
		value := r.value
		switch {
		case i == m.settingsRow && m.settingsEdit:
			m.input.Width = max(20, inner-40)
			value = focus.Render("› ") + m.input.View()
		case r.kind == rowToggle && r.value == "on":
			value = tone(pilot.ToneOK).Render("on")
		case r.kind == rowToggle, r.value == "off":
			value = dim.Render(r.value)
		case r.kind == rowProfile:
		default:
			value = fg.Render(value)
		}
		note := ""
		if r.note != "" && !(i == m.settingsRow && m.settingsEdit) {
			note = "   " + dim.Render(r.note)
		}
		lines = append(lines, pad+marker+label+ansi.Truncate(value+note, inner-38, "…"))
	}
	if room := m.bodyHeight(); selectedLine >= room {
		lines = lines[selectedLine-room+2:]
	}
	return lines
}

// settingsKeys are the footer keys for the selected settings row.
func (m Model) settingsKeys() []string {
	if m.settingsEdit {
		return []string{"enter", "save", "esc", "cancel"}
	}
	rows := m.settingsRows()
	if m.settingsRow >= len(rows) {
		return nil
	}
	switch rows[m.settingsRow].kind {
	case rowProfile:
		return []string{"enter", "sign in", "u", "make default", "j/k", "move", "esc", "close"}
	case rowRepo:
		return []string{"enter", "base branch", "a", "account", "x", "remove", "j/k", "move", "esc", "close"}
	case rowKeep, rowBot:
		return []string{"x", "remove", "j/k", "move", "esc", "close"}
	case rowToggle:
		return []string{"enter", "toggle", "j/k", "move", "esc", "close"}
	case rowCycle:
		return []string{"enter", "switch", "j/k", "move", "esc", "close"}
	}
	return []string{"enter", "edit", "j/k", "move", "esc", "close"}
}

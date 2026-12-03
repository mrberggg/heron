package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/engine"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

// emptyBackend is a daemon that hasn't answered yet: no config, no profiles, no MRs.
type emptyBackend struct {
	Backend
	view engine.View
}

func (b emptyBackend) View() engine.View                    { return b.view }
func (b emptyBackend) Updates() <-chan struct{}             { return make(chan struct{}) }
func (b emptyBackend) ActiveProfile() config.Profile        { return b.view.ActiveProfile() }
func (b emptyBackend) AgentProfile(p string) config.Profile { return b.view.AgentProfile(p) }
func (b emptyBackend) AutoActive() bool                     { return b.view.AutoActive() }
func (b emptyBackend) MarkAccountsSeen()                    {}

func TestRendersBeforeTheDaemonAnswers(t *testing.T) {
	for _, offline := range []bool{true, false} {
		var m tea.Model = New(emptyBackend{view: engine.View{Offline: offline}}, nil)
		for _, size := range []tea.WindowSizeMsg{{Width: 250, Height: 40}, {Width: 80, Height: 24}} {
			m, _ = m.Update(size)
			_ = m.View()
			m, _ = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune("v")}))
			_ = m.View()
		}
	}
}

func TestReviewTabShowsTheQueue(t *testing.T) {
	now := time.Now()
	reviews := []pilot.MR{
		{Key: "1-1", IID: 17779, Title: "Add the thing", Review: &pilot.ReviewState{Author: "rodrigo", ActedAt: now.Add(-time.Hour), PushedAt: now}},
		{Key: "1-2", IID: 17373, Title: "Quiet one", Review: &pilot.ReviewState{Author: "sam", ActedAt: now, PushedAt: now.Add(-time.Hour)}},
	}
	var m tea.Model = New(emptyBackend{view: engine.View{Snapshot: pilot.Snapshot{Reviews: reviews}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L", "L")
	screen := ansi.Strip(m.View())
	if !strings.Contains(screen, "BACK TO YOU") || !strings.Contains(screen, "!17779") || strings.Contains(screen, "!17373") {
		t.Fatalf("Review tab should show !17779 back to you and hide reviewed !17373:\n%s", screen)
	}
	m, _ = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune("D")}))
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "!17373") {
		t.Fatalf("D should show the Reviewed column:\n%s", screen)
	}
}

func TestDevTabShowsSpacesAndChat(t *testing.T) {
	now := time.Now()
	spaces := []space.Space{
		{ID: "a", Title: "Show win-back offers in the preview", Ticket: "ABC-5084", Repo: "acme/web", State: space.StateChat,
			Messages: []space.Message{{Who: space.WhoYou, Text: "ABC-5084"}, {Who: space.WhoAgent, Text: "Keep the old preview behind a flag, or remove it?"}},
			Plan:     []space.Step{{Step: "Render win-back offers"}}, UpdatedAt: now},
		{ID: "b", Title: "Drop prefetch", State: space.StateReady, Worktree: "/tmp/wt", Branch: "ABC-5080-drop-prefetch", Base: "master", UpdatedAt: now},
	}
	var m tea.Model = New(emptyBackend{view: engine.View{Spaces: spaces}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m, _ = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyTab}))
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Dev 2", "NEEDS YOU", "Show win-back offers", "READY TO SHIP", "Drop prefetch"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("Dev tab is missing %q:\n%s", want, screen)
		}
	}
	m, _ = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyEnter}))
	m, _ = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune("q")}))
	screen = ansi.Strip(m.View())
	for _, want := range []string{"Keep the old preview", "PROPOSED SPACE", "TO THE AGENT", "▎ q", "ctrl+s"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("chat is missing %q (typing q must not quit):\n%s", want, screen)
		}
	}
}

func press(m tea.Model, keys ...string) tea.Model {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg(tea.Key{Type: tea.KeyEnter})
		case "esc":
			msg = tea.KeyMsg(tea.Key{Type: tea.KeyEsc})
		case "ctrl+d":
			msg = tea.KeyMsg(tea.Key{Type: tea.KeyCtrlD})
		case "ctrl+u":
			msg = tea.KeyMsg(tea.Key{Type: tea.KeyCtrlU})
		default:
			msg = tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune(k)})
		}
		m, _ = m.Update(msg)
	}
	return m
}

func TestTabKeysAndRepoPicker(t *testing.T) {
	cfg := config.Config{Repos: map[string]config.Repo{
		"acme/api": {Path: "~/code/api", Base: "stage"},
		"acme/web": {Path: "~/code/web"},
	}}
	var m tea.Model = New(emptyBackend{view: engine.View{Config: cfg}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	if screen := ansi.Strip(press(m, "H").View()); !strings.Contains(screen, "ROLLING OUT") {
		t.Fatalf("H from Board should wrap round to Merged:\n%s", screen)
	}
	m = press(m, "L", "n")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Which repo is this for?", "api", "off stage", "Let the agent pick", "Add a repo…"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("picker is missing %q:\n%s", want, screen)
		}
	}
	if screen := ansi.Strip(press(m, "enter").View()); strings.Contains(screen, "Which repo") || strings.Contains(screen, "stage") {
		t.Fatalf("enter should let the agent pick by default:\n%s", screen)
	}
	m = press(m, "j", "enter")
	screen = ansi.Strip(m.View())
	if !strings.Contains(screen, "TO THE AGENT") || !strings.Contains(screen, "stage") || strings.Contains(screen, "Which repo") {
		t.Fatalf("choosing api should open the chat with its base:\n%s", screen)
	}
}

type treeBackend struct {
	emptyBackend
	adopted *string
}

func (b treeBackend) OpenableWorktrees(context.Context) ([]sweep.Worktree, error) {
	return []sweep.Worktree{
		{Repo: "acme/web", Branch: "ABC-5080-drop-prefetch", Path: "/code/frontend-rwd-5080"},
		{Repo: "acme/api", Branch: "CC-12-fix-tax", Path: "/code/cc-12"},
	}, nil
}

func (b treeBackend) SpaceAdopt(_ context.Context, path string) (space.Space, error) {
	*b.adopted = path
	return space.Space{ID: "adopted"}, nil
}

func TestOpenWorktreePicker(t *testing.T) {
	cfg := config.Config{Repos: map[string]config.Repo{"acme/api": {Path: "~/code/api", Base: "stage"}}}
	var adopted string
	var m tea.Model = New(treeBackend{emptyBackend{view: engine.View{Config: cfg}}, &adopted}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L", "n", "j", "j")
	m, cmd := m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyEnter}))
	m, _ = m.Update(cmd())
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Open a worktree", "ABC-5080-drop-prefetch", "CC-12-fix-tax", "2 of 2"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("worktree picker is missing %q:\n%s", want, screen)
		}
	}
	m = press(m, "t", "a", "x")
	if screen := ansi.Strip(m.View()); strings.Contains(screen, "ABC-5080") || !strings.Contains(screen, "1 of 2") {
		t.Fatalf("typing should filter the worktrees:\n%s", screen)
	}
	m, cmd = m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyEnter}))
	m, _ = m.Update(cmd())
	if adopted != "/code/cc-12" {
		t.Fatalf("enter should open a space on the chosen worktree, got %q", adopted)
	}
	if screen := ansi.Strip(m.View()); strings.Contains(screen, "Open a worktree") || !strings.Contains(screen, "What should the agent do here?") {
		t.Fatalf("the adopted space's chat should open:\n%s", screen)
	}
}

func TestShipSheet(t *testing.T) {
	s := space.Space{ID: "a", Title: "Drop prefetch", State: space.StateReady, Worktree: "/tmp/wt", Branch: "ABC-5080-drop-prefetch", Base: "master",
		Ship: &space.ShipPrep{Title: "feat(ABC-5080): drop prefetch", Description: "Moves the query into the drawer.",
			Checks: []space.Check{{Command: "pnpm lint --filter=@acme/web", Passed: true}, {Command: "pnpm typecheck", Passed: false}}}}
	cfg := config.Config{ReviewBots: []config.ReviewBot{config.BotPresets["greptile"]}}
	var m tea.Model = New(emptyBackend{view: engine.View{Config: cfg, Spaces: []space.Space{s}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L", "s")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Ship this space", "feat(ABC-5080): drop prefetch", "✓ pnpm lint", "✗ pnpm typecheck", "[x] Ask Greptile to review", "Ask the agent to fix"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("ship sheet is missing %q:\n%s", want, screen)
		}
	}
	m = press(m, "t")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "[x] Open as a draft") || !strings.Contains(screen, "[ ] Ask Greptile to review") {
		t.Fatalf("t should open as a draft, which skips Greptile:\n%s", screen)
	}
}

type discardBackend struct {
	emptyBackend
	discarded *[]string
}

func (b discardBackend) SpaceDiscard(id string) error {
	*b.discarded = append(*b.discarded, id)
	return nil
}

func TestBackToBoard(t *testing.T) {
	mr := pilot.MR{Key: "1-38096", IID: 38096, Title: "Map linear flow updates", MergeStatus: "not_approved"}
	s := space.Space{ID: "a", Title: mr.Title, MRKey: mr.Key, MRIID: mr.IID, State: space.StateNeedsYou, Worktree: "/tmp/wt"}
	var discarded []string
	backend := discardBackend{emptyBackend{view: engine.View{Spaces: []space.Space{s}, Snapshot: pilot.Snapshot{MRs: []pilot.MR{mr}}}}, &discarded}
	var m tea.Model = New(backend, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "Back to Board") || strings.Contains(screen, "Discard") {
		t.Fatalf("a space from an MR offers Back to Board, not Discard:\n%s", screen)
	}
	m, cmd := m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune("b")}))
	if cmd == nil {
		t.Fatal("with no changes, b should go straight back without asking")
	}
	m, _ = m.Update(cmd())
	screen := ansi.Strip(m.View())
	if len(discarded) != 1 || !strings.Contains(screen, "YOUR MOVE") || !strings.Contains(screen, "Map linear flow updates") {
		t.Fatalf("b should close the space and show the MR on the Board (discarded %v):\n%s", discarded, screen)
	}
}

func TestSweepScreen(t *testing.T) {
	trees := []sweep.Worktree{
		{Repo: "acme/web", Path: "/wt/a", Branch: "ABC-5041-flows-dnd", MR: &sweep.MR{IID: 17637, State: "merged"}, Safe: true},
		{Repo: "acme/api", Path: "/wt/b", Branch: "ABC-5072-mapper", MR: &sweep.MR{IID: 38096, State: "opened"}},
		{Repo: "acme/api", Path: "/wt/c", Branch: "spike", Dirty: 3, Unpushed: -1},
		{Repo: "acme/api", Path: "/wt/d", Branch: "stage", Kept: "on stage"},
	}
	var m tea.Model = New(emptyBackend{}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "W")
	m, _ = m.Update(sweepLoadedMsg{trees: trees})
	screen := ansi.Strip(m.View())
	for _, want := range []string{"4 · 1 safe to remove · 1 selected", "SAFE TO REMOVE", "[x] web", "!17637 merged · clean", "ALL ON GITLAB", "!38096 open · clean", "HAS WORK", "3 uncommitted · never pushed", "KEPT  1"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("sweep is missing %q:\n%s", want, screen)
		}
	}
	m = press(m, "j", "j", " ", "x")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "Remove 2 worktrees? 1 has uncommitted changes that will be lost.") {
		t.Fatalf("removing a dirty worktree must warn:\n%s", screen)
	}
}

type savingBackend struct {
	emptyBackend
	saved *config.Config
}

func (b savingBackend) SaveConfig(cfg config.Config) error {
	*b.saved = cfg
	return nil
}

func TestSettingsPage(t *testing.T) {
	cfg := config.Config{
		GitLabHost: "gitlab.example.com", PollSeconds: 120,
		Profiles: []config.Profile{{ID: "team", Label: "Team"}},
		Repos:    map[string]config.Repo{"group/app": {Path: "~/code/app", Base: "stage"}},
		Spaces:   config.Spaces{ParkAfterDays: 7},
		Agents:   config.Agents{CLI: "claude"},
	}
	var saved config.Config
	var m tea.Model = New(savingBackend{emptyBackend{view: engine.View{Config: cfg, State: config.State{SeenAccounts: true}}}, &saved}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, ",")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Settings", "CLAUDE ACCOUNTS", "REPOS", "app", "off stage", "Add a repo…", "AGENTS", "Coding agent", "Claude Code", "Push safe rebases without asking", "Task tracker", "off", "REVIEW BOTS", "Add a review bot…", "THRESHOLDS"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("settings is missing %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "Bot review rounds") {
		t.Fatal("bot review rounds should hide while there are no review bots")
	}
	// Down to "Start on their own" (account, repo, add repo, coding agent) and switch it off.
	m = press(m, "j", "j", "j", "j", "enter")
	if saved.Agents.AutoOn() {
		t.Fatalf("toggling should save auto = false, saved %+v", saved.Agents)
	}
}

func TestParseBot(t *testing.T) {
	if bot, err := parseBot("coderabbit"); err != nil || bot != config.BotPresets["coderabbit"] {
		t.Fatalf("preset: %+v %v", bot, err)
	}
	if bot, err := parseBot("Sourcery sourcery-ai"); err != nil || bot.User != "sourcery-ai" || bot.Mention != "@sourcery-ai" {
		t.Fatalf("custom: %+v %v", bot, err)
	}
	if _, err := parseBot("Sourcery"); err == nil {
		t.Fatal("an unknown bot needs its GitLab user")
	}
}

func TestAdoptedSpaceCloses(t *testing.T) {
	s := space.Space{ID: "a", Title: "Spike", State: space.StateNeedsYou, Worktree: "/code/spike", Branch: "spike", Adopted: true, MRKey: "1-2", MRIID: 2}
	var m tea.Model = New(emptyBackend{view: engine.View{Spaces: []space.Space{s}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Close: the worktree and branch stay", "Back to Board"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("an adopted space on an MR is missing %q:\n%s", want, screen)
		}
	}
	if screen := ansi.Strip(press(m, "X").View()); !strings.Contains(screen, "Its worktree and branch spike stay as they are") {
		t.Fatalf("X should ask to close, keeping the worktree:\n%s", screen)
	}
}

func TestAdoptedChatShowsHistoryAndSession(t *testing.T) {
	at := time.Date(2026, 11, 4, 19, 45, 0, 0, time.Local)
	s := space.Space{ID: "a", Title: "Remove flow versioning", State: space.StateNeedsYou, Worktree: "/code/spike", Branch: "spike", Base: "master",
		Adopted: true, WorkSession: "7c44cf37-0372", Commits: 2,
		Files: []space.FileChange{{Path: "store.ts", Added: 6, Removed: 17}, {Path: "FlowNav.tsx", Added: 3, Removed: 7}},
		Messages: []space.Message{
			{Who: space.WhoYou, Text: "run /verify and update the MR", At: at, Imported: true},
			{Who: space.WhoAgent, Text: "Verified against staging.", At: at.Add(time.Minute), Imported: true},
			{Who: space.WhoYou, Text: "drop the version badge", At: at.Add(time.Hour)},
		}}
	var m tea.Model = New(emptyBackend{view: engine.View{Spaces: []space.Space{s}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "L", "enter")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"from your Claude Code session · Nov 4 19:45", "Verified against staging.", "in heron", "drop the version badge",
		"SESSION", "claude code 7c44cf37", "ctrl+o opens it in Claude Code", "diff · 2 files +9 −24 · 2 commits", "TO THE AGENT"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("adopted chat is missing %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "CHANGED") || strings.Contains(screen, "› ") {
		t.Fatalf("the file list and the prompt chevron should be gone:\n%s", screen)
	}
}

func TestDiffVimScrolling(t *testing.T) {
	s := space.Space{ID: "a", Title: "Drop prefetch", State: space.StateReady, Worktree: "/wt"}
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf("+line %03d", i))
	}
	m := New(emptyBackend{view: engine.View{Spaces: []space.Space{s}}}, nil)
	m.tab, m.chat, m.chatID, m.devSel, m.showDiff = tabDev, true, "a", "a", true
	m.diffRun, m.diffText = spaceDiffPrefix+"a", strings.Join(lines, "\n")
	var tm tea.Model = m
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	top := func() string {
		screen := ansi.Strip(tm.View())
		i := strings.Index(screen, "+line ")
		return screen[i : i+9]
	}
	tm = press(tm, "ctrl+d")
	if got := top(); got != "+line 015" {
		t.Fatalf("ctrl+d should move half a page, top is %s", got)
	}
	tm = press(tm, "G")
	if got := top(); got != "+line 164" {
		t.Fatalf("G should show the end, top is %s", got)
	}
	tm = press(tm, "ctrl+u", "g", "g")
	if got := top(); got != "+line 000" {
		t.Fatalf("gg should go back to the top, top is %s", got)
	}
}

func TestEveryThemeHasAPalette(t *testing.T) {
	for _, name := range config.Themes {
		if _, ok := themes[name]; !ok {
			t.Errorf("config offers theme %q but the TUI has no palette for it", name)
		}
	}
	defer applyTheme("auto")
	applyTheme("catppuccin-macchiato")
	if currentTheme != "catppuccin-macchiato" || colorFocus != lipgloss.Color("#b7bdf8") {
		t.Fatalf("applyTheme didn't switch: %s %v", currentTheme, colorFocus)
	}
}

func TestShortTerminalDoesNotCrash(t *testing.T) {
	s := space.Space{ID: "a", Title: "Tiny", State: space.StateNeedsYou, Messages: []space.Message{{Who: space.WhoYou, Text: "hi"}, {Who: space.WhoAgent, Text: "hello"}}}
	for height := 3; height <= 12; height++ {
		var m tea.Model = New(emptyBackend{view: engine.View{Spaces: []space.Space{s}}}, nil)
		m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
		_ = press(m, "L", "enter").View()
		_ = press(m, "L", "n").View()
	}
}

type revertBackend struct {
	emptyBackend
	reverted *string
}

func (b revertBackend) RevertMR(_ context.Context, ref string) (forge.MergeRequest, error) {
	*b.reverted = ref
	return forge.MergeRequest{IID: 2601}, nil
}

func TestMergedTab(t *testing.T) {
	now := time.Now()
	merged := []pilot.MR{
		{Key: "1-1", IID: 2481, UpdatedAt: now.Add(-time.Hour), Title: "Show win-back offers", TargetBranch: "main", Pipeline: &forge.Pipeline{Status: "failed"},
			Merged: &pilot.MergedState{MergedAt: now.Add(-time.Hour), Commit: "abc", Watched: true, Pipeline: &forge.Pipeline{Status: "failed"}}},
		{Key: "1-2", IID: 2466, UpdatedAt: now.Add(-2 * time.Hour), Title: "Keyboard shortcuts", TargetBranch: "main",
			Merged: &pilot.MergedState{MergedAt: now.Add(-2 * time.Hour), Commit: "def", Watched: true, HasProduction: true,
				Deploys: []pilot.Deploy{{Env: "production", Tier: "production", Status: "success", At: now}}}},
		{Key: "1-3", IID: 2470, UpdatedAt: now.Add(-30 * time.Minute), Title: "Paginate the export", TargetBranch: "main",
			Merged: &pilot.MergedState{MergedAt: now.Add(-30 * time.Minute), Commit: "ghi", Watched: true, HasProduction: true, Pipeline: &forge.Pipeline{Status: "running"}}},
		{Key: "1-4", IID: 2300, Title: "Old one", TargetBranch: "main", Merged: &pilot.MergedState{MergedAt: now.Add(-10 * 24 * time.Hour), Commit: "jkl"}},
	}
	var reverted string
	var m tea.Model = New(revertBackend{emptyBackend{view: engine.View{Snapshot: pilot.Snapshot{Merged: merged}}}, &reverted}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	m = press(m, "H")
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Merged 1", "FAILED", "ci failed on main", "ROLLING OUT", "ci running on main", "LIVE", "live in production"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("Merged tab is missing %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "!2300") {
		t.Fatal("an MR merged ten days ago belongs under Earlier, hidden until D")
	}
	m = press(m, "r")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "Open an MR reverting !2481 into main?") {
		t.Fatalf("r should ask before reverting:\n%s", screen)
	}
	m, cmd := m.Update(tea.KeyMsg(tea.Key{Type: tea.KeyRunes, Runes: []rune("y")}))
	for cmd != nil {
		msg := cmd()
		if _, ok := msg.(tea.BatchMsg); ok || msg == nil {
			break
		}
		m, cmd = m.Update(msg)
	}
	if reverted != "1-1" {
		t.Fatalf("confirming should revert !2481, reverted %q", reverted)
	}
}

func TestParkedMRsStayOutOfTheWay(t *testing.T) {
	now := time.Now()
	mrs := []pilot.MR{
		{Key: "1-1", IID: 101, Title: "Fresh", MergeStatus: "not_approved", Threads: []pilot.Thread{{ID: "a", Author: "dana"}}},
		{Key: "1-2", IID: 102, Title: "Old spike", MergeStatus: "need_rebase", Parked: true, Quiet: now.Add(-21 * 24 * time.Hour)},
	}
	var m tea.Model = New(emptyBackend{view: engine.View{Snapshot: pilot.Snapshot{MRs: mrs}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	screen := ansi.Strip(m.View())
	if !strings.Contains(screen, "!101") || strings.Contains(screen, "!102") || !strings.Contains(screen, "DRAFTS") {
		t.Fatalf("a parked MR should be hidden by default, drafts shown:\n%s", screen)
	}
	m = press(m, "D")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "PARKED") || !strings.Contains(screen, "quiet 21d") {
		t.Fatalf("D should show the parked column:\n%s", screen)
	}
}

func TestStacksShowAsATree(t *testing.T) {
	mrs := []pilot.MR{
		{Key: "1-1", IID: 201, Project: "acme/api", Title: "Helpers", SourceBranch: "helpers", TargetBranch: "epic", MergeStatus: "not_approved", Stacked: true, Stack: "epic"},
		{Key: "1-2", IID: 202, Project: "acme/api", Title: "Mapper one", SourceBranch: "m1", TargetBranch: "helpers", MergeStatus: "not_approved", Stacked: true, Stack: "epic",
			Threads: []pilot.Thread{{ID: "a", Author: "dana"}}},
		{Key: "1-3", IID: 203, Project: "acme/api", Title: "Mapper two", SourceBranch: "m2", TargetBranch: "helpers", MergeStatus: "not_approved", Stacked: true, Stack: "epic"},
		{Key: "1-4", IID: 204, Project: "acme/api", Title: "Unrelated fix", SourceBranch: "fix", TargetBranch: "stage", MergeStatus: "not_approved"},
	}
	var m tea.Model = New(emptyBackend{view: engine.View{Snapshot: pilot.Snapshot{MRs: mrs}}}, nil)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 250, Height: 40})
	screen := ansi.Strip(m.View())
	for _, want := range []string{"≡ epic", "3 MRs · 1 your move", "○ !201 Helpers", "├ ◆ !202 Mapper one", "└ ○ !203 Mapper two", "!204", "stack      epic"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("board is missing %q:\n%s", want, screen)
		}
	}
	if !strings.Contains(screen, "nothing for an agent here") || !strings.Contains(screen, "!202 is your move") {
		t.Fatalf("a waiting stack member should say which sibling an agent can take:\n%s", screen)
	}
	m = press(m, "j")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "api !202") || !strings.Contains(screen, "▸ dana") || strings.Contains(screen, "nothing for an agent") {
		t.Fatalf("j should move to the next MR inside the stack:\n%s", screen)
	}
	m = press(m, "v")
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "≡ epic") || !strings.Contains(screen, "└ ") {
		t.Fatalf("the list view should show the stack as a tree too:\n%s", screen)
	}
}

// TestEpicIsOneCardWithItsParts: an epic sits on Dev as one tree card, its
// parts selectable inside it; its draft MRs stay off the Board until sent.
func TestEpicIsOneCardWithItsParts(t *testing.T) {
	now := time.Now()
	epic := space.Space{ID: "e", Epic: "RWD-5060", Title: "Offer condition helpers", Repo: "acme/api", Worktree: "/wt/home",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Parts: []space.Part{
			{Repo: "acme/api", Branch: "RWD-5060-attrs", MRKey: "1-1", MRIID: 301, Commits: 2},
			{Repo: "acme/api", Branch: "RWD-5060-zones", On: "RWD-5060-attrs", Worktree: "/wt/zones", Commits: 3, BaseChanged: true, ChangedAt: now.Add(-time.Hour)},
			{Repo: "acme/api", Branch: "RWD-5060-incentive", On: "RWD-5060-zones", Worktree: "/wt/inc", Commits: 1, ChangedAt: now.Add(-time.Hour)},
			{Repo: "acme/web", Branch: "RWD-5060-toggle", Worktree: "/wt/toggle", MRKey: "2-9", MRIID: 9, Draft: true, Commits: 1, ChangedAt: now.Add(-time.Hour)},
		}}
	sending := space.Space{ID: "child", Parent: "e", Repo: "acme/api", Branch: "RWD-5060-attrs", State: space.StateShipped}
	mrs := []pilot.MR{
		{Key: "1-1", IID: 301, Project: "acme/api", Title: "Attribute helpers", SourceBranch: "RWD-5060-attrs", TargetBranch: "stage", MergeStatus: "not_approved", Epic: "RWD-5060"},
		{Key: "2-9", IID: 9, Project: "acme/web", Title: "Editor toggle", SourceBranch: "RWD-5060-toggle", TargetBranch: "master", Draft: true, MergeStatus: "draft_status", Epic: "RWD-5060"},
	}
	m := New(emptyBackend{view: engine.View{Spaces: []space.Space{epic, sending}, Snapshot: pilot.Snapshot{MRs: mrs}}}, nil)
	var tm tea.Model = m
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 200, Height: 44})
	if screen := ansi.Strip(tm.View()); !strings.Contains(screen, "!301") || strings.Contains(screen, "!9 ") || strings.Contains(screen, "Editor toggle") {
		t.Fatalf("the Board should show the sent part and not the draft one:\n%s", screen)
	}

	m = tm.(Model)
	m.tab = tabDev
	tm = m
	screen := ansi.Strip(tm.View())
	for _, want := range []string{"◇ RWD-5060 · 2 repos", "Offer condition helpers", "4 parts · 1 on Board", "○ attrs", "└ ↺ zones", "└ ○ incentive", "WEB", "toggle",
		"zones needs attrs merged in", "home /wt/home", "Jump into the epic's Claude"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("Dev is missing %q:\n%s", want, screen)
		}
	}
	if strings.Count(screen, "Offer condition helpers") != 2 {
		t.Fatalf("the epic should be one card (plus the detail pane), and its send sheet space hidden:\n%s", screen)
	}

	tm = press(tm, "j", "j")
	screen = ansi.Strip(tm.View())
	for _, want := range []string{"RWD-5060 › zones", "builds on RWD-5060-attrs", "Merge attrs in", "Jump into this part's worktree"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("selecting a part should show it in the pane; missing %q:\n%s", want, screen)
		}
	}
	tm = press(tm, "j")
	if screen := ansi.Strip(tm.View()); !strings.Contains(screen, "Send to the Board") {
		t.Fatalf("a built part should offer to send it:\n%s", screen)
	}
}

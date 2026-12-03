// Package tui is heron's terminal dashboard: a grouped list and a board over the
// same MRs, a detail pane beside both, and a full-screen focus view.
package tui

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/engine"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

const (
	maxWidth   = 200
	paneWidth  = 50
	wideEnough = 120
	maxColumns = 6
)

type tab int

const (
	tabBoard tab = iota
	tabDev
	tabReview
	tabMerged
	tabCount
)

type mode int

const (
	modeList mode = iota
	modeBoard
)

// activeGroups come first in both views, left to right on the board; parked MRs follow when shown.
var activeGroups = []pilot.Group{pilot.GroupYourMove, pilot.GroupAgents, pilot.GroupReady, pilot.GroupWaiting, pilot.GroupDrafts}

var reviewGroups = []pilot.Group{pilot.GroupToReview, pilot.GroupBackToYou}

var mergedGroups = []pilot.Group{pilot.GroupFailed, pilot.GroupRollingOut, pilot.GroupLive}

// columns is the board's columns, which is also the list's group order. The
// last, quiet column (parked MRs, MRs you've reviewed, or earlier merges)
// shows only when toggled.
func (m Model) columns() []pilot.Group {
	groups := activeGroups
	switch m.tab {
	case tabReview:
		groups = reviewGroups
	case tabMerged:
		groups = mergedGroups
	}
	if m.showQuiet[m.tab] {
		return append(slices.Clone(groups), m.quietGroups()...)
	}
	return groups
}

// quietGroups are the tab's columns that D shows and hides.
func (m Model) quietGroups() []pilot.Group {
	switch m.tab {
	case tabReview:
		return []pilot.Group{pilot.GroupReviewed}
	case tabMerged:
		return []pilot.Group{pilot.GroupEarlier}
	}
	return []pilot.Group{pilot.GroupParked}
}

// mrs is the current tab's merge requests.
func (m Model) mrs() []pilot.MR {
	switch m.tab {
	case tabReview:
		return m.view.Snapshot.Reviews
	case tabMerged:
		return m.view.Snapshot.Merged
	case tabDev:
		return nil
	}
	// An epic's draft MRs are parts still being built: they show on Dev until sent.
	var out []pilot.MR
	for _, mr := range m.view.Snapshot.MRs {
		if mr.Epic == "" || !mr.Draft {
			out = append(out, mr)
		}
	}
	return out
}

// selectSpace selects a space on Dev; a part's send sheet space selects its part in the epic.
func (m Model) selectSpace(s space.Space) Model {
	if s.Parent == "" {
		m.devSel = s.ID
		return m
	}
	m.devSel, m.devPart = s.Parent, s.Repo+"\x00"+s.Branch
	return m
}

// Backend is what the dashboard drives: the engine in-process, or a running heron daemon.
type Backend interface {
	View() engine.View
	Updates() <-chan struct{}
	RequestRefresh()
	RefreshProfiles(ctx context.Context)
	StartAgent(ref string) (agent.Run, error)
	ApproveRun(ctx context.Context, id string) error
	DiscardRun(ctx context.Context, id string) error
	UndoRun(ctx context.Context, id string) error
	Worktrees(ctx context.Context) ([]sweep.Worktree, error)
	RemoveWorktrees(ctx context.Context, trees []sweep.Worktree, force bool) (int, error)
	StopRun(id string) error
	RunDiff(ctx context.Context, id string) (string, error)
	Merge(ctx context.Context, ref string) (pilot.MR, error)
	SetDraft(ctx context.Context, ref string, draft bool) (pilot.MR, error)
	RequestReviews(ctx context.Context, ref string) (pilot.MR, error)
	RevertMR(ctx context.Context, ref string) (forge.MergeRequest, error)
	CycleRepoProfile(project string)
	SetActiveProfile(id string)
	ToggleAuto()
	MarkAccountsSeen()
	SaveConfig(cfg config.Config) error
	NewSpace(text, repo string) (space.Space, error)
	AddRepo(ctx context.Context, path string) (string, error)
	SpaceSend(id, text string) error
	SpaceCreate(id string) error
	SpacePrepare(id string) error
	SpaceSync(id string) error
	SpaceFromMR(ref string) (space.Space, error)
	OpenableWorktrees(ctx context.Context) ([]sweep.Worktree, error)
	SpaceAdopt(ctx context.Context, path string) (space.Space, error)
	SpaceShip(id string, opts space.ShipOptions) error
	SpacePark(id string) error
	SpaceStop(id string) error
	SpaceDiscard(id string) error
	SpaceDiff(ctx context.Context, id string) (string, error)
	NewEpic(text, repo string) (space.Space, error)
	EpicSend(id, repo, branch string) (space.Space, error)
	EpicMerge(id, repo, branch string) error
	ActiveProfile() config.Profile
	AgentProfile(project string) config.Profile
	AutoActive() bool
}

type Model struct {
	eng     Backend
	coder   coder.Coder
	updates <-chan struct{}
	view    engine.View

	width, height int
	tab           tab
	mode          mode
	focused       bool
	settings      bool
	settingsRow   int
	settingsEdit  bool
	// settingsOffered stops the first-launch settings page from reopening every sync.
	settingsOffered bool
	focusScroll     int
	// pendingG is the first g of gg, which jumps a diff to the top.
	pendingG bool
	help     bool
	// showQuiet shows each tab's quiet column: drafts on Board, reviewed MRs on Review.
	showQuiet [tabCount]bool
	// tabSelected remembers each tab's selection across tab switches.
	tabSelected [tabCount]string

	// Dev tab: the selected space, list instead of cards, and the open chat
	// (chatID is empty for a new space nobody has written in yet).
	devSel  string
	devList bool
	// devPart is the selected part row when devSel is an epic ("" for the epic itself).
	devPart string
	// pickingEpic lists repos for a new epic's home; newEpic means the input takes its key.
	pickingEpic bool
	newEpic     bool
	chat        bool
	chatID      string
	input       textinput.Model
	// A new space starts by picking its repo: picking shows the list,
	// addingRepo asks for a clone's path, newRepo is the pick ("" lets the agent choose).
	// openingTree lists the user's worktrees instead, filtered by the input.
	picking      bool
	pickRow      int
	addingRepo   bool
	newRepo      string
	openingTree  bool
	trees        []sweep.Worktree
	treesLoading bool
	treeRow      int
	// The ship sheet: open over a ready space's chat, its options, and whether
	// the input is editing the MR title.
	shipSheet    bool
	shipOpts     space.ShipOptions
	editingTitle bool

	// The worktree sweep screen.
	sweeping     bool
	sweepLoading bool
	sweepTrees   []sweep.Worktree
	sweepErr     string
	sweepRow     int
	sweepOffset  int
	sweepSel     map[string]bool

	query  string
	typing bool

	selected   string
	listOffset int
	colOffsets [maxColumns]int

	// pending is an action waiting for y; inflight maps MR keys to what's running on them.
	pending  *pendingAction
	inflight map[string]string
	flash    string
	flashBad bool
	frame    int

	showDiff bool
	diffRun  string
	diffText string
}

type pendingAction struct {
	prompt string
	key    string
	label  string
	run    func() tea.Msg
}

// ask holds an action that can't easily be undone until the user presses y.
func (m Model) ask(action pendingAction) (Model, tea.Cmd) {
	m.pending = &action
	return m, nil
}

// start runs an action that's cheap to undo straight away.
func (m Model) start(action pendingAction) (Model, tea.Cmd) {
	m.inflight[action.key] = action.label
	m.flash = ""
	return m, action.run
}

func New(eng Backend, cd coder.Coder) Model {
	applyTheme(eng.View().Config.UI.Theme)
	return Model{eng: eng, coder: cd, updates: eng.Updates(), view: eng.View(), mode: modeBoard, showQuiet: [tabCount]bool{}, inflight: map[string]string{}}
}

// scrollLines is how long the scrollable view on screen is.
func (m Model) scrollLines() int {
	m.focusScroll = 0
	switch {
	case m.tab == tabDev && m.chat && m.showDiff:
		return len(m.viewSpaceDiff(m.contentWidth()))
	case m.focused:
		return len(m.viewFocus(m.contentWidth()))
	}
	return 0
}

// scrollBy moves the scrollable view, stopping at its top and bottom.
func (m *Model) scrollBy(n int) {
	m.focusScroll = max(0, min(m.focusScroll+n, m.scrollLines()-m.bodyHeight()))
}

// scrollKey handles vim's paging keys: half and full pages, gg and G.
func (m *Model) scrollKey(k string) bool {
	page := m.bodyHeight()
	switch k {
	case "ctrl+d":
		m.scrollBy(page / 2)
	case "ctrl+u":
		m.scrollBy(-page / 2)
	case "ctrl+f", "pgdown":
		m.scrollBy(page)
	case "ctrl+b", "pgup":
		m.scrollBy(-page)
	case "G":
		m.scrollBy(m.scrollLines())
	case "g":
		if m.pendingG {
			m.focusScroll = 0
		}
		m.pendingG = !m.pendingG
		return true
	default:
		m.pendingG = false
		return false
	}
	m.pendingG = false
	return true
}

type updateMsg struct{}
type tickMsg struct{}

// doneMsg reports a finished background action on an MR.
type doneMsg struct {
	key string
	ok  string
	err error
}

type loginDoneMsg struct{ err error }

type diffMsg struct {
	run  string
	text string
	err  error
}

func (m Model) waitForUpdate() tea.Cmd {
	return func() tea.Msg {
		<-m.updates
		return updateMsg{}
	}
}

func tick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m Model) Init() tea.Cmd { return tea.Batch(m.waitForUpdate(), tick()) }

// ---------- derived data ----------

func (m Model) matches(mr pilot.MR) bool {
	if m.query == "" {
		return true
	}
	q := strings.ToLower(m.query)
	return strings.Contains(strings.ToLower(mr.Title), q) ||
		strings.Contains(strings.ToLower(mr.SourceBranch), q) ||
		strings.Contains(strings.ToLower(mr.Project), q) ||
		strings.Contains(fmt.Sprintf("!%d", mr.IID), q)
}

// stackUrgency is the order a stack takes its column from: its most urgent MR's.
var stackUrgency = []pilot.Group{pilot.GroupYourMove, pilot.GroupAgents, pilot.GroupReady, pilot.GroupWaiting, pilot.GroupDrafts, pilot.GroupParked}

// groups sorts the tab's MRs into columns. On the Board a stack's MRs stay
// together, parent first, in the column of the most urgent one.
func (m Model) groups() map[pilot.Group][]pilot.MR {
	groupOf := func(mr pilot.MR) pilot.Group {
		if _, ok := m.view.ActiveRun(mr.Key); ok {
			return pilot.GroupAgents
		}
		return mr.Group()
	}
	type unit struct {
		mrs   []pilot.MR
		lead  pilot.MR
		group pilot.Group
	}
	var units []unit
	stacks := map[string][]pilot.MR{}
	var stackKeys []string
	for _, mr := range m.mrs() {
		if !m.matches(mr) {
			continue
		}
		if m.tab == tabBoard && mr.Stack != "" {
			key := pilot.StackKey(mr)
			if _, ok := stacks[key]; !ok {
				stackKeys = append(stackKeys, key)
			}
			stacks[key] = append(stacks[key], mr)
			continue
		}
		units = append(units, unit{mrs: []pilot.MR{mr}, lead: mr, group: groupOf(mr)})
	}
	for _, key := range stackKeys {
		var ordered []pilot.MR
		for _, node := range pilot.StackTree(stacks[key]) {
			ordered = append(ordered, node.MR)
		}
		u := unit{mrs: ordered, lead: ordered[0], group: groupOf(ordered[0])}
		for _, mr := range ordered {
			if slices.Index(stackUrgency, groupOf(mr)) < slices.Index(stackUrgency, u.group) {
				u.lead, u.group = mr, groupOf(mr)
			}
		}
		units = append(units, u)
	}
	slices.SortStableFunc(units, func(a, b unit) int {
		if d := int(a.lead.Attention()) - int(b.lead.Attention()); d != 0 {
			return d
		}
		return b.lead.UpdatedAt.Compare(a.lead.UpdatedAt)
	})
	out := map[pilot.Group][]pilot.MR{}
	for _, u := range units {
		out[u.group] = append(out[u.group], u.mrs...)
	}
	return out
}

// order is every selectable MR in display order for the current mode.
func (m Model) order() []pilot.MR {
	groups := m.groups()
	var out []pilot.MR
	for _, g := range m.columns() {
		out = append(out, groups[g]...)
	}
	return out
}

func (m Model) current() (pilot.MR, bool) {
	order := m.order()
	for _, mr := range order {
		if mr.Key == m.selected {
			return mr, true
		}
	}
	if len(order) > 0 {
		return order[0], true
	}
	return pilot.MR{}, false
}

func (m Model) wide() bool  { return m.contentWidth() >= wideEnough }
func (m Model) board() bool { return m.mode == modeBoard && m.wide() }

func (m Model) contentWidth() int { return min(m.width, maxWidth) }

// ---------- update ----------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case updateMsg:
		m.view = m.eng.View()
		if m.view.Config.UI.Theme != currentTheme {
			applyTheme(m.view.Config.UI.Theme)
		}
		m.offerSettings()
		m.reselect()
		return m, m.waitForUpdate()
	case tickMsg:
		m.frame++
		return m, tick()
	case epicCreatedMsg:
		delete(m.inflight, "new-epic")
		m.chat, m.newEpic = false, false
		m.devSel, m.devPart = msg.s.ID, ""
		return m.jumpInEpic(msg.s)
	case doneMsg:
		delete(m.inflight, msg.key)
		if msg.err != nil {
			m.setFlash(msg.err.Error(), true)
		} else {
			m.setFlash(msg.ok, false)
		}
		return m, nil
	case sweepLoadedMsg:
		m.sweepLoading, m.sweepTrees, m.sweepErr = false, msg.trees, ""
		if msg.err != nil {
			m.sweepErr = msg.err.Error()
		}
		m.sweepSel = map[string]bool{}
		for _, t := range msg.trees {
			m.sweepSel[t.Path] = t.Safe
		}
		m.sweepRow = min(m.sweepRow, max(0, len(m.sweepOrder())-1))
		return m, nil
	case sweepRemovedMsg:
		delete(m.inflight, "sweep")
		if msg.err != nil {
			m.setFlash(msg.err.Error(), true)
		} else {
			m.setFlash(fmt.Sprintf("Removed %d worktree%s.", msg.removed, plural(msg.removed)), false)
		}
		m.sweepLoading = true
		return m, m.loadSweep()
	case backToBoardMsg:
		delete(m.inflight, msg.key)
		m.switchTab(tabBoard)
		m.selected = msg.mr
		m.reselect()
		return m, nil
	case spaceOpenedMsg:
		delete(m.inflight, msg.key)
		m.switchTab(tabDev)
		m.chat, m.chatID, m.devSel, m.input = true, msg.id, msg.id, newInput()
		m.picking, m.openingTree = false, false
		m.input.Placeholder = msg.prompt
		if msg.note != "" {
			m.setFlash(msg.note, false)
		}
		return m, nil
	case treesLoadedMsg:
		m.trees, m.treesLoading = msg.trees, false
		if msg.err != nil {
			m.setFlash(msg.err.Error(), true)
		}
		return m, nil
	case jumpDoneMsg:
		if msg.err != nil {
			m.setFlash("Claude exited: "+msg.err.Error(), true)
		}
		id := msg.id
		return m, func() tea.Msg {
			_ = m.eng.SpaceSync(id)
			return updateMsg{}
		}
	case loginDoneMsg:
		if msg.err != nil {
			m.setFlash("Sign-in didn't finish: "+msg.err.Error(), true)
		} else {
			m.settings = false
			m.setFlash("Signed in. Checking the account…", false)
		}
		return m, func() tea.Msg {
			m.eng.RefreshProfiles(context.Background())
			return updateMsg{}
		}
	case diffMsg:
		m.diffRun, m.diffText = msg.run, msg.text
		if msg.err != nil {
			m.diffText = "Couldn't load the diff: " + msg.err.Error()
		}
		return m, nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	m.reselect()
	return m, nil
}

// reselect keeps the selection on a visible MR and scrolls it into view.
func (m *Model) reselect() {
	mr, ok := m.current()
	if !ok {
		m.selected = ""
		return
	}
	m.selected = mr.Key
	m.scrollIntoView()
}

func (m *Model) setFlash(text string, bad bool) { m.flash, m.flashBad = text, bad }

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()

	if m.pending != nil {
		action := m.pending
		m.pending = nil
		if k == "y" {
			m.inflight[action.key] = action.label
			m.flash = ""
			return m, action.run
		}
		m.setFlash("Cancelled.", false)
		return m, nil
	}

	if m.typing {
		switch msg.Type {
		case tea.KeyEsc:
			m.typing, m.query = false, ""
		case tea.KeyEnter:
			m.typing = false
		case tea.KeyBackspace:
			if r := []rune(m.query); len(r) > 0 {
				m.query = string(r[:len(r)-1])
			}
		case tea.KeyRunes, tea.KeySpace:
			m.query += string(msg.Runes)
		}
		m.reselect()
		return m, nil
	}

	m.flash = ""
	// Review and Merged MRs aren't yours to change: only opening, and on Merged, reverting.
	if (m.tab == tabReview || m.tab == tabMerged) && !m.sweeping && !m.settings && len(k) == 1 && strings.Contains("aynxdgtmOwu", k) {
		return m, nil
	}
	if m.help {
		m.help = false
		return m, nil
	}
	if m.settings {
		return m.handleSettingsKey(msg)
	}
	if m.sweeping {
		return m.handleSweepKey(k)
	}
	if m.tab == tabDev {
		if next, cmd, handled := m.handleDevKey(msg); handled {
			return next, cmd
		}
	}

	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.help = true
	case "esc":
		switch {
		case m.showDiff:
			m.showDiff = false
		case m.focused:
			m.focused = false
		case m.query != "":
			m.query = ""
		}
	case "tab", "L":
		m.switchTab((m.tab + 1) % tabCount)
	case "shift+tab", "H":
		m.switchTab((m.tab + tabCount - 1) % tabCount)
	case "1", "2", "3", "4", "5":
		m.jumpToColumn(int(k[0] - '1'))
	case "v":
		if !m.focused {
			m.mode = 1 - m.mode
			if m.mode == modeBoard && !m.wide() {
				m.setFlash("The board needs a terminal at least 120 columns wide.", true)
			}
		}
	case "/":
		m.typing, m.focused = true, false
	case "D":
		m.showQuiet[m.tab] = !m.showQuiet[m.tab]
	case "A":
		if !m.view.Config.Agents.AutoOn() {
			m.setFlash("Automatic agents are off in config.toml ([agents] auto).", true)
			break
		}
		m.eng.ToggleAuto()
		if m.eng.AutoActive() {
			m.setFlash("Agents will start on their own for new feedback.", false)
		} else {
			m.setFlash("Paused: new feedback won't start agents until you press A again.", false)
		}
	case "R":
		m.eng.RequestRefresh()
		m.setFlash("Refreshing from GitLab…", false)
	case "W":
		return m.openSweep()
	case ",":
		m = m.openSettings()
	case "O":
		if mr, ok := m.current(); ok && m.focused {
			m.eng.CycleRepoProfile(mr.Project)
		}
	case "j", "down":
		if m.focused {
			m.scrollBy(1)
		} else {
			m.moveVertical(1)
		}
	case "k", "up":
		if m.focused {
			m.scrollBy(-1)
		} else {
			m.moveVertical(-1)
		}
	case "ctrl+d", "ctrl+u", "ctrl+f", "ctrl+b", "G":
		if m.focused {
			m.scrollKey(msg.String())
		}
	case "h", "left":
		m.moveColumn(-1)
	case "l", "right":
		m.moveColumn(1)
	case "home":
		if order := m.order(); len(order) > 0 {
			m.selected = order[0].Key
		}
	case "end":
		if order := m.order(); len(order) > 0 {
			m.selected = order[len(order)-1].Key
		}
	case "enter":
		if _, ok := m.current(); ok {
			m.focused, m.focusScroll = true, 0
		}
	case "o":
		if mr, ok := m.current(); ok {
			openURL(mr.WebURL)
		}
	case "p":
		if mr, ok := m.current(); ok && mr.Pipeline != nil {
			openURL(mr.Pipeline.WebURL)
		}
	case "r":
		if mr, ok := m.current(); ok && m.tab == tabMerged && mr.Merged != nil && m.inflight[mr.Key] == "" {
			prompt := fmt.Sprintf("Open an MR reverting !%d into %s? heron makes a revert branch and opens the MR; nothing merges until you do.", mr.IID, mr.TargetBranch)
			return m.ask(pendingAction{prompt: prompt, key: mr.Key, label: "opening a revert", run: m.revert(mr)})
		}
	case "a":
		if mr, ok := m.current(); ok {
			if run, err := m.eng.StartAgent(mr.Key); err != nil {
				m.setFlash(err.Error(), true)
			} else {
				m.setFlash(fmt.Sprintf("Agent started on !%d.", run.IID), false)
			}
		}
	case "y":
		if run, ok := m.selectedRun(agent.StatusNeedsYou); ok {
			next, cmd := m.ask(pendingAction{prompt: approvePrompt(run), key: run.Key, label: "pushing", run: m.approve(run)})
			return next, cmd
		}
	case "n":
		if run, ok := m.selectedRun(agent.StatusNeedsYou); ok {
			next, cmd := m.ask(pendingAction{prompt: fmt.Sprintf("Discard the agent's work on !%d?", run.IID), key: run.Key, label: "discarding", run: m.discard(run)})
			return next, cmd
		}
	case "x":
		if run, ok := m.selectedRun(agent.StatusWorking); ok {
			if err := m.eng.StopRun(run.ID); err != nil {
				m.setFlash(err.Error(), true)
			}
		}
	case "d":
		if run, ok := m.selectedRun(agent.StatusNeedsYou); ok {
			m.focused, m.showDiff, m.focusScroll = true, true, 0
			if m.diffRun != run.ID {
				m.diffText = ""
				return m, m.loadDiff(run.ID)
			}
		}
	case "g":
		if m.focused {
			m.scrollKey("g")
			break
		}
		if mr, ok := m.current(); ok && m.inflight[mr.Key] == "" {
			next, cmd := m.start(pendingAction{key: mr.Key, label: "requesting reviews", run: m.requestReviews(mr)})
			return next, cmd
		}
	case "t":
		if mr, ok := m.current(); ok && m.inflight[mr.Key] == "" {
			label := "marking ready"
			if !mr.Draft {
				label = "marking draft"
			}
			next, cmd := m.start(pendingAction{key: mr.Key, label: label, run: m.setDraft(mr, !mr.Draft)})
			return next, cmd
		}
	case "u":
		if mr, ok := m.current(); ok && m.inflight[mr.Key] == "" {
			if run, ok := m.latestRun(mr.Key); ok && run.Undoable() {
				id := run.ID
				next, cmd := m.ask(pendingAction{
					prompt: fmt.Sprintf("Undo the rebase of !%d? Force-pushes %s back to %s.", mr.IID, run.Branch, run.BaseSHA[:min(len(run.BaseSHA), 9)]),
					key:    mr.Key, label: "undoing",
					run: func() tea.Msg {
						ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
						defer cancel()
						if err := m.eng.UndoRun(ctx, id); err != nil {
							return doneMsg{key: mr.Key, err: err}
						}
						return doneMsg{key: mr.Key, ok: fmt.Sprintf("!%d is back where it was before the rebase.", mr.IID)}
					},
				})
				return next, cmd
			}
		}
	case "e":
		if mr, ok := m.current(); ok && mr.Epic != "" {
			return m.openEpicFromBoard(mr), nil
		}
	case "w":
		if mr, ok := m.current(); ok && m.inflight[mr.Key] == "" {
			if _, mapped := m.view.Config.Repos[mr.Project]; !mapped {
				m.setFlash(mr.Project+" has no local clone in config.toml.", true)
				break
			}
			next, cmd := m.start(pendingAction{key: mr.Key, label: "checking out", run: m.sendToDev(mr)})
			return next, cmd
		}
	case "m":
		mr, ok := m.current()
		switch {
		case !ok || m.inflight[mr.Key] != "":
		case !mr.Mergeable():
			reason, _ := mr.Reason()
			m.setFlash(fmt.Sprintf("!%d can't be merged yet: %s.", mr.IID, reason), true)
		default:
			m.pending = &pendingAction{prompt: fmt.Sprintf("Merge !%d into %s?", mr.IID, mr.TargetBranch), key: mr.Key, label: "merging", run: m.merge(mr)}
		}
	}
	m.reselect()
	return m, nil
}

func (m Model) selectedRun(want agent.Status) (agent.Run, bool) {
	mr, ok := m.current()
	if !ok {
		return agent.Run{}, false
	}
	run, ok := m.view.ActiveRun(mr.Key)
	return run, ok && run.Status == want
}

func approvePrompt(run agent.Run) string {
	parts := []string{}
	switch {
	case run.Rebase:
		parts = append(parts, fmt.Sprintf("force-push %s rebased onto %s", run.Branch, run.Target))
	case run.MergeParent:
		parts = append(parts, fmt.Sprintf("push %s with %s merged in (no force)", run.Branch, run.Target))
	case run.Commits > 0:
		parts = append(parts, fmt.Sprintf("push %d commit%s to %s", run.Commits, plural(run.Commits), run.Branch))
	}
	if n := repliesToPost(run); n > 0 {
		parts = append(parts, fmt.Sprintf("reply on %d thread%s", n, plural(n)))
	}
	if run.ReReview && run.Commits > 0 {
		parts = append(parts, "ask the review bots again")
	}
	if len(parts) == 0 {
		return fmt.Sprintf("Close the agent run on !%d? Nothing will be posted.", run.IID)
	}
	text := strings.Join(parts, ", ")
	return fmt.Sprintf("On !%d: %s?", run.IID, strings.ToUpper(text[:1])+text[1:])
}

func repliesToPost(run agent.Run) int {
	n := 0
	if run.Report != nil {
		for _, t := range run.Report.Threads {
			if strings.TrimSpace(t.Reply) != "" {
				n++
			}
		}
	}
	return n
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (m Model) approve(run agent.Run) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := m.eng.ApproveRun(ctx, run.ID); err != nil {
			return doneMsg{key: run.Key, err: fmt.Errorf("!%d: %w", run.IID, err)}
		}
		return doneMsg{key: run.Key, ok: fmt.Sprintf("Pushed !%d.", run.IID)}
	}
}

func (m Model) discard(run agent.Run) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := m.eng.DiscardRun(ctx, run.ID); err != nil {
			return doneMsg{key: run.Key, err: err}
		}
		return doneMsg{key: run.Key, ok: fmt.Sprintf("Discarded the agent's work on !%d.", run.IID)}
	}
}

func (m Model) loadDiff(id string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		text, err := m.eng.RunDiff(ctx, id)
		return diffMsg{run: id, text: text, err: err}
	}
}

func (m *Model) moveVertical(delta int) {
	if m.board() {
		col := m.columnOf(m.selected)
		cards := m.groups()[m.columns()[col]]
		i := slices.IndexFunc(cards, func(mr pilot.MR) bool { return mr.Key == m.selected })
		if j := i + delta; i >= 0 && j >= 0 && j < len(cards) {
			m.selected = cards[j].Key
		}
		return
	}
	order := m.order()
	i := slices.IndexFunc(order, func(mr pilot.MR) bool { return mr.Key == m.selected })
	if j := i + delta; i >= 0 && j >= 0 && j < len(order) {
		m.selected = order[j].Key
	}
}

// moveColumn jumps to the nearest non-empty board column, keeping the row when it can.
func (m *Model) moveColumn(delta int) {
	if !m.board() || m.focused {
		return
	}
	groups := m.groups()
	col := m.columnOf(m.selected)
	row := max(0, slices.IndexFunc(groups[m.columns()[col]], func(mr pilot.MR) bool { return mr.Key == m.selected }))
	for c := col + delta; c >= 0 && c < len(m.columns()); c += delta {
		if cards := groups[m.columns()[c]]; len(cards) > 0 {
			m.selected = cards[min(row, len(cards)-1)].Key
			return
		}
	}
}

func (m Model) columnOf(key string) int {
	groups := m.groups()
	for c, g := range m.columns() {
		if slices.ContainsFunc(groups[g], func(mr pilot.MR) bool { return mr.Key == key }) {
			return c
		}
	}
	return 0
}

func (m *Model) scrollIntoView() {
	if m.width == 0 {
		return
	}
	height := m.bodyHeight()
	if m.board() {
		col := m.columnOf(m.selected)
		_, top, bottom := m.columnLines(m.groups()[m.columns()[col]], m.boardColWidth())
		// Room for the column header and a more-above and more-below line.
		room := max(1, height-5)
		switch {
		case top < 0:
		case top < m.colOffsets[col]:
			m.colOffsets[col] = top
		case bottom >= m.colOffsets[col]+room:
			m.colOffsets[col] = bottom - room + 1
		}
		return
	}
	_, line := m.listLines(m.listWidth())
	switch {
	case line < 0:
	case line-1 < m.listOffset:
		m.listOffset = max(0, line-1)
	case line >= m.listOffset+height:
		m.listOffset = line - height + 1
	}
}

func (m Model) merge(mr pilot.MR) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if _, err := m.eng.Merge(ctx, mr.Key); err != nil {
			return doneMsg{key: mr.Key, err: fmt.Errorf("merge failed: %w", err)}
		}
		return doneMsg{key: mr.Key, ok: fmt.Sprintf("Merged !%d.", mr.IID)}
	}
}

func openURL(url string) {
	if !strings.HasPrefix(url, "https://") {
		return
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	_ = exec.Command(opener, url).Start()
}

func (m Model) setDraft(mr pilot.MR, draft bool) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := m.eng.SetDraft(ctx, mr.Key, draft); err != nil {
			return doneMsg{key: mr.Key, err: fmt.Errorf("!%d: %w", mr.IID, err)}
		}
		if draft {
			return doneMsg{key: mr.Key, ok: fmt.Sprintf("!%d is a draft now.", mr.IID)}
		}
		return doneMsg{key: mr.Key, ok: fmt.Sprintf("!%d is ready for review.", mr.IID)}
	}
}

type spaceOpenedMsg struct{ key, id, prompt, note string }

func (m Model) sendToDev(mr pilot.MR) func() tea.Msg {
	return func() tea.Msg {
		s, err := m.eng.SpaceFromMR(mr.Key)
		if err != nil {
			return doneMsg{key: mr.Key, err: fmt.Errorf("!%d: %w", mr.IID, err)}
		}
		return spaceOpenedMsg{key: mr.Key, id: s.ID, prompt: "What should change on this MR?"}
	}
}

func (m Model) revert(mr pilot.MR) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		revert, err := m.eng.RevertMR(ctx, mr.Key)
		if err != nil {
			return doneMsg{key: mr.Key, err: fmt.Errorf("!%d: %w", mr.IID, err)}
		}
		openURL(revert.WebURL)
		return doneMsg{key: mr.Key, ok: fmt.Sprintf("Opened !%d reverting !%d; it's open in your browser.", revert.IID, mr.IID)}
	}
}

func (m Model) requestReviews(mr pilot.MR) func() tea.Msg {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := m.eng.RequestReviews(ctx, mr.Key); err != nil {
			return doneMsg{key: mr.Key, err: fmt.Errorf("!%d: %w", mr.IID, err)}
		}
		return doneMsg{key: mr.Key, ok: fmt.Sprintf("Asked %s to review !%d.", m.view.Config.BotNames(), mr.IID)}
	}
}

// jumpToColumn selects the first MR in a board column (or list group), counted from 0.
func (m *Model) jumpToColumn(col int) {
	cols := m.columns()
	if col >= len(cols) {
		if col == len(cols) {
			m.setFlash(fmt.Sprintf("%s is hidden; press D to show it.", m.quietName()), false)
		}
		return
	}
	g := cols[col]
	cards := m.groups()[g]
	if len(cards) == 0 {
		m.setFlash(fmt.Sprintf("Nothing in %s right now.", strings.ToLower(pilot.GroupNames[g])), false)
		return
	}
	m.focused, m.showDiff = false, false
	m.selected = cards[0].Key
}

// switchTab moves to another tab, keeping each tab's selection.
func (m *Model) switchTab(t tab) {
	m.tabSelected[m.tab] = m.selected
	m.tab = t
	m.selected, m.focused, m.showDiff = m.tabSelected[m.tab], false, false
	// A filter is per tab; the Dev tab doesn't show one, so it would hide spaces silently.
	m.query = ""
	m.colOffsets, m.listOffset = [maxColumns]int{}, 0
}

func (m Model) quietName() string {
	switch m.tab {
	case tabReview:
		return "Reviewed"
	case tabMerged:
		return "Earlier"
	}
	return "Parked"
}

// offerSettings opens settings on the very first launch only, so a new user
// can sign in and add repos; after that heron flags problems in the header.
func (m *Model) offerSettings() {
	if m.settingsOffered || m.view.State.SeenAccounts || m.view.Offline || len(m.view.Config.Profiles) == 0 {
		return
	}
	m.settingsOffered = true
	*m = m.openSettings()
	m.eng.MarkAccountsSeen()
}

package tui

import (
	"context"
	"fmt"
	"github.com/mrberggg/heron/internal/coder"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

var devColumns = []space.Column{space.ColumnNeedsYou, space.ColumnWorking, space.ColumnReady, space.ColumnParked}

func devColumnColor(col space.Column) lipgloss.TerminalColor {
	return map[space.Column]lipgloss.TerminalColor{
		space.ColumnNeedsYou: toneColors[pilot.ToneWarn],
		space.ColumnWorking:  colorFocus,
		space.ColumnReady:    toneColors[pilot.ToneOK],
		space.ColumnParked:   colorDim,
	}[col]
}

var devColumnEmpty = map[space.Column]string{
	space.ColumnNeedsYou: "Nothing waiting on you. Press n to start a space.",
	space.ColumnWorking:  "No agents working.",
	space.ColumnReady:    "Nothing ready to ship.",
	space.ColumnParked:   "No parked chats.",
}

const spaceDiffPrefix = "space:"

func newInput() textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "A Jira key, or describe the change…"
	in.CharLimit = 4000
	in.Focus()
	return in
}

// devColumn is where a space sits on the Dev board. An epic with every part
// on the Board stays in the quiet column, so you can still pick it up to
// start the next part.
func devColumn(s space.Space) space.Column {
	if c := s.Column(); c != space.ColumnShipped || !s.IsEpic() {
		return c
	}
	return space.ColumnParked
}

// devSpaces groups spaces by column, newest activity first. A part's send
// sheet space shows inside its epic, not on its own.
func (m Model) devSpaces() map[space.Column][]space.Space {
	out := map[space.Column][]space.Space{}
	for _, s := range m.view.Spaces {
		if s.Parent != "" {
			continue
		}
		if m.query != "" && !strings.Contains(strings.ToLower(s.Label()+" "+s.Ticket+" "+s.Branch), strings.ToLower(m.query)) {
			continue
		}
		out[devColumn(s)] = append(out[devColumn(s)], s)
	}
	return out
}

func (m Model) devOrder() []space.Space {
	groups := m.devSpaces()
	var out []space.Space
	for _, c := range devColumns {
		out = append(out, groups[c]...)
	}
	return out
}

func (m Model) currentSpace() (space.Space, bool) {
	id := m.devSel
	if m.chat {
		id = m.chatID
	}
	for _, s := range m.view.Spaces {
		if s.ID == id {
			return s, true
		}
	}
	if m.chat {
		return space.Space{}, false
	}
	if order := m.devOrder(); len(order) > 0 {
		return order[0], true
	}
	return space.Space{}, false
}

// devNeedsYou counts spaces waiting on the user, for the tab's badge.
func (m Model) devNeedsYou() int {
	n := 0
	for _, s := range m.view.Spaces {
		if c := devColumn(s); s.Parent == "" && (c == space.ColumnNeedsYou || c == space.ColumnReady) {
			n++
		}
	}
	return n
}

func spaceGlyph(s space.Space, frame int) (string, pilot.Tone) {
	if s.IsEpic() && s.Error == "" {
		switch devColumn(s) {
		case space.ColumnWorking:
			return spinner[frame%len(spinner)], pilot.ToneInfo
		case space.ColumnReady:
			return "✓", pilot.ToneOK
		case space.ColumnParked:
			return "○", pilot.ToneIdle
		}
		return "◆", pilot.ToneWarn
	}
	switch {
	case s.Busy:
		return spinner[frame%len(spinner)], pilot.ToneInfo
	case s.Error != "":
		return "✗", pilot.ToneBad
	case s.State == space.StateParked:
		return "○", pilot.ToneIdle
	case s.State == space.StateReady:
		return "✓", pilot.ToneOK
	}
	return "◆", pilot.ToneWarn
}

func spaceTag(s space.Space) string {
	if s.IsEpic() {
		return epicTag(s)
	}
	tag := s.Ticket
	if tag == "" {
		tag = "no ticket"
	}
	if s.Repo != "" {
		tag += " · " + pilot.MR{Project: s.Repo}.RepoName()
	}
	return tag
}

func spaceCost(s space.Space) string {
	if s.CostUSD == 0 && s.Active == 0 {
		return ""
	}
	return fmt.Sprintf("$%.2f · %s", s.CostUSD, s.Active.Round(time.Minute).String())
}

// ---------- views ----------

func (m Model) viewDev(w int) []string {
	if m.chat {
		switch {
		case m.showDiff:
			return m.viewSpaceDiff(w)
		case m.shipSheet:
			return m.viewShip(w)
		}
		return m.viewChat(w)
	}
	height := m.bodyHeight()
	lw := m.listWidth()
	var left []string
	if m.devList || !m.wide() {
		left = m.devListLines(lw)
	} else {
		left = m.viewDevBoard(lw, height)
	}
	left = padLines(left, height, lw)
	if !m.wide() {
		return left
	}
	pane := padLines(m.viewSpaceDetail(paneWidth, height), height, paneWidth)
	divider := lipgloss.NewStyle().Foreground(colorLine).Render("│")
	out := make([]string, height)
	for i := range out {
		out[i] = left[i] + divider + pane[i]
	}
	return out
}

func (m Model) viewDevBoard(w, height int) []string {
	const gutter = 2
	colW := (w - 2 - gutter*(len(devColumns)-1)) / len(devColumns)
	groups := m.devSpaces()
	selected, _ := m.currentSpace()
	columns := make([][]string, len(devColumns))
	for c, col := range devColumns {
		cards := groups[col]
		color := devColumnColor(col)
		lines := []string{
			spread(lipgloss.NewStyle().Foreground(color).Bold(true).Render(space.ColumnNames[col]), muted.Render(fmt.Sprint(len(cards))), colW),
			lipgloss.NewStyle().Foreground(color).Render(strings.Repeat("━", colW)),
		}
		if len(cards) == 0 {
			box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorFaint).Foreground(colorDim).Width(colW-2).Padding(0, 1)
			lines = append(lines, strings.Split(box.Render(strings.Join(wrap(devColumnEmpty[col], colW-4, 4), "\n")), "\n")...)
		}
		for i, s := range cards {
			card := m.spaceCard(s, colW, s.ID == selected.ID)
			if i > 0 && len(lines)+len(card) > height-2 {
				lines = append(lines, dim.Render(fmt.Sprintf("↓ %d more", len(cards)-i)))
				break
			}
			lines = append(lines, card...)
		}
		columns[c] = padLines(lines, height-1, colW)
	}
	out := []string{""}
	for i := 0; i < height-1; i++ {
		parts := make([]string, len(devColumns))
		for c := range columns {
			parts[c] = columns[c][i]
		}
		out = append(out, " "+strings.Join(parts, strings.Repeat(" ", gutter)))
	}
	return out
}

func (m Model) spaceCard(s space.Space, w int, selected bool) []string {
	if s.IsEpic() {
		return m.epicCard(s, w, selected)
	}
	inner := w - 4
	glyph, glyphTone := spaceGlyph(s, m.frame)
	titleStyle, reasonStyle, border := fg, tone(glyphTone), colorLine
	if s.Column() == space.ColumnParked {
		titleStyle, reasonStyle, border = muted, dim, colorFaint
	}
	if selected {
		titleStyle, border = bright, colorFocus
	}
	title := wrap(s.Label(), inner, 2)
	for len(title) < 2 {
		title = append(title, "")
	}
	body := []string{
		spread(tone(glyphTone).Render(glyph)+" "+muted.Render(ansi.Truncate(spaceTag(s), inner-8, "…")), dim.Render(pilot.Ago(s.UpdatedAt)), inner),
		titleStyle.Render(fit(title[0], inner)),
		titleStyle.Render(fit(title[1], inner)),
		reasonStyle.Render(fit(s.Reason(), inner)),
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Width(w - 2)
	return strings.Split(box.Render(strings.Join(body, "\n")), "\n")
}

func (m Model) devListLines(w int) []string {
	inner := w - 4
	groups := m.devSpaces()
	selected, _ := m.currentSpace()
	lines := []string{""}
	for _, col := range devColumns {
		spaces := groups[col]
		name := lipgloss.NewStyle().Foreground(devColumnColor(col)).Bold(true).Render(space.ColumnNames[col])
		lines = append(lines, "  "+name+"  "+muted.Render(fmt.Sprint(len(spaces))))
		if len(spaces) == 0 {
			lines = append(lines, "  "+dim.Render(devColumnEmpty[col]))
		}
		for _, s := range spaces {
			glyph, glyphTone := spaceGlyph(s, m.frame)
			titleStyle, rowBg := fg, lipgloss.NewStyle()
			if s.ID == selected.ID {
				titleStyle, rowBg = bright.Background(colorSelBg), rowBg.Background(colorSelBg)
			}
			const tagW, reasonW, ageW = 22, 28, 5
			titleW := max(10, inner-tagW-reasonW-ageW-8)
			row := rowBg.Render(tone(glyphTone).Render(glyph)+" ") +
				rowBg.Render(muted.Render(fit(spaceTag(s), tagW))+"  ") +
				titleStyle.Render(fit(s.Label(), titleW)) + rowBg.Render("  ") +
				rowBg.Render(tone(glyphTone).Render(fit(s.Reason(), reasonW))+"  ") +
				rowBg.Render(dim.Render(fitRight(pilot.Ago(s.UpdatedAt), ageW)))
			lines = append(lines, "  "+row)
			if s.IsEpic() {
				lines = append(lines, m.epicPartLines(s, inner, s.ID == selected.ID)...)
			}
		}
		lines = append(lines, "")
	}
	return lines
}

func (m Model) viewSpaceDetail(w, height int) []string {
	s, ok := m.currentSpace()
	if ok && s.IsEpic() {
		return m.viewEpicDetail(s, w, height)
	}
	pad := "  "
	inner := w - 4
	if !ok {
		return []string{"", pad + bright.Render("Dev"), pad + muted.Render("Each space is one change: a chat that plans it, then a worktree where an agent builds it."), "", pad + key("n", true) + " " + fg.Render("Start a space")}
	}
	lines := []string{"", pad + muted.Render(ansi.Truncate(spaceTag(s)+" · "+pilot.Ago(s.UpdatedAt), inner, "…"))}
	for _, l := range wrap(s.Label(), inner, 3) {
		lines = append(lines, pad+bright.Render(l))
	}
	if s.Branch != "" {
		lines = append(lines, pad+dim.Render(ansi.Truncate(s.Branch+" → "+s.Base, inner, "…")))
	}
	glyph, glyphTone := spaceGlyph(s, m.frame)
	lines = append(lines, "")
	for i, l := range wrap(s.Reason(), inner-2, 3) {
		prefix := "  "
		if i == 0 {
			prefix = tone(glyphTone).Render(glyph) + " "
		}
		lines = append(lines, pad+prefix+tone(glyphTone).Render(l))
	}
	if text := s.LastAgent(); text != "" && !s.Busy {
		body := []string{}
		for _, l := range wrap(text, inner-4, 8) {
			body = append(body, fg.Render(l))
		}
		if s.Suggestion != "" {
			body = append(body, "", muted.Render(ansi.Truncate("suggests: "+s.Suggestion, inner-4, "…")))
		}
		border := colorLine
		if s.Column() == space.ColumnNeedsYou {
			border = toneColors[pilot.ToneWarn]
		}
		box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Width(inner - 2)
		lines = append(lines, "")
		for _, l := range strings.Split(box.Render(strings.Join(body, "\n")), "\n") {
			lines = append(lines, pad+l)
		}
	}
	if len(s.Plan) > 0 {
		lines = append(lines, "", pad+dim.Render("PLAN"))
		lines = append(lines, m.planLines(s, inner, pad)...)
	}

	footer := []string{}
	if cost := spaceCost(s); cost != "" {
		footer = append(footer, pad+dim.Render(cost), "")
	}
	footer = append(footer, pad+dim.Render("NEXT"))
	for _, a := range spaceActions(s) {
		label := muted.Render(a.label)
		if a.primary {
			label = fg.Render(a.label)
		}
		footer = append(footer, pad+key(a.key, a.primary)+" "+label)
	}
	footer = append(footer, "")
	for len(lines)+len(footer) < height {
		lines = append(lines, "")
	}
	return append(lines, footer...)
}

func (m Model) planLines(s space.Space, inner int, pad string) []string {
	var out []string
	for i, step := range s.Plan {
		mark, style := fmt.Sprintf("%d.", i+1), fg
		if s.Created() {
			mark, style = "·", muted
			if step.Done {
				mark, style = "✓", dim
			}
		}
		for j, l := range wrap(step.Step, inner-3, 2) {
			if j > 0 {
				mark = " "
			}
			out = append(out, pad+dim.Render(fit(mark, 3))+style.Render(l))
		}
	}
	return out
}

func spaceActions(s space.Space) []action {
	actions := spaceActionsFor(s)
	if s.Adopted {
		for i, a := range actions {
			if a.key == "X" {
				actions[i].label = "Close: the worktree and branch stay"
			}
		}
	}
	if !s.FromMR() || s.Adopted {
		if s.FromMR() && !s.Busy {
			actions = append(actions, action{key: "b", label: "Back to Board: close the space, show the MR"})
		}
		return actions
	}
	// A space on an existing MR goes back to the Board rather than being discarded.
	out := []action{}
	for _, a := range actions {
		if a.key != "X" {
			out = append(out, a)
		}
	}
	if !s.Busy {
		out = append(out, action{key: "b", label: "Back to Board: close the space, the MR stays as it is"})
	}
	return out
}

func spaceActionsFor(s space.Space) []action {
	switch {
	case s.Busy:
		return []action{{key: "enter", label: "Open the chat", primary: true}, {key: "x", label: "Stop the agent"}}
	case s.State == space.StateParked:
		return []action{{key: "enter", label: "Open it again", primary: true}, {key: "p", label: "Unpark"}, {key: "X", label: "Discard"}}
	case !s.Created():
		open := action{key: "enter", label: "Answer in the chat", primary: true}
		if s.PlanReady {
			open.label = "Open, then ctrl+s to create the worktree"
		}
		return []action{open, {key: "o", label: "Jump in: open its Claude session"}, {key: "p", label: "Park for later"}, {key: "X", label: "Discard"}}
	case s.State == space.StateReady:
		return []action{{key: "s", label: "Ship: checks, push, open the MR", primary: true}, {key: "d", label: "View the diff"},
			{key: "c", label: "Chat: ask for changes"}, {key: "o", label: "Jump in: open its Claude session"},
			{key: "p", label: "Park: set aside, keep the worktree"}, {key: "X", label: "Discard the space and its branch"}}
	}
	return []action{{key: "enter", label: "Answer the agent", primary: true}, {key: "d", label: "Diff so far"},
		{key: "o", label: "Jump in: open its Claude session"}, {key: "p", label: "Park: set aside, keep the worktree"}, {key: "X", label: "Discard"}}
}

func (m Model) viewChat(w int) []string {
	height := m.bodyHeight()
	s, exists := m.currentSpace()
	if !exists && m.newRepo != "" {
		s.Repo, s.Base = m.newRepo, m.view.Config.Repos[m.newRepo].BaseBranch()
	}
	sideW := min(48, w/3)
	mainW := w - sideW - 1
	inner := mainW - 4

	header := "New space"
	switch {
	case m.newEpic && !exists:
		header = "New epic in " + pilot.MR{Project: m.newRepo}.RepoName()
	case m.pickingEpic:
		header = "New epic"
	}
	if exists {
		header = s.Label()
	}
	top := []string{"", "  " + dim.Render("esc ←  ") + bright.Render(ansi.Truncate(header, inner-8, "…"))}
	if exists && s.Branch != "" {
		top = append(top, "  "+muted.Render(ansi.Truncate(spaceTag(s)+" · "+s.Branch+" → "+s.Base, inner, "…")))
	} else if !exists && (m.newEpic || m.pickingEpic) {
		top = append(top, "  "+muted.Render("heron makes a home checkout for the epic and opens Claude there. Parts are"),
			"  "+muted.Render("worktrees on branches starting with the key, made in that conversation."))
	} else if !exists {
		top = append(top, "  "+muted.Render("Nothing is created until you press ctrl+s."))
	}
	top = append(top, "")

	var transcript []string
	for i, msg := range s.Messages {
		switch {
		case msg.Imported && (i == 0 || !s.Messages[i-1].Imported):
			transcript = append(transcript, "  "+divider(fmt.Sprintf("from your %s session · %s", m.coderName(), msg.At.Local().Format("Jan 2 15:04")), inner), "")
		case !msg.Imported && i > 0 && s.Messages[i-1].Imported:
			transcript = append(transcript, "  "+divider("in heron", inner), "")
		}
		rule, who, text := colorFocus, focus, fg
		if msg.Who == space.WhoAgent {
			rule, who = colorAgent, lipgloss.NewStyle().Foreground(colorAgent)
		}
		if msg.Imported {
			rule, who, text = colorFaint, dim, muted
		}
		bar := lipgloss.NewStyle().Foreground(rule).Render("│ ")
		transcript = append(transcript, "  "+bar+who.Render(msg.Who))
		for _, l := range wrap(msg.Text, inner-2, 0) {
			transcript = append(transcript, "  "+bar+text.Render(l))
		}
		transcript = append(transcript, "")
	}
	switch {
	case s.Busy:
		line := "thinking…"
		if n := len(s.Activity); n > 0 {
			line = s.Activity[n-1]
		}
		transcript = append(transcript, "  "+focus.Render(spinner[m.frame%len(spinner)]+" ")+muted.Render(ansi.Truncate(line, inner-2, "…")))
	case s.Error != "":
		transcript = append(transcript, "  "+tone(pilot.ToneBad).Render(ansi.Truncate("✗ "+s.Error, inner, "…")))
	case s.Suggestion != "":
		transcript = append(transcript, "  "+muted.Render(ansi.Truncate("ctrl+y to answer: "+s.Suggestion, inner, "…")))
	}

	if m.picking {
		transcript = m.pickLines(inner)
	}
	box := m.dispatchBand(s, exists, inner)
	if m.picking && !m.addingRepo && !m.openingTree {
		box = nil
	}
	room := max(0, height-len(top)-len(box))
	if len(transcript) > room {
		transcript = transcript[len(transcript)-room:]
	}
	left := append(append(top, transcript...), make([]string, max(0, room-len(transcript)))...)
	for _, l := range box {
		left = append(left, "  "+l)
	}
	left = padLines(left, height, mainW)

	side := padLines(m.chatSide(s, exists, sideW), height, sideW)
	divider := lipgloss.NewStyle().Foreground(colorLine).Render("│")
	out := make([]string, height)
	for i := range out {
		out[i] = left[i] + divider + side[i]
	}
	return out
}

// dispatchBand is the input: a filled band addressed to the agent, so it
// reads as a message heron hands over rather than a prompt to type at.
func (m Model) dispatchBand(s space.Space, exists bool, w int) []string {
	bg := lipgloss.NewStyle().Background(colorSelBg)
	on := func(st lipgloss.Style) lipgloss.Style { return st.Background(colorSelBg) }
	edge := lipgloss.NewStyle().Foreground(colorAgent).Background(colorSelBg).Render("▎")
	line := func(content string) string {
		return edge + content + bg.Render(strings.Repeat(" ", max(0, w-1-lipgloss.Width(content))))
	}
	label, right := "TO THE AGENT · runs in the background, you're notified when it's back", m.coderName()
	if account := m.eng.AgentProfile(s.Repo).Label; account != "" {
		right += " · " + account
	}
	switch {
	case m.addingRepo:
		label, right = "PATH TO A LOCAL CLONE", ""
	case m.openingTree:
		label, right = "FILTER", ""
	case !exists && m.newEpic:
		label = "THE EPIC'S KEY · enter makes its home and opens Claude there"
	case !exists:
		label = "TO THE AGENT · it plans first; nothing is created until ctrl+s"
	case s.Busy:
		label = "TO THE AGENT · wait for this turn to finish"
	}
	right = ansi.Truncate(right, max(0, w-lipgloss.Width(label)-6), "…")
	gap := max(1, w-3-lipgloss.Width(label)-lipgloss.Width(right))
	head := bg.Render(" ") + on(dim).Render(label+strings.Repeat(" ", gap)+right)
	m.input.Width = w - 4
	m.input.Prompt = ""
	m.input.TextStyle, m.input.PlaceholderStyle = on(bright), on(dim)
	m.input.Cursor.TextStyle = on(bright)
	return []string{line(""), line(head), line(bg.Render(" ") + m.input.View()), line("")}
}

func divider(label string, w int) string {
	side := max(2, (w-lipgloss.Width(label)-2)/2)
	return faint.Render(strings.Repeat("╌", side) + " " + label + " " + strings.Repeat("╌", side))
}

func (m Model) coderName() string {
	if m.coder == nil {
		return "Claude Code"
	}
	return m.coder.Name()
}

const (
	pickAgent = "\x00agent"
	pickTree  = "\x00tree"
	pickEpic  = "\x00epic"
	pickAdd   = "\x00add"
)

// pickOptions are the choices for a new space's repo, letting the agent pick first.
func (m Model) pickOptions() []string {
	repos := slices.Sorted(maps.Keys(m.view.Config.Repos))
	if m.pickingEpic {
		return repos
	}
	return append(append([]string{pickAgent}, repos...), pickTree, pickEpic, pickAdd)
}

type treesLoadedMsg struct {
	trees []sweep.Worktree
	err   error
}

func (m Model) loadTrees() tea.Msg {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	trees, err := m.eng.OpenableWorktrees(ctx)
	return treesLoadedMsg{trees: trees, err: err}
}

// shownTrees are the worktrees matching the filter typed in the input.
func (m Model) shownTrees() []sweep.Worktree {
	words := strings.Fields(strings.ToLower(m.input.Value()))
	var out []sweep.Worktree
	for _, w := range m.trees {
		text := strings.ToLower(w.Repo + " " + w.Branch + " " + w.Path)
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(text, word) }) {
			out = append(out, w)
		}
	}
	return out
}

func (m Model) treeLines(inner int) []string {
	lines := []string{"  " + bright.Render("Open a worktree"), "  " + muted.Render("A space on one of your worktrees: the agent works on what's there, and heron never removes it."), ""}
	shown := m.shownTrees()
	switch {
	case m.treesLoading:
		return append(lines, "  "+focus.Render(spinner[m.frame%len(spinner)]+" ")+muted.Render("Reading your worktrees…"))
	case len(shown) == 0:
		return append(lines, "  "+muted.Render("No worktree matches."))
	}
	home, _ := os.UserHomeDir()
	room := max(5, m.bodyHeight()-12)
	first := max(0, min(m.treeRow-room/2, len(shown)-room))
	for i := first; i < min(len(shown), first+room); i++ {
		w := shown[i]
		marker, style := "  ", fg
		if i == m.treeRow {
			marker, style = focus.Render("▸ "), bright
		}
		path := strings.Replace(w.Path, home, "~", 1)
		lines = append(lines, "  "+marker+dim.Render(fit(pilot.MR{Project: w.Repo}.RepoName(), 15)+" ")+style.Render(fit(w.Branch, 44))+
			dim.Render(fitRight(ageOf(w), 5)+"  ")+faint.Render(ansi.Truncate(path, max(10, inner-72), "…")))
	}
	return append(lines, "", "  "+dim.Render(fmt.Sprintf("%d of %d", len(shown), len(m.trees))))
}

func (m Model) pickLines(inner int) []string {
	if m.openingTree {
		return m.treeLines(inner)
	}
	if m.addingRepo {
		return []string{"  " + bright.Render("Add a repo"), "  " + muted.Render("Type the path to a local clone below. heron reads its GitLab project and"),
			"  " + muted.Render("default branch from git and adds it to config.toml."), ""}
	}
	lines := []string{"  " + bright.Render("Which repo is this for?"), ""}
	if m.pickingEpic {
		lines = []string{"  " + bright.Render("Where does the epic start?"),
			"  " + muted.Render("Its home checkout goes in this repo. Parts can be in any repo."), ""}
	}
	for i, option := range m.pickOptions() {
		label, note := pilot.MR{Project: option}.RepoName(), "off "+m.view.Config.Repos[option].BaseBranch()
		switch option {
		case pickAgent:
			label, note = "Let the agent pick", "from the ticket and the code"
		case pickTree:
			label, note = "Open a worktree…", "one you already have, with its commits and changes"
		case pickEpic:
			label, note = "An epic…", "one conversation in Claude, many MRs"
		case pickAdd:
			label, note = "Add a repo…", "a local clone that isn't listed"
		}
		marker, style := "  ", fg
		if i == m.pickRow {
			marker, style = focus.Render("▸ "), bright
		}
		lines = append(lines, "  "+marker+style.Render(fit(label, 24))+dim.Render(note))
	}
	return append(lines, "", "  "+dim.Render("j/k move · enter choose · esc cancel"))
}

func (m Model) handleTreeKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	shown := m.shownTrees()
	switch msg.String() {
	case "esc":
		m.openingTree = false
		m.input.Reset()
		m.input.Placeholder = newInput().Placeholder
		return m, nil
	case "down", "ctrl+n", "ctrl+j":
		m.treeRow = min(m.treeRow+1, max(0, len(shown)-1))
		return m, nil
	case "up", "ctrl+p", "ctrl+k":
		m.treeRow = max(m.treeRow-1, 0)
		return m, nil
	case "enter":
		if m.treeRow >= len(shown) {
			return m, nil
		}
		path := shown[m.treeRow].Path
		m.inflight[path] = "opening"
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s, err := m.eng.SpaceAdopt(ctx, path)
			if err != nil {
				return doneMsg{key: path, err: err}
			}
			opened := spaceOpenedMsg{key: path, id: s.ID, prompt: "What should the agent do here?"}
			if s.WorkSession != "" {
				opened.note = "Picked up your last Claude session in this worktree: ctrl+o jumps into it, and the agent continues it."
			}
			return opened
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.treeRow = 0
	return m, cmd
}

func (m Model) handlePickKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	if m.openingTree {
		return m.handleTreeKey(msg)
	}
	if m.addingRepo {
		switch msg.String() {
		case "esc":
			m.addingRepo = false
			m.input.Reset()
			return m, nil
		case "enter":
			path := strings.TrimSpace(m.input.Value())
			if path == "" {
				return m, nil
			}
			project, err := m.eng.AddRepo(context.Background(), path)
			if err != nil {
				m.setFlash(err.Error(), true)
				return m, nil
			}
			m.picking, m.addingRepo, m.newRepo = false, false, project
			m.input.Reset()
			m.input.Placeholder = "A Jira key, or describe the change…"
			m.setFlash("Added "+project+" to config.toml.", false)
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	options := m.pickOptions()
	switch msg.String() {
	case "esc":
		if m.pickingEpic {
			m.pickingEpic, m.pickRow = false, 0
			return m, nil
		}
		m.chat, m.picking = false, false
	case "j", "down":
		m.pickRow = min(m.pickRow+1, len(options)-1)
	case "k", "up":
		m.pickRow = max(m.pickRow-1, 0)
	case "enter":
		if m.pickingEpic {
			m.picking, m.pickingEpic, m.newEpic, m.newRepo = false, false, true, options[m.pickRow]
			m.input.Placeholder = "The epic's key and title, like RWD-5060 Offer condition helpers"
			return m, nil
		}
		switch choice := options[m.pickRow]; choice {
		case pickEpic:
			m.pickingEpic, m.pickRow = true, 0
		case pickAdd:
			m.addingRepo = true
			m.input.Placeholder = "~/code/storefront-sdk"
		case pickAgent:
			m.picking, m.newRepo = false, ""
		case pickTree:
			m.openingTree, m.treesLoading, m.treeRow = true, true, 0
			m.input.Placeholder = "Filter by repo, branch or path"
			return m, m.loadTrees
		default:
			m.picking, m.newRepo = false, choice
		}
	}
	return m, nil
}

func (m Model) chatSide(s space.Space, exists bool, w int) []string {
	pad := "  "
	inner := w - 4
	lines := []string{""}
	if !exists && (m.newEpic || m.pickingEpic) {
		return m.newEpicSide(w)
	}
	if !exists || !s.Created() {
		lines = append(lines, pad+dim.Render("PROPOSED SPACE"))
		field := func(name, value string) {
			if value == "" {
				value = faint.Render("—")
			} else {
				value = fg.Render(ansi.Truncate(value, inner-9, "…"))
			}
			lines = append(lines, pad+dim.Render(fit(name, 9))+value)
		}
		field("ticket", s.Ticket)
		field("repo", pilot.MR{Project: s.Repo}.RepoName())
		field("base", s.Base)
		field("branch", s.Branch)
		field("runs as", m.eng.AgentProfile(s.Repo).Label)
	}
	if len(s.Plan) > 0 {
		lines = append(lines, "", pad+dim.Render("PLAN"))
		lines = append(lines, m.planLines(s, inner, pad)...)
	}
	if session := s.Session(); session != "" {
		lines = append(lines, "", pad+dim.Render("SESSION"),
			pad+bright.Render(strings.ToLower(m.coderName())+" "+session[:min(8, len(session))]),
			pad+muted.Render("ctrl+o opens it in "+m.coderName()))
	}
	if cost := spaceCost(s); cost != "" {
		lines = append(lines, "", pad+dim.Render(cost))
	}
	keys := [][2]string{{"enter", "send"}}
	switch {
	case s.Busy:
		keys = append(keys, [2]string{"ctrl+x", "stop the agent"})
	case !s.Created():
		keys = append(keys, [2]string{"ctrl+s", "create the worktree and start"}, [2]string{"ctrl+p", "park for later"})
	default:
		if s.Suggestion != "" {
			keys = append(keys, [2]string{"ctrl+y", "go with its suggestion"})
		}
		if s.State == space.StateReady {
			keys = append(keys, [2]string{"ctrl+s", "ship it"})
		}
		keys = append(keys, [2]string{"ctrl+d", diffSummary(s)})
	}
	if !s.Busy && exists {
		keys = append(keys, [2]string{"ctrl+o", "open in " + m.coderName()})
	}
	if !s.Busy && s.FromMR() {
		keys = append(keys, [2]string{"ctrl+b", "back to Board, MR unchanged"})
	}
	keys = append(keys, [2]string{"esc", "back to Dev"})
	lines = append(lines, "")
	for len(lines)+len(keys)+1 < m.bodyHeight() {
		lines = append(lines, "")
	}
	for i, k := range keys {
		lines = append(lines, pad+key(k[0], i == 0 || k[0] == "ctrl+s" && s.PlanReady)+" "+muted.Render(k[1]))
	}
	return lines
}

// diffSummary is the ctrl+d hint: how much the space has changed.
func diffSummary(s space.Space) string {
	if len(s.Files) == 0 {
		return "diff · nothing changed yet"
	}
	added, removed := 0, 0
	for _, f := range s.Files {
		added, removed = added+f.Added, removed+f.Removed
	}
	return fmt.Sprintf("diff · %d file%s +%d −%d · %d commit%s", len(s.Files), plural(len(s.Files)), added, removed, s.Commits, plural(s.Commits))
}

func (m Model) viewSpaceDiff(w int) []string {
	s, _ := m.currentSpace()
	inner := min(w-4, 160)
	pad := strings.Repeat(" ", max(2, (w-inner)/2))
	lines := []string{"", pad + dim.Render("esc ←  ") + muted.Render("Changes in "+s.Label()), ""}
	if m.diffRun != spaceDiffPrefix+s.ID || m.diffText == "" {
		return append(lines, pad+dim.Render("Loading the diff…"))
	}
	lines = append(lines, diffLines(m.diffText, inner, pad)...)
	scroll := min(m.focusScroll, max(0, len(lines)-m.bodyHeight()))
	return lines[scroll:]
}

func (m Model) devFooterKeys() []string {
	switch {
	case m.chat && m.showDiff:
		return []string{"esc", "back", "j/k", "scroll", "ctrl+d/u", "half page", "gg/G", "top/bottom"}
	case m.chat && m.openingTree:
		return []string{"type", "filter", "↑/↓", "move", "enter", "open", "esc", "back"}
	case m.chat && m.picking:
		return []string{"j/k", "move", "enter", "choose", "esc", "cancel"}
	case m.chat && m.shipSheet && m.editingTitle:
		return []string{"enter", "save title", "esc", "cancel"}
	case m.chat && m.shipSheet:
		return []string{"y", "ship", "e", "title", "g", "bot reviews", "w", "worktree", "t", "draft", "d", "diff", "p", "rerun checks", "c", "chat", "esc", "back"}
	case m.chat:
		return []string{"enter", "send", "esc", "back"}
	}
	keys := []string{"n", "new space", "enter", "open", "h/l", "column", "j/k", "move", "v", map[bool]string{true: "cards", false: "list"}[m.devList]}
	if s, ok := m.currentSpace(); ok {
		for _, a := range m.devActions(s) {
			if a.key != "enter" && a.key != "j/k" {
				keys = append(keys, a.key, strings.ToLower(strings.SplitN(a.label, ":", 2)[0]))
			}
		}
	}
	return keys
}

// ---------- keys ----------

// handleDevKey handles the Dev tab's keys; handled is false for the global keys.
func (m Model) handleDevKey(msg tea.KeyMsg) (Model, tea.Cmd, bool) {
	if m.chat {
		next, cmd := m.handleChatKey(msg)
		return next, cmd, true
	}
	k := msg.String()
	s, ok := m.currentSpace()
	if ok && s.IsEpic() {
		if next, cmd, handled := m.handleEpicKey(k, s); handled {
			return next, cmd, true
		}
	}
	switch k {
	case "n":
		m.chat, m.chatID, m.input = true, "", newInput()
		m.picking, m.pickRow, m.addingRepo, m.newRepo, m.openingTree = true, 0, false, "", false
		m.pickingEpic, m.newEpic = false, false
	case "enter", "c":
		if ok {
			if s.State == space.StateParked {
				m.flashErr(m.eng.SpacePark(s.ID))
			}
			m.chat, m.chatID, m.input = true, s.ID, newInput()
			m.input.Placeholder = "Reply to the agent…"
		}
	case "v":
		m.devList = !m.devList
	case "j", "down":
		m.moveSpace(1, false)
	case "k", "up":
		m.moveSpace(-1, false)
	case "h", "left":
		m.moveSpace(-1, true)
	case "l", "right":
		m.moveSpace(1, true)
	case "1", "2", "3", "4":
		if spaces := m.devSpaces()[devColumns[k[0]-'1']]; len(spaces) > 0 {
			m.devSel = spaces[0].ID
		}
	case "d":
		if ok && s.Created() && !s.IsEpic() {
			return m.openSpaceDiff(s)
		}
	case "x":
		if ok && s.Busy {
			m.flashErr(m.eng.SpaceStop(s.ID))
		}
	case "p":
		if ok && !s.Busy {
			m.flashErr(m.eng.SpacePark(s.ID))
		}
	case "b":
		if ok && s.FromMR() {
			next, cmd := m.backToBoard(s)
			return next, cmd, true
		}
	case "X":
		if ok && !s.Busy && (!s.FromMR() || s.Adopted) {
			prompt := fmt.Sprintf("Discard %q?", ansi.Truncate(s.Label(), 50, "…"))
			switch {
			case s.Adopted:
				prompt = fmt.Sprintf("Close %q? Its worktree and branch %s stay as they are.", ansi.Truncate(s.Label(), 40, "…"), s.Branch)
			case s.Created():
				prompt = fmt.Sprintf("Discard %q, its worktree and its unpushed branch %s?", ansi.Truncate(s.Label(), 40, "…"), s.Branch)
			}
			id, done := s.ID, map[bool]string{true: "Closed the space.", false: "Discarded the space."}[s.Adopted]
			next, cmd := m.ask(pendingAction{prompt: prompt, key: id, label: "discarding", run: func() tea.Msg {
				if err := m.eng.SpaceDiscard(id); err != nil {
					return doneMsg{key: id, err: err}
				}
				return doneMsg{key: id, ok: done}
			}})
			return next, cmd, true
		}
	case "o":
		if ok {
			next, cmd := m.jumpIn(s)
			return next, cmd, true
		}
	case "s":
		if ok && s.State == space.StateReady && !s.Busy {
			m.chat, m.chatID, m.input = true, s.ID, newInput()
			return m.openShip(s)
		}
	default:
		return m, nil, false
	}
	return m, nil, true
}

func (m *Model) flashErr(err error) {
	if err != nil {
		m.setFlash(err.Error(), true)
	}
}

func (m Model) handleChatKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	s, exists := m.currentSpace()
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	}
	if m.picking {
		return m.handlePickKey(msg)
	}
	if m.shipSheet && !m.showDiff {
		return m.handleShipKey(msg, s)
	}
	switch msg.String() {
	case "esc":
		if m.showDiff && m.shipSheet {
			m.showDiff = false
			return m, nil
		}
		m.chat, m.showDiff = false, false
		if exists {
			m = m.selectSpace(s)
		}
		return m, nil
	}
	if m.showDiff {
		switch k := msg.String(); k {
		case "j", "down":
			m.scrollBy(1)
		case "k", "up":
			m.scrollBy(-1)
		default:
			m.scrollKey(k)
		}
		return m, nil
	}
	switch msg.String() {
	case "enter":
		text := strings.TrimSpace(m.input.Value())
		if text == "" {
			return m, nil
		}
		if !exists && m.newEpic {
			repo := m.newRepo
			m.input.Reset()
			return m.start(pendingAction{key: "new-epic", label: "making the epic's home", run: func() tea.Msg {
				s, err := m.eng.NewEpic(text, repo)
				if err != nil {
					return doneMsg{key: "new-epic", err: err}
				}
				return epicCreatedMsg{s: s}
			}})
		}
		if !exists {
			created, err := m.eng.NewSpace(text, m.newRepo)
			if err != nil {
				m.setFlash(err.Error(), true)
				return m, nil
			}
			m.chatID, m.devSel = created.ID, created.ID
		} else if err := m.eng.SpaceSend(s.ID, text); err != nil {
			m.setFlash(err.Error(), true)
			return m, nil
		}
		m.input.Reset()
		m.input.Placeholder = "Reply to the agent…"
		return m, nil
	case "ctrl+s":
		if exists && s.State == space.StateReady && !s.Busy {
			next, cmd, _ := m.openShip(s)
			return next, cmd
		}
		if exists {
			if err := m.eng.SpaceCreate(s.ID); err != nil {
				m.setFlash(err.Error(), true)
			} else {
				m.setFlash("Creating the worktree; the agent starts on the plan.", false)
			}
		}
		return m, nil
	case "ctrl+o":
		if exists {
			return m.jumpIn(s)
		}
		return m, nil
	case "ctrl+b":
		if exists && s.FromMR() {
			return m.backToBoard(s)
		}
		return m, nil
	case "ctrl+p":
		if exists && !s.Busy && s.State != space.StateParked {
			if err := m.eng.SpacePark(s.ID); err != nil {
				m.setFlash(err.Error(), true)
				return m, nil
			}
			m.chat = false
			m.setFlash("Parked. It's in the Parked column when you want it.", false)
		}
		return m, nil
	case "ctrl+y":
		if exists && s.Suggestion != "" {
			m.flashErr(m.eng.SpaceSend(s.ID, s.Suggestion))
		}
		return m, nil
	case "ctrl+d":
		if exists && s.Created() {
			return m.openSpaceDiffInChat(s)
		}
		return m, nil
	case "ctrl+x":
		if exists && s.Busy {
			m.flashErr(m.eng.SpaceStop(s.ID))
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m Model) openSpaceDiff(s space.Space) (Model, tea.Cmd, bool) {
	m.chat, m.chatID = true, s.ID
	next, cmd := m.openSpaceDiffInChat(s)
	return next, cmd, true
}

func (m Model) openSpaceDiffInChat(s space.Space) (Model, tea.Cmd) {
	m.showDiff, m.focusScroll = true, 0
	m.diffRun, m.diffText = spaceDiffPrefix+s.ID, ""
	id := s.ID
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		text, err := m.eng.SpaceDiff(ctx, id)
		if err == nil && strings.TrimSpace(text) == "" {
			text = "No changes yet."
		}
		return diffMsg{run: spaceDiffPrefix + id, text: text, err: err}
	}
}

// moveSpace moves within a column (or the list), or across board columns.
func (m *Model) moveSpace(delta int, across bool) {
	current, ok := m.currentSpace()
	if !ok {
		return
	}
	board := !m.devList && m.wide()
	if current.IsEpic() && !across {
		rows := epicRows(current)
		if j := slices.Index(rows, m.devPart) + delta; j >= 0 && j < len(rows) && slices.Contains(rows, m.devPart) {
			m.devPart = rows[j]
			return
		}
	}
	step := func(spaces []space.Space) {
		i := slices.IndexFunc(spaces, func(s space.Space) bool { return s.ID == current.ID })
		if j := i + delta; i >= 0 && j >= 0 && j < len(spaces) {
			m.devSel, m.devPart = spaces[j].ID, ""
			if rows := epicRows(spaces[j]); delta < 0 && spaces[j].IsEpic() {
				m.devPart = rows[len(rows)-1]
			}
		}
	}
	switch {
	case across && board:
		groups := m.devSpaces()
		for c := slices.Index(devColumns, devColumn(current)) + delta; c >= 0 && c < len(devColumns); c += delta {
			if cards := groups[devColumns[c]]; len(cards) > 0 {
				m.devSel, m.devPart = cards[0].ID, ""
				return
			}
		}
	case across:
	case board:
		step(m.devSpaces()[devColumn(current)])
	default:
		step(m.devOrder())
	}
}

// ---------- ship ----------

// openShip opens the ship sheet, starting the pre-push checks if they haven't run.
func (m Model) openShip(s space.Space) (Model, tea.Cmd, bool) {
	m.shipSheet, m.editingTitle = true, false
	m.shipOpts = space.ShipOptions{Reviews: len(m.view.Config.ReviewBots) > 0, RemoveWorktree: !s.Adopted}
	if s.Ship == nil && !s.Busy {
		m.flashErr(m.eng.SpacePrepare(s.ID))
	}
	return m, nil, true
}

func (m Model) handleShipKey(msg tea.KeyMsg, s space.Space) (Model, tea.Cmd) {
	if m.editingTitle {
		switch msg.String() {
		case "esc":
			m.editingTitle = false
		case "enter":
			m.shipOpts.Title, m.editingTitle = strings.TrimSpace(m.input.Value()), false
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
		m.input.Reset()
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.shipSheet, m.chat = false, false
		m = m.selectSpace(s)
	case "c":
		m.shipSheet = false
		m.input.Placeholder = "Ask the agent for changes…"
	case "d":
		return m.openSpaceDiffInChat(s)
	case "e":
		if s.Ship != nil && !s.FromMR() {
			m.editingTitle = true
			m.input.SetValue(m.shipTitle(s))
			m.input.CursorEnd()
		}
	case "g":
		m.shipOpts.Reviews = !m.shipOpts.Reviews
	case "w":
		m.shipOpts.RemoveWorktree = !m.shipOpts.RemoveWorktree
	case "t":
		if !s.FromMR() {
			m.shipOpts.Draft = !m.shipOpts.Draft
		}
	case "p":
		if !s.Busy {
			m.flashErr(m.eng.SpacePrepare(s.ID))
		}
	case "y":
		if err := m.eng.SpaceShip(s.ID, m.shipOpts); err != nil {
			m.setFlash(err.Error(), true)
			return m, nil
		}
		m.shipSheet, m.chat = false, false
		m = m.selectSpace(s)
		m.setFlash("Pushing "+s.Branch+" and opening the MR…", false)
	}
	return m, nil
}

func (m Model) shipTitle(s space.Space) string {
	if m.shipOpts.Title != "" {
		return m.shipOpts.Title
	}
	if s.Ship != nil {
		return s.Ship.Title
	}
	return ""
}

func (m Model) viewShip(w int) []string {
	height := m.bodyHeight()
	s, _ := m.currentSpace()
	sideW := min(64, w/2)
	mainW := w - sideW - 1
	inner := mainW - 4
	pad := "  "

	added, removed := 0, 0
	for _, f := range s.Files {
		added, removed = added+f.Added, removed+f.Removed
	}
	left := []string{"", pad + dim.Render("esc ←  ") + muted.Render(ansi.Truncate(spaceTag(s)+" · "+s.Branch+" → "+s.Base, inner-8, "…"))}
	for _, l := range wrap(s.Label(), inner, 2) {
		left = append(left, pad+bright.Render(l))
	}
	left = append(left, "", pad+tone(pilot.ToneOK).Render(fmt.Sprintf("✓ Done · %d commit%s · +%d −%d", s.Commits, plural(s.Commits), added, removed)))
	for _, l := range wrap(s.LastAgent(), inner, 8) {
		left = append(left, pad+fg.Render(l))
	}
	if len(s.Files) > 0 {
		left = append(left, "", pad+dim.Render("FILES"))
		for i, f := range s.Files {
			if i == 12 {
				left = append(left, pad+dim.Render(fmt.Sprintf("+ %d more", len(s.Files)-i)))
				break
			}
			stat := tone(pilot.ToneOK).Render(fmt.Sprintf("+%d", f.Added)) + " " + tone(pilot.ToneBad).Render(fmt.Sprintf("−%d", f.Removed))
			left = append(left, pad+fit(stat, 12)+muted.Render(ansi.TruncateLeft(f.Path, max(0, lipgloss.Width(f.Path)-(inner-13)), "…")))
		}
	}
	left = padLines(left, height, mainW)

	side := m.shipSide(s, sideW)
	side = padLines(side, height, sideW)
	divider := lipgloss.NewStyle().Foreground(colorLine).Render("│")
	out := make([]string, height)
	for i := range out {
		out[i] = left[i] + divider + side[i]
	}
	return out
}

func (m Model) shipSide(s space.Space, w int) []string {
	pad := "  "
	inner := w - 4
	lines := []string{"", pad + bright.Render("Ship this space"), ""}
	field := func(name, value string) {
		lines = append(lines, pad+dim.Render(fit(name, 13))+value)
	}
	title := m.shipTitle(s)
	switch {
	case s.FromMR():
		field("updates", fg.Render(fmt.Sprintf("!%d", s.MRIID))+dim.Render(" · pushes to "+s.Branch))
	case m.editingTitle:
		m.input.Width = inner - 15
		field("title", focus.Render("› ")+m.input.View())
	case title == "":
		field("title", faint.Render("drafted after the checks"))
	default:
		for i, l := range wrap(title, inner-13, 3) {
			if i == 0 {
				field("title", fg.Render(l))
			} else {
				lines = append(lines, pad+strings.Repeat(" ", 13)+fg.Render(l))
			}
		}
	}
	field("target", fg.Render(s.Base))
	if s.Ship != nil && !s.FromMR() {
		desc := wrap(strings.ReplaceAll(s.Ship.Description, "\n", " "), inner-13, 3)
		for i, l := range desc {
			if i == 0 {
				field("description", muted.Render(l))
			} else {
				lines = append(lines, pad+strings.Repeat(" ", 13)+muted.Render(l))
			}
		}
	}

	lines = append(lines, "", pad+dim.Render("CHECKS BEFORE PUSH"))
	switch {
	case s.Shipping == "checks":
		line := "running the repo's pre-push checklist…"
		if n := len(s.Activity); n > 0 {
			line = s.Activity[n-1]
		}
		lines = append(lines, pad+focus.Render(spinner[m.frame%len(spinner)]+" ")+muted.Render(ansi.Truncate(line, inner-2, "…")))
	case s.Ship == nil && s.Error != "":
		lines = append(lines, pad+tone(pilot.ToneBad).Render(ansi.Truncate("✗ "+s.Error, inner, "…")), pad+dim.Render("p to run them again"))
	case s.Ship == nil:
		lines = append(lines, pad+faint.Render("not run yet · p to run them"))
	default:
		for _, c := range s.Ship.Checks {
			mark := tone(pilot.ToneOK).Render("✓ ")
			if !c.Passed {
				mark = tone(pilot.ToneBad).Render("✗ ")
			}
			lines = append(lines, pad+mark+muted.Render(ansi.Truncate(c.Command, inner-2, "…")))
		}
	}

	option := func(on bool, k, label string) {
		box := dim.Render("[ ]")
		style := muted
		if on {
			box, style = focus.Render("[x]"), fg
		}
		lines = append(lines, pad+box+" "+style.Render(label)+dim.Render("  "+k))
	}
	lines = append(lines, "", pad+dim.Render("THEN"))
	if len(m.view.Config.ReviewBots) > 0 {
		option(m.shipOpts.Reviews && !m.shipOpts.Draft, "g", "Ask "+m.view.Config.BotNames()+" to review")
	}
	option(m.shipOpts.RemoveWorktree, "w", "Remove the worktree once it's pushed")
	if !s.FromMR() {
		option(m.shipOpts.Draft, "t", "Open as a draft")
	}

	if s.Error != "" && s.Ship != nil {
		lines = append(lines, "", pad+tone(pilot.ToneBad).Render(ansi.Truncate("✗ "+s.Error, inner, "…")))
	}
	ready := s.Ship != nil && s.Ship.Passed() && !s.Busy
	shipLabel := "Push, open the MR, then move it to the Board"
	if s.FromMR() {
		shipLabel = fmt.Sprintf("Push to !%d, then back to the Board", s.MRIID)
	}
	keys := []string{pad + key("y", ready) + " " + map[bool]lipgloss.Style{true: fg, false: dim}[ready].Render(shipLabel)}
	if s.Ship != nil && !s.Ship.Passed() {
		keys = append(keys, pad+key("c", true)+" "+fg.Render("Ask the agent to fix the failing check"))
	}
	keys = append(keys, pad+dim.Render("e edit title · d diff · p rerun checks · c chat · esc back"), "")
	for len(lines)+len(keys) < m.bodyHeight() {
		lines = append(lines, "")
	}
	return append(lines, keys...)
}

// ---------- jump in ----------

type jumpDoneMsg struct {
	id  string
	err error
}

// jumpIn hands the terminal to the space's Claude session; heron comes back when it exits.
func (m Model) jumpIn(s space.Space) (Model, tea.Cmd) {
	if s.Busy {
		m.setFlash("The agent is working in this session; wait for it or stop it (x) first.", true)
		return m, nil
	}
	cmd := m.coder.Interactive(m.eng.AgentProfile(s.Repo), space.SessionDir(s), coder.InteractiveOptions{Session: s.Session()})
	id := s.ID
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return jumpDoneMsg{id: id, err: err} })
}

// backToBoard closes a space opened from an MR and shows the MR on the Board.
// The MR and its pushed branch are untouched; work that wasn't pushed is
// dropped, so that case asks first.
func (m Model) backToBoard(s space.Space) (Model, tea.Cmd) {
	if s.Busy {
		m.setFlash("The agent is working; stop it (x) first.", true)
		return m, nil
	}
	id, mrKey := s.ID, s.MRKey
	run := func() tea.Msg {
		if err := m.eng.SpaceDiscard(id); err != nil {
			return doneMsg{key: id, err: err}
		}
		return backToBoardMsg{key: id, mr: mrKey}
	}
	if s.Adopted || len(s.Files) == 0 && s.Commits == 0 {
		m.chat, m.shipSheet = false, false
		return m, run
	}
	prompt := fmt.Sprintf("Back to the Board? This drops %d unpushed change%s on !%d (the MR itself stays as it is).", len(s.Files), plural(len(s.Files)), s.MRIID)
	m.chat, m.shipSheet = false, false
	return m.ask(pendingAction{prompt: prompt, key: id, label: "closing", run: run})
}

type backToBoardMsg struct{ key, mr string }

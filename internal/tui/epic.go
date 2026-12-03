package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
)

// partKey identifies a part row inside its epic's card.
func partKey(p space.Part) string { return p.Repo + "\x00" + p.Branch }

// currentPart is the selected row of an epic when it's a part rather than the epic itself.
func (m Model) currentPart(s space.Space) (space.Part, bool) {
	if !s.IsEpic() || m.devPart == "" {
		return space.Part{}, false
	}
	for _, p := range s.Parts {
		if partKey(p) == m.devPart {
			return p, true
		}
	}
	return space.Part{}, false
}

// epicRows are the keys j/k steps through in an epic's card: the epic first, then its parts.
func epicRows(s space.Space) []string {
	keys := []string{""}
	for _, node := range s.Rows() {
		keys = append(keys, partKey(node.Part))
	}
	return keys
}

// partSpace is the space a part's send sheet runs in, while it's open.
func (m Model) partSpace(epic space.Space, p space.Part) (space.Space, bool) {
	for _, s := range m.view.Spaces {
		if s.Parent == epic.ID && s.Repo == p.Repo && s.Branch == p.Branch && s.State != space.StateShipped {
			return s, true
		}
	}
	return space.Space{}, false
}

func (m Model) mrByKey(key string) (pilot.MR, bool) {
	for _, mr := range m.view.Snapshot.MRs {
		if mr.Key == key {
			return mr, true
		}
	}
	return pilot.MR{}, false
}

// partState is a part's glyph and status. A part on the Board shows what the
// Board says about its MR; one being sent, its send sheet's progress.
func (m Model) partState(epic space.Space, p space.Part) (glyph string, glyphTone pilot.Tone, reason string, reasonTone pilot.Tone) {
	switch {
	case p.Merged:
		return "·", pilot.ToneIdle, "merged", pilot.ToneIdle
	case p.Sent():
		if mr, ok := m.mrByKey(p.MRKey); ok {
			return m.state(mr)
		}
		return "○", pilot.ToneIdle, fmt.Sprintf("!%d on the Board", p.MRIID), pilot.ToneIdle
	}
	if s, ok := m.partSpace(epic, p); ok {
		g, t := spaceGlyph(s, m.frame)
		return g, t, s.Reason(), t
	}
	if label := m.inflight[partKey(p)]; label != "" {
		return spinner[m.frame%len(spinner)], pilot.ToneInfo, label + "…", pilot.ToneInfo
	}
	switch {
	case p.BaseChanged:
		return "↺", pilot.ToneWarn, space.Part{Branch: p.On}.Slug(epic.Epic) + " changed · m merges it in", pilot.ToneWarn
	case p.Building():
		return spinner[m.frame%len(spinner)], pilot.ToneInfo, "being built", pilot.ToneInfo
	case p.Commits > 0:
		return "○", pilot.ToneIdle, fmt.Sprintf("%d commit%s · s sends it to the Board", p.Commits, plural(p.Commits)), pilot.ToneOK
	}
	return "·", pilot.ToneIdle, "nothing committed yet", pilot.ToneIdle
}

func epicTag(s space.Space) string {
	tag := s.Epic
	if n := len(s.Repos()); n > 1 {
		tag += fmt.Sprintf(" · %d repos", n)
	} else {
		tag += " · " + pilot.MR{Project: s.Repo}.RepoName()
	}
	return tag
}

var boardMark = lipgloss.NewStyle().Foreground(colorAgent)

// epicCard draws an epic as one card on the Dev board: its parts on a line
// each, indented under the part they build on, grouped by repo, with a second
// edge underneath like the Board's stacks.
func (m Model) epicCard(s space.Space, w int, selected bool) []string {
	inner := w - 4
	border, titleStyle := colorMuted, fg
	if selected {
		border, titleStyle = colorFocus, bright
	}
	body := []string{
		spread(boardMark.Render("◇")+" "+muted.Render(ansi.Truncate(epicTag(s), inner-8, "…")), dim.Render(pilot.Ago(s.UpdatedAt)), inner),
		titleStyle.Render(fit(s.Title, inner)),
		dim.Render(fit(s.Summary(), inner)),
	}
	repos := s.Repos()
	lastRepo := ""
	reason, reasonTone := s.Reason(), columnTone(s.Column())
	for _, node := range s.Rows() {
		p := node.Part
		if len(repos) > 1 && p.Repo != lastRepo {
			body = append(body, faint.Render(fit(strings.ToUpper(pilot.MR{Project: p.Repo}.RepoName()), inner)))
		}
		lastRepo = p.Repo
		glyph, glyphTone, partReason, partTone := m.partState(s, p)
		prefix := partPrefix(node)
		mark := ""
		if p.Sent() {
			mark = " B"
		}
		label := fit(p.Slug(s.Epic), max(0, inner-lipgloss.Width(prefix)-2-len(mark)))
		if selected && m.devPart == partKey(p) {
			reason, reasonTone = partReason, partTone
			bg := lipgloss.NewStyle().Background(colorSelBg)
			body = append(body, bg.Render(faint.Background(colorSelBg).Render(prefix)+tone(glyphTone).Background(colorSelBg).Render(glyph)+bg.Render(" ")+
				bright.Background(colorSelBg).Render(label)+boardMark.Background(colorSelBg).Render(mark)))
			continue
		}
		style := fg
		if p.Merged || p.Sent() {
			style = muted
		}
		body = append(body, faint.Render(prefix)+tone(glyphTone).Render(glyph)+" "+style.Render(label)+boardMark.Render(mark))
	}
	if selected {
		body = append(body, tone(reasonTone).Render(fit("▸ "+reason, inner)))
	} else {
		body = append(body, tone(reasonTone).Render(fit(reason, inner)))
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Width(w - 2)
	lines := strings.Split(box.Render(strings.Join(body, "\n")), "\n")
	shadow := " " + lipgloss.NewStyle().Foreground(border).Faint(true).Render("╰"+strings.Repeat("─", max(0, w-4))+"╯")
	return append(lines, shadow)
}

// partPrefix draws a part's place in its repo's tree, like treePrefix for stacks.
func partPrefix(node space.PartNode) string {
	return treePrefix(pilot.StackNode{Depth: node.Depth, Last: node.Last, Open: node.Open})
}

func columnTone(c space.Column) pilot.Tone {
	switch c {
	case space.ColumnNeedsYou:
		return pilot.ToneWarn
	case space.ColumnWorking:
		return pilot.ToneInfo
	case space.ColumnReady:
		return pilot.ToneOK
	}
	return pilot.ToneIdle
}

// viewEpicDetail is the right-hand pane for an epic, or for the part selected in it.
func (m Model) viewEpicDetail(s space.Space, w, height int) []string {
	pad := "  "
	inner := w - 4
	home, _ := os.UserHomeDir()
	short := func(path string) string { return strings.Replace(path, home, "~", 1) }
	var lines []string
	if p, ok := m.currentPart(s); ok {
		glyph, glyphTone, reason, reasonTone := m.partState(s, p)
		on := p.On
		if on == "" {
			on = m.view.Config.Repos[p.Repo].BaseBranch()
		}
		where := "no MR yet"
		switch {
		case p.Merged:
			where = fmt.Sprintf("!%d merged", p.MRIID)
		case p.Sent():
			where = fmt.Sprintf("!%d on the Board", p.MRIID)
		case p.MRKey != "":
			where = fmt.Sprintf("draft !%d, not sent", p.MRIID)
		}
		if p.Commits > 0 {
			where += fmt.Sprintf(" · %d commit%s", p.Commits, plural(p.Commits))
		}
		if p.Dirty > 0 {
			where += fmt.Sprintf(" · %d uncommitted", p.Dirty)
		}
		lines = append(lines, "", pad+dim.Render(ansi.Truncate(s.Epic+" › ", inner, "…"))+bright.Render(ansi.Truncate(p.Slug(s.Epic), inner-len(s.Epic)-3, "…")))
		if p.MRTitle != "" {
			for _, l := range wrap(p.MRTitle, inner, 2) {
				lines = append(lines, pad+fg.Render(l))
			}
		}
		lines = append(lines,
			pad+dim.Render(ansi.Truncate(p.Branch, inner, "…")),
			pad+dim.Render(ansi.Truncate("builds on "+on+" · "+pilot.MR{Project: p.Repo}.RepoName(), inner, "…")),
			pad+dim.Render(ansi.Truncate(where, inner, "…")))
		if p.Worktree != "" {
			lines = append(lines, pad+faint.Render(ansi.Truncate(short(p.Worktree), inner, "…")))
		}
		lines = append(lines, "")
		for i, l := range wrap(reason, inner-2, 3) {
			prefix := "  "
			if i == 0 {
				prefix = tone(glyphTone).Render(glyph) + " "
			}
			lines = append(lines, pad+prefix+tone(reasonTone).Render(l))
		}
		if p.Sent() {
			lines = append(lines, "", pad+muted.Render("Reviews, CI and stack merges happen on the Board."))
		}
	} else {
		lines = append(lines, "", pad+muted.Render(ansi.Truncate(epicTag(s)+" · epic · "+pilot.Ago(s.UpdatedAt), inner, "…")))
		for _, l := range wrap(s.Title, inner, 2) {
			lines = append(lines, pad+bright.Render(l))
		}
		lines = append(lines, pad+faint.Render(ansi.Truncate("home "+short(s.Worktree), inner, "…")), "")
		glyph, glyphTone := spaceGlyph(s, m.frame)
		for i, l := range wrap(s.Reason(), inner-2, 2) {
			prefix := "  "
			if i == 0 {
				prefix = tone(glyphTone).Render(glyph) + " "
			}
			lines = append(lines, pad+prefix+tone(glyphTone).Render(l))
		}
		lines = append(lines, pad+"  "+dim.Render(s.Summary()))
		if text := s.LastAgent(); text != "" {
			body := []string{}
			for _, l := range wrap(text, inner-4, 6) {
				body = append(body, fg.Render(l))
			}
			box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorLine).Padding(0, 1).Width(inner - 2)
			lines = append(lines, "", pad+dim.Render("LAST FROM THE EPIC'S CLAUDE"))
			for _, l := range strings.Split(box.Render(strings.Join(body, "\n")), "\n") {
				lines = append(lines, pad+l)
			}
		}
		if len(s.Parts) == 0 {
			lines = append(lines, "", pad+muted.Render("Parts show up here as the epic's Claude makes them:"),
				pad+muted.Render("worktrees on branches named "+s.Epic+"-…"))
		}
	}

	footer := []string{pad + dim.Render("NEXT")}
	for _, a := range m.epicActions(s) {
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

func (m Model) epicActions(s space.Space) []action {
	jump := action{key: "enter", label: "Jump into the epic's Claude"}
	p, ok := m.currentPart(s)
	if !ok {
		jump.primary = true
		return []action{jump, {key: "j/k", label: "Pick a part"}, {key: "X", label: "Close the epic: part worktrees and branches stay"}}
	}
	var out []action
	switch {
	case p.Sent() || p.Merged:
	case p.BaseChanged:
		out = append(out, action{key: "m", label: "Merge " + space.Part{Branch: p.On}.Slug(s.Epic) + " in", primary: true})
	case p.Commits > 0:
		out = append(out, action{key: "s", label: "Send to the Board: checks, push, MR", primary: true})
	}
	if p.Worktree != "" {
		out = append(out, action{key: "o", label: "Jump into this part's worktree"})
	}
	jump.primary = len(out) == 0
	return append(out, jump)
}

// jumpInEpic opens the epic's Claude session in its home, told the branch rule.
func (m Model) jumpInEpic(s space.Space) (Model, tea.Cmd) {
	profile := m.eng.AgentProfile(s.Repo)
	latest, _ := m.coder.LatestSession(profile, s.Worktree)
	heron, _ := os.Executable()
	opts := space.Launch(s, m.view.Config, heron, latest != "")
	if latest != "" {
		// After a /clear the newest session is the conversation to continue.
		opts.Session = latest
	}
	cmd := m.coder.Interactive(profile, s.Worktree, opts)
	id := s.ID
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return jumpDoneMsg{id: id, err: err} })
}

// jumpInPart opens the last Claude session in a part's worktree, or a new one.
func (m Model) jumpInPart(s space.Space, p space.Part) (Model, tea.Cmd) {
	profile := m.eng.AgentProfile(p.Repo)
	latest, _ := m.coder.LatestSession(profile, p.Worktree)
	cmd := m.coder.Interactive(profile, p.Worktree, coder.InteractiveOptions{Session: latest})
	id := s.ID
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return jumpDoneMsg{id: id, err: err} })
}

type epicCreatedMsg struct{ s space.Space }

// handleEpicKey handles the keys that mean something different on an epic.
func (m Model) handleEpicKey(k string, s space.Space) (Model, tea.Cmd, bool) {
	p, onPart := m.currentPart(s)
	switch k {
	case "enter", "c":
		next, cmd := m.jumpInEpic(s)
		return next, cmd, true
	case "o":
		if onPart && p.Worktree != "" {
			next, cmd := m.jumpInPart(s, p)
			return next, cmd, true
		}
		next, cmd := m.jumpInEpic(s)
		return next, cmd, true
	case "s":
		if !onPart {
			return m, nil, true
		}
		sending, err := m.eng.EpicSend(s.ID, p.Repo, p.Branch)
		if err != nil {
			m.setFlash(err.Error(), true)
			return m, nil, true
		}
		m.chat, m.chatID, m.input = true, sending.ID, newInput()
		m.shipSheet, m.editingTitle = true, false
		m.shipOpts = space.ShipOptions{Reviews: len(m.view.Config.ReviewBots) > 0}
		return m, nil, true
	case "m":
		if !onPart || !p.BaseChanged || p.Sent() {
			return m, nil, true
		}
		id, repo, branch, label := s.ID, p.Repo, p.Branch, partKey(p)
		next, cmd := m.start(pendingAction{key: label, label: "merging " + p.On + " in", run: func() tea.Msg {
			if err := m.eng.EpicMerge(id, repo, branch); err != nil {
				return doneMsg{key: label, err: err}
			}
			return doneMsg{key: label, ok: "Merged " + p.On + " into " + branch + "."}
		}})
		return next, cmd, true
	case "X":
		prompt := fmt.Sprintf("Close the epic %s? Its home checkout goes; the parts' worktrees, branches and MRs stay.", s.Epic)
		id := s.ID
		next, cmd := m.ask(pendingAction{prompt: prompt, key: id, label: "closing", run: func() tea.Msg {
			if err := m.eng.SpaceDiscard(id); err != nil {
				return doneMsg{key: id, err: err}
			}
			return doneMsg{key: id, ok: "Closed " + s.Epic + "."}
		}})
		return next, cmd, true
	case "d", "p", "x", "b":
		return m, nil, true
	}
	return m, nil, false
}

// epicPartLines are an epic's part rows under it in the Dev list.
func (m Model) epicPartLines(s space.Space, inner int, selected bool) []string {
	var out []string
	for _, node := range s.Rows() {
		p := node.Part
		glyph, glyphTone, reason, reasonTone := m.partState(s, p)
		prefix := "  " + partPrefix(node)
		label := p.Slug(s.Epic)
		if p.Sent() {
			label += " B"
		}
		const reasonW = 34
		labelW := max(10, inner-reasonW-lipgloss.Width(prefix)-6)
		row := faint.Render(prefix) + tone(glyphTone).Render(glyph) + " " + fg.Render(fit(label, labelW)) + "  " + tone(reasonTone).Render(fit(reason, reasonW))
		if selected && m.devPart == partKey(p) {
			row = lipgloss.NewStyle().Background(colorSelBg).Render(ansi.Strip(row))
		}
		out = append(out, "    "+row)
	}
	return out
}

// openEpicFromBoard shows the epic an MR on the Board belongs to, with its part selected.
func (m Model) openEpicFromBoard(mr pilot.MR) Model {
	i := slices.IndexFunc(m.view.Spaces, func(s space.Space) bool { return s.IsEpic() && s.Epic == mr.Epic })
	if i < 0 {
		m.setFlash(mr.Epic+" isn't an epic on Dev any more.", true)
		return m
	}
	m.tab, m.chat = tabDev, false
	m.devSel, m.devPart = m.view.Spaces[i].ID, mr.Project+"\x00"+mr.SourceBranch
	return m
}

func (m Model) devActions(s space.Space) []action {
	if s.IsEpic() {
		return m.epicActions(s)
	}
	return spaceActions(s)
}

// newEpicSide explains a new epic beside the key input.
func (m Model) newEpicSide(w int) []string {
	pad, inner := "  ", w-4
	lines := []string{"", pad + dim.Render("NEW EPIC")}
	if m.newRepo != "" {
		lines = append(lines, pad+dim.Render("home   ")+fg.Render(ansi.Truncate(pilot.MR{Project: m.newRepo}.RepoName()+", off "+m.view.Config.Repos[m.newRepo].BaseBranch(), inner-7, "…")))
	}
	for _, paragraph := range []string{
		"You talk it through in Claude as usual. heron tells that session to name every part's branch after the key, and finds the parts by that name.",
		"Each part shows in the epic's card. s sends one to the Board when it's done, so reviews start while the rest are still being built.",
	} {
		lines = append(lines, "")
		for _, l := range wrap(paragraph, inner, 0) {
			lines = append(lines, pad+muted.Render(l))
		}
	}
	return append(lines, "", pad+key("enter", true)+" "+fg.Render("make the home, open Claude"), pad+key("esc", false)+" "+muted.Render("back to Dev"))
}

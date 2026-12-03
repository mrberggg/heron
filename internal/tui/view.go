package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/pilot"
)

const cardHeight = 6

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

var groupHints = map[pilot.Group]string{
	pilot.GroupYourMove:   "threads and fixes",
	pilot.GroupAgents:     "working for you",
	pilot.GroupReady:      "approved and green",
	pilot.GroupWaiting:    "on reviewers or checks",
	pilot.GroupDrafts:     "not ready for review",
	pilot.GroupToReview:   "not looked at yet",
	pilot.GroupBackToYou:  "new commits or replies",
	pilot.GroupReviewed:   "nothing new since",
	pilot.GroupFailed:     "pipeline or deploy failed",
	pilot.GroupRollingOut: "on its way to production",
	pilot.GroupLive:       "in production",
	pilot.GroupEarlier:    "settled and older",
	pilot.GroupParked:     "nobody's touched them lately",
}

var groupEmpty = map[pilot.Group]string{
	pilot.GroupYourMove:   "Nothing needs you.",
	pilot.GroupAgents:     "No agents running. Press a on a card in Your move to start one.",
	pilot.GroupReady:      "Nothing ready to merge yet.",
	pilot.GroupWaiting:    "Nothing waiting on others.",
	pilot.GroupDrafts:     "No drafts.",
	pilot.GroupToReview:   "No review requests.",
	pilot.GroupBackToYou:  "Nothing new on MRs you've reviewed.",
	pilot.GroupReviewed:   "Nothing reviewed in the last 30 days.",
	pilot.GroupFailed:     "Nothing failed after merging.",
	pilot.GroupRollingOut: "Nothing on its way.",
	pilot.GroupLive:       "Nothing went live in the last day.",
	pilot.GroupEarlier:    "No earlier merges.",
	pilot.GroupParked:     "Nothing parked.",
}

func (m Model) bodyHeight() int { return max(3, m.height-4) }

func (m Model) listWidth() int {
	if m.wide() {
		return m.contentWidth() - paneWidth - 1
	}
	return m.contentWidth()
}

func (m Model) View() string {
	if m.width == 0 {
		return ""
	}
	w := m.contentWidth()
	var body []string
	switch {
	case m.help:
		body = m.viewHelp(w)
	case m.settings:
		body = m.viewSettings(w)
	case m.sweeping:
		body = m.viewSweep(w)
	case m.tab == tabDev:
		body = m.viewDev(w)
	case m.focused:
		body = m.viewFocus(w)
	default:
		body = m.viewMain(w)
	}
	body = padLines(body, m.bodyHeight(), w)

	lines := append([]string{m.viewHeader(w), hline(w)}, body...)
	lines = append(lines, hline(w), m.viewFooter(w))
	if margin := (m.width - w) / 2; margin > 0 {
		pad := strings.Repeat(" ", margin)
		for i := range lines {
			lines[i] = pad + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

func padLines(lines []string, height, w int) []string {
	if len(lines) > height {
		lines = lines[:height]
	}
	for i := range lines {
		lines[i] = fit(lines[i], w)
	}
	for len(lines) < height {
		lines = append(lines, strings.Repeat(" ", w))
	}
	return lines
}

// ---------- header and footer ----------

func (m Model) viewHeader(w int) string {
	tabs := []string{}
	badges := map[tab]int{tabDev: m.devNeedsYou(), tabReview: m.reviewsWaiting()}
	failed := m.mergedFailed()
	for i, name := range []string{"Board", "Dev", "Review", "Merged"} {
		if tab(i) == m.tab {
			name = bright.Underline(true).Render(name)
		} else {
			name = muted.Render(name)
		}
		if tab(i) == tabMerged && failed > 0 {
			name += " " + tone(pilot.ToneBad).Render(fmt.Sprint(failed))
		}
		if n := badges[tab(i)]; n > 0 {
			name += " " + tone(pilot.ToneWarn).Render(fmt.Sprint(n))
		}
		tabs = append(tabs, name)
	}
	left := " " + strings.Join(tabs, "  ")

	right := m.accountLabel() + "   " + m.syncState() + " "
	if m.view.StaleDaemon {
		right = tone(pilot.ToneWarn).Render("daemon is an older build · heron stop once agents finish") + "   " + right
	}
	if m.view.Config.Agents.AutoOn() && !m.eng.AutoActive() {
		right = tone(pilot.ToneWarn).Render("auto paused") + "   " + right
	}
	return spread(left, right, w)
}

func (m Model) syncState() string {
	v := m.view
	poll := time.Duration(v.Config.PollSeconds) * time.Second
	age := time.Since(v.Snapshot.FetchedAt)
	switch {
	case v.Offline:
		return tone(pilot.ToneBad).Render("daemon not running · restart heron")
	case v.Refreshing:
		return focus.Render(spinner[m.frame%len(spinner)] + " syncing")
	case v.AuthFailed:
		return tone(pilot.ToneBad).Render("GitLab token rejected")
	case v.Failures > 0 && !v.Snapshot.FetchedAt.IsZero() && age > 3*poll:
		return tone(pilot.ToneWarn).Render("data " + pilot.Ago(v.Snapshot.FetchedAt) + " old")
	case v.Failures > 0:
		return tone(pilot.ToneWarn).Render("offline · retrying")
	case v.Snapshot.FetchedAt.IsZero():
		return dim.Render("not synced yet")
	}
	return dim.Render("synced " + pilot.Synced(v.Snapshot.FetchedAt))
}

func hints(pairs ...string) string {
	parts := []string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, focus.Render(pairs[i])+" "+dim.Render(pairs[i+1]))
	}
	return " " + strings.Join(parts, dim.Render("  "))
}

func (m Model) viewFooter(w int) string {
	switch {
	case m.pending != nil:
		return fit(" "+tone(pilot.ToneWarn).Bold(true).Render(m.pending.prompt)+"  "+muted.Render("y yes · any other key cancels"), w)
	case m.typing:
		return fit(" "+key("/", true)+" "+fg.Render(m.query)+focus.Render("▏")+dim.Render("  enter keep · esc clear"), w)
	case m.flash == "" && len(m.inflight) > 0:
		running := []string{}
		for key, label := range m.inflight {
			ref := key
			for _, mr := range m.view.Snapshot.MRs {
				if mr.Key == key {
					ref = fmt.Sprintf("!%d", mr.IID)
				}
			}
			running = append(running, label+" "+ref)
		}
		sort.Strings(running)
		return fit(" "+focus.Render(spinner[m.frame%len(spinner)]+" "+strings.Join(running, " · ")), w)
	case m.flash != "":
		style := muted
		if m.flashBad {
			style = tone(pilot.ToneBad)
		}
		return fit(" "+style.Render(m.flash), w)
	}
	var keys []string
	switch {
	case m.sweeping:
		return fit(hints("?", "keys", "space", "select", "a", "all safe", "x", "remove selected", "o", "open MR", "R", "rescan", "esc", "close"), w)
	case m.tab == tabDev && !m.settings:
		return fit(hints(append([]string{"?", "keys"}, m.devFooterKeys()...)...), w)
	case m.settings:
		keys = m.settingsKeys()
	case m.focused && m.showDiff:
		keys = []string{"esc", "back", "j/k", "scroll", "ctrl+d/u", "half page", "gg/G", "top/bottom", "y", "push", "n", "discard"}
	case m.focused && (m.tab == tabReview || m.tab == tabMerged):
		keys = []string{"esc", "back", "j/k", "scroll"}
	case m.focused:
		keys = []string{"esc", "back", "j/k", "scroll", "o", "open", "O", "repo org"}
	case m.board():
		keys = []string{"h/l", "column", m.jumpKeys(), "jump", "j/k", "card", "v", "list", "enter", "focus", "/", "filter"}
	default:
		keys = []string{"j/k", "move", m.jumpKeys(), "jump", "v", "board", "enter", "focus", "/", "filter", "D", strings.ToLower(m.quietName())}
	}
	if !m.settings {
		keys = append(keys, m.selectionKeys()...)
	}
	// ? goes first so it survives truncation on narrow terminals.
	return fit(hints(append([]string{"?", "keys"}, keys...)...), w)
}

// selectionKeys are the actions the selected MR offers right now.
func (m Model) selectionKeys() []string {
	switch m.tab {
	case tabReview:
		return []string{"o", "open"}
	case tabMerged:
		return []string{"o", "open", "p", "pipeline", "r", "revert"}
	}
	if _, ok := m.selectedRun(agent.StatusNeedsYou); ok {
		return []string{"y", "push", "d", "diff", "n", "discard"}
	}
	if _, ok := m.selectedRun(agent.StatusWorking); ok {
		return []string{"x", "stop agent"}
	}
	mr, ok := m.current()
	switch {
	case !ok:
		return nil
	case mr.Draft:
		return []string{"t", "mark ready"}
	case mr.Mergeable():
		return []string{"m", "merge"}
	case mr.Group() == pilot.GroupYourMove:
		return []string{"a", "agent"}
	}
	return nil
}

// ---------- main: list or board, plus the detail pane ----------

func (m Model) viewMain(w int) []string {
	height := m.bodyHeight()
	lw := m.listWidth()
	var left []string
	if m.board() {
		left = m.viewBoard(lw, height)
	} else {
		lines, _ := m.listLines(lw)
		if m.listOffset < len(lines) {
			lines = lines[m.listOffset:]
		}
		left = lines
	}
	left = padLines(left, height, lw)
	if !m.wide() {
		return left
	}
	pane := padLines(m.viewDetail(paneWidth, height), height, paneWidth)
	divider := lipgloss.NewStyle().Foreground(colorLine).Render("│")
	out := make([]string, height)
	for i := range out {
		out[i] = left[i] + divider + pane[i]
	}
	return out
}

// listLines renders the grouped list and reports which line holds the selection.
func (m Model) listLines(w int) ([]string, int) {
	inner := w - 4
	groups := m.groups()
	selectedLine := -1
	lines := []string{""}
	if m.query != "" {
		total := 0
		for _, mrs := range groups {
			total += len(mrs)
		}
		lines = append(lines, "  "+focus.Render("/"+m.query)+muted.Render(fmt.Sprintf("  %d match%s · esc clears", total, map[bool]string{true: "", false: "es"}[total == 1])), "")
	}
	section := func(g pilot.Group, mrs []pilot.MR) {
		name := lipgloss.NewStyle().Foreground(groupColors[g]).Bold(true).Render(pilot.GroupNames[g])
		lines = append(lines, "  "+name+"  "+muted.Render(fmt.Sprint(len(mrs)))+"  "+dim.Render(groupHints[g]))
		if len(mrs) == 0 {
			style := dim
			if g == pilot.GroupYourMove {
				style = tone(pilot.ToneOK)
			}
			lines = append(lines, "  "+style.Render(groupEmpty[g]))
		}
		prefixes := map[string]string{}
		for i, mr := range mrs {
			key := pilot.StackKey(mr)
			if m.tab == tabBoard && mr.Stack != "" && (i == 0 || pilot.StackKey(mrs[i-1]) != key) {
				var members []pilot.MR
				for _, other := range mrs[i:] {
					if pilot.StackKey(other) != key {
						break
					}
					members = append(members, other)
				}
				for _, node := range pilot.StackTree(members) {
					prefixes[node.MR.Key] = treePrefix(node)
				}
				lines = append(lines, "  "+focus.Render("≡ ")+bright.Render(mr.Stack)+"  "+dim.Render(pilot.StackSummary(members)))
			}
			if mr.Key == m.selected {
				selectedLine = len(lines)
			}
			lines = append(lines, "  "+m.row(mr, inner, mr.Key == m.selected, prefixes[mr.Key]))
		}
		lines = append(lines, "")
	}
	for _, g := range m.columns() {
		section(g, groups[g])
	}
	hidden := 0
	for _, g := range m.quietGroups() {
		hidden += len(groups[g])
	}
	if !m.showQuiet[m.tab] && hidden > 0 {
		lines = append(lines, "  "+dim.Render(fmt.Sprintf("▸ %d %s", hidden, strings.ToLower(m.quietName())))+faint.Render(" · D to show"))
	}
	return lines, selectedLine
}

// state is an MR's glyph and one reason, with an active agent run taking precedence.
func (m Model) state(mr pilot.MR) (glyph string, glyphTone pilot.Tone, reason string, reasonTone pilot.Tone) {
	spin := spinner[m.frame%len(spinner)]
	if label := m.inflight[mr.Key]; label != "" {
		return spin, pilot.ToneInfo, label + "…", pilot.ToneInfo
	}
	run, ok := m.view.ActiveRun(mr.Key)
	if !ok {
		glyph, glyphTone = mr.Glyph()
		reason, reasonTone = mr.Reason()
		if _, waiting := m.view.ReviewsRequested[mr.Key]; waiting && mr.Group() != pilot.GroupYourMove {
			reason, reasonTone = "bots reviewing…", pilot.ToneInfo
		}
		return
	}
	switch run.Status {
	case agent.StatusWorking:
		return spin, pilot.ToneInfo, "working · " + strings.TrimSuffix(pilot.Ago(run.StartedAt), " now"), pilot.ToneInfo
	case agent.StatusPushing:
		return spin, pilot.ToneInfo, "pushing…", pilot.ToneInfo
	}
	if run.HighRisk {
		return "◐", pilot.ToneBad, "review · high risk", pilot.ToneBad
	}
	return "◐", pilot.ToneWarn, "review · low risk", pilot.ToneWarn
}

// row is one MR on one line: glyph, ref, title, repo, the one reason, age.
// prefix draws the MR's place in its stack ahead of the title.
func (m Model) row(mr pilot.MR, w int, selected bool, prefix string) string {
	const glyphW, refW, ageW = 2, 7, 5
	repoW, reasonW := 16, 22
	if w < 100 {
		repoW, reasonW = 0, 18
	}
	titleW := max(10, w-glyphW-refW-repoW-reasonW-ageW-8)
	if repoW == 0 {
		titleW += 2
	}
	style := func(s lipgloss.Style) lipgloss.Style {
		if selected {
			return s.Background(colorSelBg)
		}
		return s
	}
	gap := style(lipgloss.NewStyle()).Render("  ")

	glyph, glyphTone, reason, reasonTone := m.state(mr)
	titleStyle := fg
	reasonStyle := tone(reasonTone)
	switch mr.Group() {
	case pilot.GroupWaiting:
		titleStyle, reasonStyle = muted, dim
	case pilot.GroupDrafts, pilot.GroupReviewed:
		titleStyle, reasonStyle = dim, faint
	}
	if selected {
		titleStyle = bright
	}
	repo := ""
	if repoW > 0 {
		repo = style(dim).Render(fit(mr.RepoName(), repoW)) + gap
	}
	return style(tone(glyphTone)).Render(fit(glyph, glyphW)) +
		style(muted).Render(fit(refLabel(mr), refW)) + gap +
		style(faint).Render(prefix) + style(titleStyle).Render(fit(mr.ShortTitle(), titleW-lipgloss.Width(prefix))) + gap +
		repo +
		style(reasonStyle).Render(fit(reason, reasonW)) + gap +
		style(dim).Render(fitRight(pilot.Ago(mr.UpdatedAt), ageW))
}

const boardGutter = 2

func (m Model) boardColWidth() int {
	cols := len(m.columns())
	return (m.listWidth() - 2 - boardGutter*(cols-1)) / cols
}

// columnLines lays a column's cards out, a stack as one card, and returns
// the lines with the first and last line of the selected MR (-1 if absent).
func (m Model) columnLines(cards []pilot.MR, w int) (lines []string, top, bottom int) {
	top, bottom = -1, -1
	for i := 0; i < len(cards); {
		if m.tab == tabBoard && cards[i].Stack != "" {
			j := i + 1
			for j < len(cards) && pilot.StackKey(cards[j]) == pilot.StackKey(cards[i]) {
				j++
			}
			block, rows := m.stackCard(cards[i:j], w)
			if line, ok := rows[m.selected]; ok {
				top, bottom = len(lines)+line, len(lines)+line
			}
			lines = append(lines, block...)
			i = j
			continue
		}
		block := m.card(cards[i], w, cards[i].Key == m.selected)
		if cards[i].Key == m.selected {
			top, bottom = len(lines), len(lines)+len(block)-1
		}
		lines = append(lines, block...)
		i++
	}
	return lines, top, bottom
}

// treePrefix draws an MR's place in its stack: │ for ancestors with more
// children below, then ├ or └ for itself.
func treePrefix(node pilot.StackNode) string {
	if node.Depth == 0 {
		return ""
	}
	var b strings.Builder
	for k := 1; k < node.Depth; k++ {
		if k < len(node.Open) && node.Open[k] {
			b.WriteString("│ ")
		} else {
			b.WriteString("  ")
		}
	}
	if node.Last {
		b.WriteString("└ ")
	} else {
		b.WriteString("├ ")
	}
	return b.String()
}

// stackCard is a stack's MRs as one card: a header naming the stack, then
// each MR on a line, indented under the one it builds on, with a second
// edge underneath so it reads as a pile. rows maps each MR to its line.
func (m Model) stackCard(members []pilot.MR, w int) (lines []string, rows map[string]int) {
	inner := w - 4
	rows = map[string]int{}
	selected := slices.ContainsFunc(members, func(mr pilot.MR) bool { return mr.Key == m.selected })
	border := colorMuted
	if selected {
		border = colorFocus
	}
	body := []string{
		focus.Render("≡ ") + bright.Render(fit(members[0].Stack, inner-2)),
		dim.Render(fit(pilot.StackSummary(members), inner)),
	}
	var current pilot.MR
	for _, node := range pilot.StackTree(members) {
		mr := node.MR
		glyph, glyphTone, _, _ := m.state(mr)
		prefix := treePrefix(node)
		text := fit(mr.ShortTitle(), max(0, inner-lipgloss.Width(prefix)-2-len(refLabel(mr))-1))
		rows[mr.Key] = len(body) + 1
		if mr.Key == m.selected {
			current = mr
			bg := lipgloss.NewStyle().Background(colorSelBg)
			body = append(body, bg.Render(faint.Background(colorSelBg).Render(prefix)+tone(glyphTone).Background(colorSelBg).Render(glyph)+bg.Render(" ")+
				muted.Background(colorSelBg).Render(refLabel(mr))+bg.Render(" ")+bright.Background(colorSelBg).Render(text)))
			continue
		}
		titleStyle := fg
		if g := mr.Group(); g == pilot.GroupWaiting || g == pilot.GroupDrafts || g == pilot.GroupParked {
			titleStyle = muted
		}
		body = append(body, faint.Render(prefix)+tone(glyphTone).Render(glyph)+" "+muted.Render(refLabel(mr))+" "+titleStyle.Render(text))
	}
	if selected {
		_, _, reason, reasonTone := m.state(current)
		body = append(body, tone(reasonTone).Render(fit("▸ "+reason, inner)))
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Width(w - 2)
	lines = strings.Split(box.Render(strings.Join(body, "\n")), "\n")
	shadow := " " + lipgloss.NewStyle().Foreground(border).Faint(true).Render("╰"+strings.Repeat("─", max(0, w-4))+"╯")
	return append(lines, shadow), rows
}

func (m Model) viewBoard(w, height int) []string {
	const gutter = boardGutter
	cols := m.columns()
	colW := (w - 2 - gutter*(len(cols)-1)) / len(cols)
	groups := m.groups()
	columns := make([][]string, len(cols))
	for c, g := range cols {
		cards := groups[g]
		color := groupColors[g]
		col := []string{
			spread(lipgloss.NewStyle().Foreground(color).Bold(true).Render(pilot.GroupNames[g]), muted.Render(fmt.Sprint(len(cards))), colW),
			lipgloss.NewStyle().Foreground(color).Render(strings.Repeat("━", colW)),
		}
		if len(cards) == 0 {
			box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorFaint).Foreground(colorDim).Width(colW-2).Padding(0, 1)
			col = append(col, strings.Split(box.Render(strings.Join(wrap(groupEmpty[g], colW-4, 4), "\n")), "\n")...)
		}
		body, _, _ := m.columnLines(cards, colW)
		room := max(1, height-1-len(col))
		offset := min(m.colOffsets[c], max(0, len(body)-room))
		if offset > 0 {
			col = append(col, dim.Render("↑ more"))
			room--
		}
		end := min(len(body), offset+room)
		if end < len(body) {
			end--
		}
		col = append(col, body[offset:end]...)
		if end < len(body) {
			col = append(col, dim.Render("↓ more"))
		}
		columns[c] = padLines(col, height-1, colW)
	}
	out := []string{""}
	for i := 0; i < height-1; i++ {
		parts := make([]string, len(cols))
		for c := range columns {
			parts[c] = columns[c][i]
		}
		out = append(out, " "+strings.Join(parts, strings.Repeat(" ", gutter)))
	}
	return out
}

func (m Model) card(mr pilot.MR, w int, selected bool) []string {
	inner := w - 4
	glyph, glyphTone, reason, reasonTone := m.state(mr)
	titleStyle, reasonStyle, border := fg, tone(reasonTone), colorLine
	if g := mr.Group(); g == pilot.GroupWaiting || g == pilot.GroupDrafts || g == pilot.GroupReviewed {
		titleStyle, reasonStyle, border = muted, dim, colorFaint
	}
	if selected {
		titleStyle, border = bright, colorFocus
	}
	title := wrap(mr.ShortTitle(), inner, 2)
	for len(title) < 2 {
		title = append(title, "")
	}
	body := []string{
		spread(tone(glyphTone).Render(glyph)+" "+muted.Render(refLabel(mr)), dim.Render(pilot.Ago(mr.UpdatedAt)), inner),
		titleStyle.Render(fit(title[0], inner)),
		titleStyle.Render(fit(title[1], inner)),
		reasonStyle.Render(fit(reason, inner)),
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Width(w - 2)
	return strings.Split(box.Render(strings.Join(body, "\n")), "\n")
}

// ---------- detail pane and focus ----------

func (m Model) facts(mr pilot.MR) [][2]string {
	var approvals, pipeline, reviews, threads string
	switch {
	case mr.Approvals == nil:
		approvals = dim.Render("unknown")
	case mr.Approvals.Approved:
		approvals = faint.Render(fmt.Sprintf("✓ approved by %d", len(mr.Approvals.By)))
	default:
		approvals = tone(pilot.ToneWarn).Render(fmt.Sprintf("%d more needed", mr.Approvals.Left))
		if len(mr.Approvals.By) > 0 {
			approvals += dim.Render(" · " + strings.Join(mr.Approvals.By, ", ") + " approved")
		}
	}
	switch label, t := mr.PipelineLabel(); t {
	case pilot.ToneOK:
		pipeline = faint.Render("✓ " + label)
	case pilot.ToneBad:
		pipeline = tone(t).Render("✗ " + label)
	default:
		pipeline = tone(t).Render(label)
	}
	if s := mr.Merged; s != nil {
		facts := [][2]string{{"merged", fg.Render(s.MergedAt.Local().Format("Jan 2 15:04")) + dim.Render(" · "+pilot.AgoText(s.MergedAt))}}
		if !s.Watched {
			return facts
		}
		facts = append(facts, [2]string{"pipeline", pipeline + dim.Render(" on "+mr.TargetBranch)})
		for _, d := range s.Deploys {
			status := faint.Render(d.Status)
			switch d.Status {
			case "success":
				status = tone(pilot.ToneOK).Render("✓ deployed") + dim.Render(" · seen "+pilot.AgoText(d.At))
			case "failed", "canceled":
				status = tone(pilot.ToneBad).Render("✗ " + d.Status)
			case "created", "blocked":
				status = tone(pilot.ToneInfo).Render("waiting for a manual deploy")
			case "running":
				status = tone(pilot.ToneInfo).Render("deploying")
			}
			facts = append(facts, [2]string{d.Env, status})
		}
		if s.HasProduction && len(s.Deploys) == 0 {
			facts = append(facts, [2]string{"production", faint.Render("not deployed yet")})
		}
		return facts
	}
	if at, waiting := m.view.ReviewsRequested[mr.Key]; waiting {
		reviews = tone(pilot.ToneInfo).Render("reviewing") + dim.Render(" · requested "+pilot.Synced(at))
	} else {
		var parts []string
		for _, bot := range m.view.Config.ReviewBots {
			i := slices.IndexFunc(mr.Scores, func(s pilot.BotScore) bool { return s.Name == bot.Name })
			switch {
			case i < 0:
				parts = append(parts, faint.Render(bot.Name+" —"))
			case mr.Scores[i].Perfect():
				parts = append(parts, faint.Render(bot.Name+" "+mr.Scores[i].String()))
			default:
				parts = append(parts, tone(pilot.ToneWarn).Render(bot.Name+" "+mr.Scores[i].String()))
			}
		}
		reviews = strings.Join(parts, dim.Render(" · "))
	}
	switch n, w := len(mr.Threads), len(mr.Waiting); {
	case n > 0 && w > 0:
		threads = tone(pilot.ToneWarn).Render(fmt.Sprintf("%d open", n)) + dim.Render(fmt.Sprintf(" · %d waiting on reviewer", w))
	case n > 0:
		threads = tone(pilot.ToneWarn).Render(fmt.Sprintf("%d open", n))
	case w > 0:
		threads = dim.Render(fmt.Sprintf("%d waiting on reviewer", w))
	default:
		threads = faint.Render("none open")
	}
	facts := [][2]string{{"approvals", approvals}, {"pipeline", pipeline}}
	if mr.Stack != "" {
		facts = append([][2]string{{"stack", fg.Render(mr.Stack) + dim.Render(" · updated by merging, never force-pushed")}}, facts...)
	}
	if mr.Epic != "" {
		facts = append([][2]string{{"epic", fg.Render("◇ "+mr.Epic) + dim.Render(" · e opens it on Dev")}}, facts...)
	}
	if len(m.view.Config.ReviewBots) > 0 {
		facts = append(facts, [2]string{"bots", reviews})
	}
	facts = append(facts, [2]string{"threads", threads})
	for _, c := range mr.Checks {
		value := faint.Render("fine")
		switch {
		case c.Flagged:
			value = tone(pilot.ToneWarn).Render(strings.TrimPrefix(c.Short(), c.Name+" "))
		case c.Total > 0:
			value = faint.Render(fmt.Sprintf("+%d%s", c.Total, map[bool]string{true: "", false: " " + c.Unit}[c.Unit == ""]))
		}
		facts = append(facts, [2]string{strings.ToLower(c.Name), value})
	}
	return facts
}

type action struct {
	key, label string
	primary    bool
}

func (m Model) actions(mr pilot.MR) []action {
	if mr.Merged != nil {
		out := []action{{key: "o", label: "Open in GitLab", primary: mr.Group() != pilot.GroupFailed}}
		if mr.Pipeline != nil {
			out = append(out, action{key: "p", label: "Open the pipeline on " + mr.TargetBranch})
		}
		return append(out, action{key: "r", label: "Revert: open an MR that undoes it", primary: mr.Group() == pilot.GroupFailed})
	}
	if mr.Review != nil {
		out := []action{{key: "o", label: "Open in GitLab", primary: true}, {key: "enter", label: "Focus: every open thread"}}
		if mr.Pipeline != nil {
			out = append(out, action{key: "p", label: "Open the pipeline"})
		}
		return out
	}
	if run, ok := m.view.ActiveRun(mr.Key); ok {
		switch run.Status {
		case agent.StatusNeedsYou:
			return []action{
				{key: "y", label: approveLabel(run), primary: true},
				{key: "d", label: "View the diff"},
				{key: "n", label: "Discard the agent's work"},
			}
		case agent.StatusWorking:
			return []action{{key: "enter", label: "Watch the agent's log", primary: true}, {key: "x", label: "Stop the agent"}}
		}
		return []action{{key: "enter", label: "Watch the agent's log", primary: true}}
	}
	var out []action
	if run, ok := m.latestRun(mr.Key); ok && run.Undoable() {
		out = append(out, action{key: "u", label: "Undo the automatic rebase"})
	}
	if mr.Mergeable() {
		out = append(out, action{key: "m", label: "Merge into " + mr.TargetBranch, primary: true})
	}
	if _, mapped := m.view.Config.Repos[mr.Project]; mapped && mr.Group() == pilot.GroupYourMove {
		out = append(out, action{key: "a", label: "Hand to an agent", primary: len(out) == 0})
	}
	if mr.Draft {
		out = append(out, action{key: "t", label: "Mark ready for review", primary: len(out) == 0})
	}
	if !mr.Draft && len(m.view.Config.ReviewBots) > 0 && !mr.ScoresPerfect() {
		out = append(out, action{key: "g", label: "Ask " + m.view.Config.BotNames() + " to review"})
	}
	if _, mapped := m.view.Config.Repos[mr.Project]; mapped {
		out = append(out, action{key: "w", label: "Work on it in Dev"})
	}
	out = append(out, action{key: "enter", label: "Focus: every thread in full"})
	out = append(out, action{key: "o", label: "Open in GitLab", primary: len(out) == 1})
	return out
}

func approveLabel(run agent.Run) string {
	switch n := repliesToPost(run); {
	case run.Rebase && n > 0:
		return fmt.Sprintf("Force-push the rebase and reply on %d thread%s", n, plural(n))
	case run.Rebase:
		return "Force-push the rebased branch"
	case run.MergeParent && n > 0:
		return fmt.Sprintf("Push the merge of %s and reply on %d thread%s", run.Target, n, plural(n))
	case run.MergeParent:
		return "Push the merge of " + run.Target
	case run.Commits > 0 && n > 0:
		return fmt.Sprintf("Push %d commit%s and reply on %d thread%s", run.Commits, plural(run.Commits), n, plural(n))
	case run.Commits > 0:
		return fmt.Sprintf("Push %d commit%s", run.Commits, plural(run.Commits))
	case n > 0:
		return fmt.Sprintf("Reply on %d thread%s (no code changes)", n, plural(n))
	}
	return "Close the run (nothing to post)"
}

// latestRun is the MR's most recent agent run, finished or not.
func (m Model) latestRun(key string) (agent.Run, bool) {
	for _, r := range m.view.Runs {
		if r.Key == key {
			return r, true
		}
	}
	return agent.Run{}, false
}

// agentLines describes a run: progress while working, the report once done.
// full adds checks, replies and the whole log, for the focus view.
func (m Model) agentLines(run agent.Run, inner int, full bool) []string {
	profile := m.view.Config.Profile(run.Profile).Label
	var out []string
	add := func(s string) { out = append(out, s) }
	summaryLines, logLines := 4, 5
	if full {
		summaryLines, logLines = 0, 40
	}

	switch run.Status {
	case agent.StatusWorking, agent.StatusPushing:
		label := "Agent working"
		if run.Status == agent.StatusPushing {
			label = "Pushing"
		}
		add(focus.Render(spinner[m.frame%len(spinner)]+" "+label) + dim.Render(fmt.Sprintf(" · %s · as %s", pilot.Ago(run.StartedAt), profile)))
	case agent.StatusNeedsYou:
		stat := fmt.Sprintf("%d commit%s", run.Commits, plural(run.Commits))
		if run.DiffStat != "" {
			stat += " · " + run.DiffStat
		}
		add(tone(pilot.ToneWarn).Render("◐ Agent finished") + dim.Render(" · "+stat))
	case agent.StatusPushed:
		if run.AutoPushed {
			add(tone(pilot.ToneOK).Render("✓ Rebased and pushed without asking") + dim.Render(" · "+pilot.Ago(run.FinishedAt)))
			if run.Undoable() {
				left := max(time.Hour, time.Until(run.FinishedAt.Add(agent.UndoWindow)).Round(time.Hour))
				add(dim.Render(fmt.Sprintf("u undoes it for another %s", strings.TrimSuffix(left.String(), "0m0s"))))
			}
			break
		}
		add(tone(pilot.ToneOK).Render("✓ Pushed") + dim.Render(fmt.Sprintf(" · %d repl%s posted · %s", run.PushedReplies, map[bool]string{true: "y", false: "ies"}[run.PushedReplies == 1], pilot.Ago(run.FinishedAt))))
	case agent.StatusFailed:
		add(tone(pilot.ToneBad).Render("✗ Agent failed") + dim.Render(" · "+pilot.Ago(run.FinishedAt)))
	case agent.StatusStopped:
		add(dim.Render("Agent stopped · " + pilot.Ago(run.FinishedAt)))
	case agent.StatusDiscarded:
		add(dim.Render("Agent's work discarded"))
	case agent.StatusUndone:
		add(dim.Render("Automatic rebase undone · " + pilot.Ago(run.FinishedAt)))
	}
	if run.AutoVerdict != "" {
		label := "Asked because "
		if run.AutoPushed {
			label = "Safe to push: "
		}
		for _, l := range wrap(label+run.AutoVerdict, inner, 3) {
			add(muted.Render(l))
		}
	}
	if run.Auto && run.Reason != "" {
		add(dim.Render("started automatically · " + run.Reason))
	}
	if run.Error != "" {
		for _, l := range wrap(run.Error, inner, 3) {
			add(tone(pilot.ToneBad).Render(l))
		}
	}

	if r := run.Report; r != nil {
		for _, l := range wrap(r.Summary, inner, summaryLines) {
			add(fg.Render(l))
		}
		if run.HighRisk {
			add(tone(pilot.ToneBad).Render("High risk"))
			for _, reason := range run.RiskReasons {
				for i, l := range wrap(reason, inner-2, 2) {
					prefix := "  "
					if i == 0 {
						prefix = "· "
					}
					add(tone(pilot.ToneBad).Render(prefix + l))
				}
			}
		} else {
			add(tone(pilot.ToneOK).Render("Low risk"))
		}
		if full {
			for _, c := range r.Checks {
				mark := tone(pilot.ToneOK).Render("✓ ")
				if !c.Passed {
					mark = tone(pilot.ToneBad).Render("✗ ")
				}
				add(mark + muted.Render(ansi.Truncate(c.Command, inner-2, "…")))
			}
			if len(r.Threads) > 0 {
				add("")
				add(dim.Render("REPLIES TO POST"))
			}
			for _, t := range r.Threads {
				add(focus.Render("│ ") + muted.Render(t.Action))
				for _, l := range wrap(t.Reply, inner-2, 0) {
					add(focus.Render("│ ") + fg.Render(l))
				}
			}
		}
	}

	if run.Status == agent.StatusWorking || full {
		if full {
			add("")
			add(dim.Render("LOG"))
		}
		start := max(0, len(run.Log)-logLines)
		for _, l := range run.Log[start:] {
			add(dim.Render(ansi.Truncate(l.Text, inner, "…")))
		}
	}
	return out
}

func refLabel(mr pilot.MR) string { return fmt.Sprintf("!%d", mr.IID) }

func (m Model) viewDetail(w, height int) []string {
	mr, ok := m.current()
	pad := "  "
	inner := w - 4
	if !ok {
		return []string{"", pad + dim.Render("No merge request selected.")}
	}
	lines := []string{
		"",
		pad + muted.Render(fmt.Sprintf("%s !%d · %s", mr.RepoName(), mr.IID, pilot.Ago(mr.UpdatedAt))),
	}
	for _, l := range wrap(mr.ShortTitle(), inner, 3) {
		lines = append(lines, pad+bright.Render(l))
	}
	lines = append(lines, pad+dim.Render(ansi.Truncate(mr.SourceBranch+" → "+mr.TargetBranch, inner, "…")), "")

	glyph, glyphTone, _, _ := m.state(mr)
	summary, summaryTone := mr.Summary()
	for i, l := range wrap(summary, inner-2, 3) {
		prefix := "  "
		if i == 0 {
			prefix = tone(glyphTone).Render(glyph) + " "
		}
		lines = append(lines, pad+prefix+tone(summaryTone).Render(l))
	}
	lines = append(lines, "")
	for _, f := range m.facts(mr) {
		lines = append(lines, pad+dim.Render(fit(f[0], 11))+f[1])
	}

	if run, ok := m.latestRun(mr.Key); ok && (run.Status.Active() || run.Undoable() || run.Status == agent.StatusFailed && time.Since(run.FinishedAt) < 24*time.Hour) {
		lines = append(lines, "")
		for _, l := range m.agentLines(run, inner, false) {
			lines = append(lines, pad+l)
		}
	} else if len(mr.Threads) > 0 {
		t := mr.Threads[0]
		where := t.Author
		if t.Path != "" {
			where += fmt.Sprintf(" · %s:%d", t.Path, t.Line)
		}
		body := []string{muted.Render(ansi.Truncate(where, inner-4, "…"))}
		for _, l := range wrap(t.Body, inner-4, 3) {
			body = append(body, fg.Render(l))
		}
		box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorLine).Padding(0, 1).Width(inner - 2)
		lines = append(lines, "")
		for _, l := range strings.Split(box.Render(strings.Join(body, "\n")), "\n") {
			lines = append(lines, pad+l)
		}
		if more := len(mr.Threads) - 1; more > 0 {
			lines = append(lines, pad+dim.Render(fmt.Sprintf("+ %d more thread%s · enter to read", more, map[bool]string{true: "", false: "s"}[more == 1])))
		}
	}

	if hint := m.stackMoveHint(mr); hint != "" {
		lines = append(lines, "")
		for _, l := range wrap(hint, inner-2, 3) {
			lines = append(lines, pad+muted.Render(l))
		}
	}

	footer := []string{pad + dim.Render("NEXT")}
	if mr.Review == nil {
		footer = append([]string{pad + dim.Render("agents run as ") + fg.Render(m.eng.AgentProfile(mr.Project).Label), ""}, footer...)
	}
	for _, a := range m.actions(mr) {
		label := fg.Render(a.label)
		if !a.primary {
			label = muted.Render(a.label)
		}
		footer = append(footer, pad+key(a.key, a.primary)+" "+label)
	}
	footer = append(footer, "")
	for len(lines)+len(footer) < height {
		lines = append(lines, "")
	}
	return append(lines, footer...)
}

func (m Model) viewFocus(w int) []string {
	mr, ok := m.current()
	if !ok {
		return []string{"", "  " + dim.Render("No merge request selected.")}
	}
	inner := min(w-4, 120)
	pad := strings.Repeat(" ", max(2, (w-inner)/2))
	if m.showDiff {
		return m.viewDiff(mr, inner, pad)
	}
	lines := []string{
		"",
		pad + dim.Render("esc ←  ") + muted.Render(fmt.Sprintf("%s · %s → %s", mr.Ref(), mr.SourceBranch, mr.TargetBranch)),
	}
	for _, l := range wrap(mr.Title, inner, 3) {
		lines = append(lines, pad+bright.Render(l))
	}
	facts := []string{}
	for _, f := range m.facts(mr) {
		facts = append(facts, dim.Render(f[0])+" "+f[1])
	}
	lines = append(lines, pad+strings.Join(facts, "   "), "")

	glyph, glyphTone, _, _ := m.state(mr)
	summary, summaryTone := mr.Summary()
	lines = append(lines, pad+tone(glyphTone).Render(glyph)+" "+tone(summaryTone).Render(summary), "")

	lines = append(lines, pad+dim.Render(fmt.Sprintf("OPEN THREADS · %d", len(mr.Threads))))
	if len(mr.Threads) == 0 {
		lines = append(lines, pad+faint.Render("None."))
	}
	for _, t := range mr.Threads {
		where := t.Author
		if t.Path != "" {
			where += fmt.Sprintf(" · %s:%d", t.Path, t.Line)
		}
		if t.Replies > 0 {
			where += fmt.Sprintf(" · %d repl%s", t.Replies, map[bool]string{true: "y", false: "ies"}[t.Replies == 1])
		}
		lines = append(lines, "", pad+tone(pilot.ToneWarn).Render("│ ")+muted.Render(where))
		for _, l := range wrap(t.Body, inner-2, 0) {
			lines = append(lines, pad+tone(pilot.ToneWarn).Render("│ ")+fg.Render(l))
		}
	}
	for _, c := range mr.Flagged() {
		lines = append(lines, "", pad+dim.Render(strings.ToUpper(c.Name)+" · ")+tone(pilot.ToneWarn).Render(ansi.Truncate(c.Sentence(), inner-len(c.Name)-3, "…")))
		for i, l := range c.Lines {
			if i == 12 {
				lines = append(lines, pad+dim.Render(fmt.Sprintf("+ %d more", len(c.Lines)-i)))
				break
			}
			lines = append(lines, pad+tone(pilot.ToneWarn).Render(fitRight(fmt.Sprintf("+%d", l.Value), 6))+"  "+fg.Render(ansi.Truncate(l.Text, inner-8, "…")))
		}
	}
	if mr.Review != nil {
		scroll := min(m.focusScroll, max(0, len(lines)-m.bodyHeight()))
		return lines[scroll:]
	}
	lines = append(lines, "", pad+dim.Render("AGENT"))
	if run, ok := m.latestRun(mr.Key); ok {
		for _, l := range m.agentLines(run, inner, true) {
			lines = append(lines, pad+l)
		}
	} else if mr.Group() == pilot.GroupYourMove {
		lines = append(lines, pad+muted.Render("No agent has worked on this MR. Press a to hand it to one."))
	} else {
		lines = append(lines, pad+faint.Render("No agent has worked on this MR."))
	}
	lines = append(lines, pad+dim.Render(fmt.Sprintf("Agents for %s run as ", mr.RepoName()))+fg.Render(m.eng.AgentProfile(mr.Project).Label)+dim.Render(" · O to change"))
	scroll := min(m.focusScroll, max(0, len(lines)-m.bodyHeight()))
	return lines[scroll:]
}

func (m Model) viewDiff(mr pilot.MR, inner int, pad string) []string {
	run, _ := m.view.ActiveRun(mr.Key)
	lines := []string{"", pad + dim.Render("esc ←  ") + muted.Render(fmt.Sprintf("The agent's change on !%d", mr.IID)) + dim.Render(" · "+run.DiffStat), ""}
	if m.diffRun != run.ID || m.diffText == "" {
		return append(lines, pad+dim.Render("Loading the diff…"))
	}
	lines = append(lines, diffLines(m.diffText, inner, pad)...)
	scroll := min(m.focusScroll, max(0, len(lines)-m.bodyHeight()))
	return lines[scroll:]
}

// diffLines colors a unified diff, one screen line per diff line.
func diffLines(text string, inner int, pad string) []string {
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		style := fg
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"), strings.HasPrefix(l, "diff "), strings.HasPrefix(l, "index "):
			style = bright
		case strings.HasPrefix(l, "@@"):
			style = focus
		case strings.HasPrefix(l, "+"):
			style = tone(pilot.ToneOK)
		case strings.HasPrefix(l, "-"):
			style = tone(pilot.ToneBad)
		}
		lines = append(lines, pad+style.Render(ansi.Truncate(strings.ReplaceAll(l, "\t", "    "), inner, "…")))
	}
	return lines
}

// mergedFailed counts merged MRs whose pipeline or deploy failed.
func (m Model) mergedFailed() int {
	n := 0
	for _, mr := range m.view.Snapshot.Merged {
		if mr.Group() == pilot.GroupFailed {
			n++
		}
	}
	return n
}

// reviewsWaiting counts review MRs that need a look: new, or back to you.
func (m Model) reviewsWaiting() int {
	n := 0
	for _, mr := range m.view.Snapshot.Reviews {
		if g := mr.Group(); !mr.Draft && (g == pilot.GroupToReview || g == pilot.GroupBackToYou) {
			n++
		}
	}
	return n
}

func (m Model) jumpKeys() string { return fmt.Sprintf("1-%d", len(m.columns())) }

func (m Model) viewHelp(w int) []string {
	pad := "  "
	rows := [][2]string{
		{"j / k", "move (board: within a column)"},
		{"h / l", "board: previous / next column"},
		{"v", "switch list and board"},
		{"enter", "focus the MR: every thread in full"},
		{"esc", "back, or clear the filter"},
		{"/", "filter by title, branch, repo or !iid"},
		{"m", "merge (only when GitLab says it's ready; asks first)"},
		{"o / p", "open the MR / its pipeline in the browser"},
		{"a", "hand the MR to an agent (threads, failing CI, JS growth)"},
		{"y / n", "agent finished: push and reply / discard its work"},
		{"d", "agent finished: view its diff"},
		{"x", "stop a working agent"},
		{"u", "undo a rebase heron pushed without asking (for a day)"},
		{",", "settings: Claude accounts, repos, agents, integrations, thresholds"},
		{"W", "worktrees: find and remove the ones you're done with"},
		{"A", "pause or resume agents starting on their own for new feedback"},
		{"t", "mark the MR ready for review, or back to draft"},
		{"w", "send the MR back to Dev: a space on its branch, shipped by pushing to it"},
		{"", "Dev, on such a space: b back to Board (MR unchanged)"},
		{"g", "ask the review bots to review the MR again"},
		{"D", "show or hide drafts (Review: MRs you've reviewed)"},
		{"R", "refresh now"},
		{"H / L", "previous / next tab (tab and shift+tab too)"},
		{"O", "in focus: the Claude account agents use for this repo"},
		{"1 – 5", "jump to a column: Your move, Agents, Ready, Waiting, Drafts"},
		{"", "on Review: To review, Back to you, Reviewed"},
		{"tab", "switch tabs: Board (your MRs), Dev (spaces), Review (others' MRs)"},
		{"", "Dev: n new space · enter open its chat · d diff · s ship · o jump in · x stop · p park · X discard"},
		{"", "in a chat: enter send · ctrl+s create the worktree · ctrl+y take the suggestion"},
		{"q", "detach: the daemon keeps polling and agents keep working (heron stop ends it)"},
	}
	lines := []string{"", pad + bright.Render("Keys"), ""}
	for _, r := range rows {
		lines = append(lines, pad+focus.Render(fit(r[0], 14))+fg.Render(r[1]))
	}
	return append(lines, "", pad+dim.Render("Any key closes this."))
}

// accountLabel is the account agents run as, in the header: quiet when all is
// well, red when it isn't signed in to the org it should be.
func (m Model) accountLabel() string {
	profile := m.eng.ActiveProfile()
	status := m.view.Profiles[profile.ID]
	switch {
	case status.CheckedAt.IsZero():
		return dim.Render(profile.Label)
	case !status.LoggedIn || status.Err != "":
		return tone(pilot.ToneBad).Render(profile.Label + " · signed out · ,")
	case status.OrgName != profile.Label:
		return tone(pilot.ToneBad).Render(status.OrgName + " (expected " + profile.Label + ") · ,")
	}
	return muted.Render(status.OrgName)
}

// stackMoveHint explains a missing "a" on a stack member that isn't your move
// itself while its card sits in Your move for its siblings.
func (m Model) stackMoveHint(mr pilot.MR) string {
	if mr.Stack == "" || mr.Review != nil || mr.Merged != nil || mr.Group() == pilot.GroupYourMove {
		return ""
	}
	var yours []string
	for _, o := range m.mrs() {
		if o.Key != mr.Key && pilot.StackKey(o) == pilot.StackKey(mr) && o.Group() == pilot.GroupYourMove {
			yours = append(yours, fmt.Sprintf("!%d", o.IID))
		}
	}
	if len(yours) == 0 {
		return ""
	}
	where := map[pilot.Group]string{pilot.GroupWaiting: "waiting on others", pilot.GroupReady: "ready to merge",
		pilot.GroupDrafts: "a draft", pilot.GroupParked: "parked"}[mr.Group()]
	if len(yours) == 1 {
		return fmt.Sprintf("This MR is %s, so there's nothing for an agent here. In this stack, %s is your move.", where, yours[0])
	}
	return fmt.Sprintf("This MR is %s, so there's nothing for an agent here. In this stack, %s and %s are your move.",
		where, strings.Join(yours[:len(yours)-1], ", "), yours[len(yours)-1])
}

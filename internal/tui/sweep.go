package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/sweep"
)

var sweepGroups = []struct {
	group       sweep.Group
	name, hint  string
	color       func() lipgloss.TerminalColor
	collapsed   bool
	preselected bool
}{
	{sweep.GroupSafe, "SAFE TO REMOVE", "MR merged or closed, nothing uncommitted or unpushed", func() lipgloss.TerminalColor { return toneColors[pilot.ToneOK] }, false, true},
	{sweep.GroupPushed, "ALL ON GITLAB", "clean and pushed, but the MR is open or there isn't one", func() lipgloss.TerminalColor { return colorFocus }, false, false},
	{sweep.GroupWork, "HAS WORK", "uncommitted changes are lost on removal; unpushed commits stay on the branch", func() lipgloss.TerminalColor { return toneColors[pilot.ToneWarn] }, false, false},
	{sweep.GroupKept, "KEPT", "main checkouts, base branches and worktrees an agent is using", func() lipgloss.TerminalColor { return colorDim }, true, false},
}

type sweepLoadedMsg struct {
	trees []sweep.Worktree
	err   error
}

type sweepRemovedMsg struct {
	removed int
	err     error
}

func (m Model) loadSweep() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		trees, err := m.eng.Worktrees(ctx)
		return sweepLoadedMsg{trees: trees, err: err}
	}
}

func (m Model) openSweep() (Model, tea.Cmd) {
	m.sweeping, m.sweepLoading, m.sweepRow, m.sweepOffset = true, true, 0, 0
	return m, m.loadSweep()
}

// sweepOrder is the selectable worktrees in display order.
func (m Model) sweepOrder() []sweep.Worktree {
	var out []sweep.Worktree
	for _, g := range sweepGroups {
		if g.collapsed {
			continue
		}
		for _, w := range m.sweepTrees {
			if w.Group() == g.group {
				out = append(out, w)
			}
		}
	}
	return out
}

func (m Model) selectedTrees() []sweep.Worktree {
	var out []sweep.Worktree
	for _, w := range m.sweepTrees {
		if m.sweepSel[w.Path] {
			out = append(out, w)
		}
	}
	return out
}

func (m Model) handleSweepKey(k string) (Model, tea.Cmd) {
	order := m.sweepOrder()
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "esc", "W":
		m.sweeping = false
	case "j", "down":
		m.sweepRow = min(m.sweepRow+1, max(0, len(order)-1))
	case "k", "up":
		m.sweepRow = max(m.sweepRow-1, 0)
	case " ":
		if m.sweepRow < len(order) {
			path := order[m.sweepRow].Path
			m.sweepSel[path] = !m.sweepSel[path]
		}
	case "a":
		all := true
		for _, w := range m.sweepTrees {
			if w.Safe && !m.sweepSel[w.Path] {
				all = false
			}
		}
		for _, w := range m.sweepTrees {
			if w.Safe {
				m.sweepSel[w.Path] = !all
			}
		}
	case "o":
		if m.sweepRow < len(order) && order[m.sweepRow].MR != nil {
			openURL(order[m.sweepRow].MR.WebURL)
		}
	case "R":
		if !m.sweepLoading {
			m.sweepLoading = true
			return m, m.loadSweep()
		}
	case "x":
		trees := m.selectedTrees()
		if len(trees) == 0 || m.sweepLoading {
			m.setFlash("Nothing selected: space selects a worktree, a selects every safe one.", false)
			return m, nil
		}
		dirty, unpushed := 0, 0
		for _, w := range trees {
			if w.Dirty > 0 {
				dirty++
			}
			if w.Unpushed != 0 {
				unpushed++
			}
		}
		prompt := fmt.Sprintf("Remove %d worktree%s?", len(trees), plural(len(trees)))
		switch {
		case dirty > 0:
			prompt = fmt.Sprintf("Remove %d worktree%s? %d %s uncommitted changes that will be lost.", len(trees), plural(len(trees)), dirty, map[bool]string{true: "has", false: "have"}[dirty == 1])
		case unpushed > 0:
			prompt += fmt.Sprintf(" %d %s unpushed commits; their branches are kept.", unpushed, map[bool]string{true: "has", false: "have"}[unpushed == 1])
		}
		force := dirty > 0
		return m.ask(pendingAction{prompt: prompt, key: "sweep", label: "removing worktrees", run: func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			n, err := m.eng.RemoveWorktrees(ctx, trees, force)
			return sweepRemovedMsg{removed: n, err: err}
		}})
	}
	return m, nil
}

func (m Model) viewSweep(w int) []string {
	pad := "  "
	inner := w - 4
	counts := map[sweep.Group]int{}
	for _, t := range m.sweepTrees {
		counts[t.Group()]++
	}
	title := pad + bright.Render("Worktrees")
	switch {
	case m.sweepLoading && len(m.sweepTrees) == 0:
		return []string{"", title, "", pad + focus.Render(spinner[m.frame%len(spinner)]+" ") + muted.Render("Checking every worktree: uncommitted files, what GitLab has, and each branch's MR…")}
	case m.sweepLoading:
		title += "  " + focus.Render(spinner[m.frame%len(spinner)]+" rescanning")
	default:
		title += "  " + muted.Render(fmt.Sprintf("%d · %d safe to remove · %d selected", len(m.sweepTrees), counts[sweep.GroupSafe], len(m.selectedTrees())))
	}
	head := []string{"", title}
	if m.sweepErr != "" {
		head = append(head, pad+tone(pilot.ToneBad).Render(ansi.Truncate(m.sweepErr, inner, "…")))
	}
	head = append(head, "")

	home, _ := os.UserHomeDir()
	order := m.sweepOrder()
	var body []string
	selectedLine, row := 0, 0
	for _, g := range sweepGroups {
		n := counts[g.group]
		name := lipgloss.NewStyle().Foreground(g.color()).Bold(true).Render(g.name)
		body = append(body, pad+name+"  "+muted.Render(fmt.Sprint(n))+"  "+dim.Render(g.hint))
		if g.collapsed || n == 0 {
			body = append(body, "")
			continue
		}
		for _, t := range m.sweepTrees {
			if t.Group() != g.group {
				continue
			}
			cursor := row < len(order) && row == m.sweepRow
			if cursor {
				selectedLine = len(body)
			}
			row++
			box := dim.Render("[ ]")
			if m.sweepSel[t.Path] {
				box = focus.Render("[x]")
			}
			branchStyle, rowStyle := fg, lipgloss.NewStyle()
			if cursor {
				branchStyle, rowStyle = bright.Background(colorSelBg), rowStyle.Background(colorSelBg)
			}
			const repoW, statusW, ageW = 15, 46, 5
			owner := ""
			if t.Owner != "" {
				owner = " · " + t.Owner
			}
			pathW := max(10, inner-4-repoW-statusW-ageW-50)
			path := strings.Replace(t.Path, home, "~", 1)
			line := box + rowStyle.Render(" ") +
				rowStyle.Render(dim.Render(fit(pilot.MR{Project: t.Repo}.RepoName(), repoW))+" ") +
				branchStyle.Render(fit(t.Branch, 40)) + rowStyle.Render("  ") +
				rowStyle.Render(tone(statusTone(t)).Render(fit(t.Status()+owner, statusW))+"  ") +
				rowStyle.Render(dim.Render(fitRight(ageOf(t), ageW))+"  ") +
				rowStyle.Render(faint.Render(ansi.TruncateLeft(path, max(0, lipgloss.Width(path)-pathW), "…")))
			body = append(body, pad+line)
		}
		body = append(body, "")
	}
	room := m.bodyHeight() - len(head)
	offset := m.sweepOffset
	switch {
	case selectedLine < offset:
		offset = max(0, selectedLine-1)
	case selectedLine >= offset+room:
		offset = selectedLine - room + 1
	}
	if offset < len(body) {
		body = body[offset:]
	}
	return append(head, body...)
}

func statusTone(t sweep.Worktree) pilot.Tone {
	switch t.Group() {
	case sweep.GroupSafe:
		return pilot.ToneOK
	case sweep.GroupWork:
		return pilot.ToneWarn
	}
	return pilot.ToneIdle
}

func ageOf(t sweep.Worktree) string {
	if t.LastCommit.IsZero() {
		return ""
	}
	return strings.TrimSuffix(pilot.Ago(t.LastCommit), " ago")
}

package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/mrberggg/heron/internal/pilot"
)

// Color roles from the design: only failures, your move, ready and focus get color.
var (
	colorFg, colorBright, colorMuted, colorDim, colorFaint, colorLine lipgloss.TerminalColor
	colorFocus, colorSelBg, colorKeyBg, colorOnFocus                  lipgloss.TerminalColor
	// colorAgent marks what goes to or comes from the coding agent.
	colorAgent lipgloss.TerminalColor

	toneColors  map[pilot.Tone]lipgloss.TerminalColor
	groupColors map[pilot.Group]lipgloss.TerminalColor

	fg, bright, muted, dim, faint, focus lipgloss.Style
)

// palette is one theme's colors for each role.
type palette struct {
	fg, bright, muted, dim, faint, line lipgloss.TerminalColor
	focus, selBg, keyBg, onFocus, agent lipgloss.TerminalColor
	ok, warn, bad                       lipgloss.TerminalColor
}

func adaptive(light, dark string) lipgloss.AdaptiveColor {
	return lipgloss.AdaptiveColor{Light: light, Dark: dark}
}

// catppuccin maps a Catppuccin flavor onto heron's roles. Its colors, in order:
// text, subtext1, overlay1, overlay0, surface2, surface0, surface1, base,
// lavender, teal, green, yellow, red.
func catppuccin(c ...string) palette {
	h := func(i int) lipgloss.Color { return lipgloss.Color(c[i]) }
	return palette{fg: h(1), bright: h(0), muted: h(2), dim: h(3), faint: h(4), line: h(5),
		focus: h(8), selBg: h(5), keyBg: h(6), onFocus: h(7), agent: h(9), ok: h(10), warn: h(11), bad: h(12)}
}

// themes are the looks settings offers. auto picks light or dark colors from
// the terminal's background; terminal uses its own 16 colors, so heron follows
// whatever theme the terminal has.
var themes = map[string]palette{
	"auto": {
		fg: adaptive("#1b2026", "#d7dde4"), bright: adaptive("#0b0e12", "#eef2f6"), muted: adaptive("#5b6570", "#7d8894"),
		dim: adaptive("#8a939c", "#56606b"), faint: adaptive("#b4bcc4", "#3d4651"), line: adaptive("#dfe3e8", "#1f262f"),
		focus: adaptive("#3d4fd6", "#9aa8ff"), selBg: adaptive("#e6eaf5", "#1a2130"), keyBg: adaptive("#e3e7ec", "#232a33"),
		onFocus: adaptive("#ffffff", "#0e1116"), agent: adaptive("#1f8a7e", "#7fd3c8"),
		ok: adaptive("#1f7a3f", "#6cc98a"), warn: adaptive("#9a5d00", "#f0b45c"), bad: adaptive("#b3261e", "#f07a6a"),
	},
	"terminal": {
		fg: lipgloss.NoColor{}, bright: lipgloss.ANSIColor(15), muted: lipgloss.ANSIColor(7), dim: lipgloss.ANSIColor(8),
		faint: lipgloss.ANSIColor(8), line: lipgloss.ANSIColor(8), focus: lipgloss.ANSIColor(12), selBg: lipgloss.ANSIColor(0),
		keyBg: lipgloss.ANSIColor(0), onFocus: lipgloss.ANSIColor(0), agent: lipgloss.ANSIColor(6),
		ok: lipgloss.ANSIColor(2), warn: lipgloss.ANSIColor(3), bad: lipgloss.ANSIColor(1),
	},
	"catppuccin-latte": catppuccin("#4c4f69", "#5c5f77", "#8c8fa1", "#9ca0b0", "#acb0be", "#ccd0da", "#bcc0cc", "#eff1f5",
		"#7287fd", "#179299", "#40a02b", "#df8e1d", "#d20f39"),
	"catppuccin-frappe": catppuccin("#c6d0f5", "#b5bfe2", "#838ba7", "#737994", "#626880", "#414559", "#51576d", "#303446",
		"#babbf1", "#81c8be", "#a6d189", "#e5c890", "#e78284"),
	"catppuccin-macchiato": catppuccin("#cad3f5", "#b8c0e0", "#8087a2", "#6e738d", "#5b6078", "#363a4f", "#494d64", "#24273a",
		"#b7bdf8", "#8bd5ca", "#a6da95", "#eed49f", "#ed8796"),
	"catppuccin-mocha": catppuccin("#cdd6f4", "#bac2de", "#7f849c", "#6c7086", "#585b70", "#313244", "#45475a", "#1e1e2e",
		"#b4befe", "#94e2d5", "#a6e3a1", "#f9e2af", "#f38ba8"),
}

var currentTheme string

func init() { applyTheme("auto") }

// applyTheme switches every color and style to a theme; unknown names get auto.
func applyTheme(name string) {
	p, ok := themes[name]
	if !ok {
		name, p = "auto", themes["auto"]
	}
	currentTheme = name
	colorFg, colorBright, colorMuted, colorDim, colorFaint, colorLine = p.fg, p.bright, p.muted, p.dim, p.faint, p.line
	colorFocus, colorSelBg, colorKeyBg, colorOnFocus, colorAgent = p.focus, p.selBg, p.keyBg, p.onFocus, p.agent
	toneColors = map[pilot.Tone]lipgloss.TerminalColor{
		pilot.ToneOK: p.ok, pilot.ToneWarn: p.warn, pilot.ToneBad: p.bad, pilot.ToneInfo: p.focus, pilot.ToneIdle: p.muted,
	}
	groupColors = map[pilot.Group]lipgloss.TerminalColor{
		pilot.GroupYourMove:  p.warn,
		pilot.GroupAgents:    p.focus,
		pilot.GroupReady:     p.ok,
		pilot.GroupWaiting:   p.muted,
		pilot.GroupDrafts:    p.dim,
		pilot.GroupToReview:  p.warn,
		pilot.GroupBackToYou: p.focus,
		pilot.GroupReviewed:  p.dim,
	}
	fg = lipgloss.NewStyle().Foreground(colorFg)
	bright = lipgloss.NewStyle().Foreground(colorBright).Bold(true)
	muted = lipgloss.NewStyle().Foreground(colorMuted)
	dim = lipgloss.NewStyle().Foreground(colorDim)
	faint = lipgloss.NewStyle().Foreground(colorFaint)
	focus = lipgloss.NewStyle().Foreground(colorFocus)
}

func tone(t pilot.Tone) lipgloss.Style { return lipgloss.NewStyle().Foreground(toneColors[t]) }

// key renders a key cap; primary is the one action the selection suggests.
func key(k string, primary bool) string {
	if primary {
		return lipgloss.NewStyle().Foreground(colorOnFocus).Background(colorFocus).Render(" " + k + " ")
	}
	return lipgloss.NewStyle().Foreground(colorFg).Background(colorKeyBg).Render(" " + k + " ")
}

// fit truncates or pads s to exactly w display cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if gap := w - lipgloss.Width(s); gap > 0 {
		s += strings.Repeat(" ", gap)
	}
	return s
}

// fitRight right-aligns s in w cells.
func fitRight(s string, w int) string {
	s = ansi.Truncate(s, w, "…")
	if gap := w - lipgloss.Width(s); gap > 0 {
		s = strings.Repeat(" ", gap) + s
	}
	return s
}

// wrap breaks plain text to w cells, splitting words longer than a line, and keeps at most max lines.
func wrap(text string, w, max int) []string {
	lines := strings.Split(ansi.Wrap(text, w, "_-/"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	if max > 0 && len(lines) > max {
		lines = lines[:max]
		lines[max-1] = ansi.Truncate(lines[max-1]+" …", w, "…")
	}
	return lines
}

func spread(left, right string, w int) string {
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return fit(left, max(0, w-lipgloss.Width(right)-1)) + " " + right
	}
	return left + strings.Repeat(" ", gap) + right
}

func hline(w int) string {
	return lipgloss.NewStyle().Foreground(colorLine).Render(strings.Repeat("─", max(0, w)))
}

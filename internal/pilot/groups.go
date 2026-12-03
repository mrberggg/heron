package pilot

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Group is where an MR sits by what you do next. Agents is reserved for the agent runner.
type Group int

const (
	GroupYourMove Group = iota
	GroupAgents
	GroupReady
	GroupWaiting
	GroupDrafts
	GroupToReview
	GroupBackToYou
	GroupReviewed
	GroupFailed
	GroupRollingOut
	GroupLive
	GroupEarlier
	GroupParked
)

var GroupNames = map[Group]string{
	GroupYourMove:   "YOUR MOVE",
	GroupAgents:     "AGENTS",
	GroupReady:      "READY",
	GroupWaiting:    "WAITING",
	GroupDrafts:     "DRAFTS",
	GroupToReview:   "TO REVIEW",
	GroupBackToYou:  "BACK TO YOU",
	GroupReviewed:   "REVIEWED",
	GroupFailed:     "FAILED",
	GroupRollingOut: "ROLLING OUT",
	GroupLive:       "LIVE",
	GroupEarlier:    "EARLIER",
	GroupParked:     "PARKED",
}

func (m MR) Group() Group {
	if m.Review != nil {
		return m.reviewGroup()
	}
	if m.Merged != nil {
		return m.mergedGroup()
	}
	switch {
	case m.Draft:
		return GroupDrafts
	case m.Parked:
		return GroupParked
	case m.PipelineFailed() || m.NeedsRebase() || len(m.Threads) > 0 || m.ChecksFlagged() ||
		m.MergeStatus == "requested_changes" || m.MergeStatus == "blocked_status":
		return GroupYourMove
	case m.MergeStatus == "mergeable":
		return GroupReady
	}
	return GroupWaiting
}

func (m MR) broken() bool {
	return m.PipelineFailed() || m.NeedsRebase() || m.MergeStatus == "blocked_status"
}

// Glyph is the row's one-character state.
func (m MR) Glyph() (string, Tone) {
	if m.Review != nil {
		return m.reviewGlyph()
	}
	if m.Merged != nil {
		return m.mergedGlyph()
	}
	if m.Parked && !m.Draft {
		return "–", ToneIdle
	}
	switch m.Group() {
	case GroupDrafts:
		return "·", ToneIdle
	case GroupReady:
		return "✓", ToneOK
	case GroupWaiting:
		return "○", ToneIdle
	}
	if m.broken() {
		return "✗", ToneBad
	}
	return "◆", ToneWarn
}

// Reason is the single most important fact, short enough for a row.
func (m MR) Reason() (string, Tone) {
	if m.Review != nil {
		return m.reviewReason()
	}
	if m.Merged != nil {
		return m.mergedReason()
	}
	if m.Parked && !m.Draft {
		return m.parkedReason()
	}
	if m.Draft {
		return m.draftReason(), ToneIdle
	}
	switch {
	case m.PipelineFailed():
		return "ci failed", ToneBad
	case m.MergeStatus == "conflict" || m.HasConflicts:
		return "conflicts", ToneBad
	case m.MergeStatus == "need_rebase":
		return "needs rebase", ToneBad
	case len(m.Threads) > 0:
		bots, _, other := m.threadAuthors()
		if other == "" {
			score := ""
			if low, ok := m.LowestScore(); ok {
				score = " · " + low.String()
			}
			return strings.ToLower(joinNames(bots, " + ")) + score, ToneWarn
		}
		who := other
		if len(bots) > 0 {
			who += " + " + strings.ToLower(joinNames(bots, " + "))
		}
		return fmt.Sprintf("%s · %d thread%s", who, len(m.Threads), plural(len(m.Threads))), ToneWarn
	case m.ChecksFlagged():
		return m.Flagged()[0].Short(), ToneWarn
	case m.MergeStatus == "requested_changes":
		return "changes requested", ToneWarn
	case m.MergeStatus == "mergeable":
		return "m to merge", ToneOK
	case m.Pipeline != nil && (m.Pipeline.Status == "running" || m.Pipeline.Status == "pending" || m.Pipeline.Status == "created"):
		return "ci running", ToneIdle
	case m.Approvals != nil && !m.Approvals.Approved:
		text := fmt.Sprintf("needs %d", m.Approvals.Left)
		if m.MergeStatus == "security_policy_violations" {
			text += " · policy"
		}
		return text, ToneIdle
	}
	label, _ := m.MergeStatusLabel()
	return strings.ToLower(label), ToneIdle
}

// Summary is Reason as a sentence, for the detail pane.
func (m MR) Summary() (string, Tone) {
	if m.Review != nil {
		return m.reviewSummary()
	}
	if m.Merged != nil {
		return m.mergedSummary()
	}
	if m.Parked && !m.Draft {
		return m.parkedSummary()
	}
	switch {
	case m.Draft:
		return "Draft. Mark it ready when you want reviews.", ToneIdle
	case m.PipelineFailed():
		return "The pipeline failed.", ToneBad
	case m.MergeStatus == "conflict" || m.HasConflicts:
		return fmt.Sprintf("Conflicts with %s; it needs a rebase.", m.TargetBranch), ToneBad
	case m.MergeStatus == "need_rebase":
		return fmt.Sprintf("Behind %s; it needs a rebase.", m.TargetBranch), ToneBad
	case len(m.Threads) > 0:
		bots, n, other := m.threadAuthors()
		low, scored := m.LowestScore()
		switch {
		case other == "" && scored:
			return fmt.Sprintf("%s left %d thread%s; %s scored %s.", joinNames(bots, " and "), n, plural(n), low.Name, low), ToneWarn
		case other == "":
			return fmt.Sprintf("%s left %d open thread%s.", joinNames(bots, " and "), n, plural(n)), ToneWarn
		}
		return fmt.Sprintf("%d open thread%s, starting with %s.", len(m.Threads), plural(len(m.Threads)), other), ToneWarn
	case m.ChecksFlagged():
		return m.Flagged()[0].Sentence(), ToneWarn
	case m.MergeStatus == "requested_changes":
		return "A reviewer requested changes.", ToneWarn
	case m.MergeStatus == "mergeable":
		return fmt.Sprintf("Approved and green. Ready to merge into %s.", m.TargetBranch), ToneOK
	case m.Approvals != nil && !m.Approvals.Approved:
		return fmt.Sprintf("Waiting on %d more approval%s.", m.Approvals.Left, plural(m.Approvals.Left)), ToneIdle
	}
	label, _ := m.MergeStatusLabel()
	return label + ".", ToneIdle
}

var (
	conventionalPrefix = regexp.MustCompile(`^[a-z]+(\([^)]*\))?!?:\s*`)
	ticketPrefix       = regexp.MustCompile(`^[A-Z][A-Z0-9]+-\d+:?\s*`)
)

// ShortTitle drops the commit-type and ticket prefixes so rows lead with what changed.
func (m MR) ShortTitle() string {
	title := conventionalPrefix.ReplaceAllString(m.Title, "")
	title = ticketPrefix.ReplaceAllString(title, "")
	if title == "" {
		return m.Title
	}
	r, size := utf8.DecodeRuneInString(title)
	return string(unicode.ToUpper(r)) + title[size:]
}

// RepoName is the last segment of the project path.
func (m MR) RepoName() string {
	if i := strings.LastIndex(m.Project, "/"); i >= 0 {
		return m.Project[i+1:]
	}
	return m.Project
}

// draftReason is a draft's most useful state; drafts never ask for attention, so it's always muted.
func (m MR) draftReason() string {
	switch {
	case m.NeedsRebase():
		return "conflicts"
	case m.PipelineFailed():
		return "ci failed"
	case len(m.Threads) > 0:
		return fmt.Sprintf("%d open thread%s", len(m.Threads), plural(len(m.Threads)))
	case m.Pipeline != nil:
		label, _ := m.PipelineLabel()
		return "ci " + label
	}
	return "draft"
}

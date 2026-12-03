package pilot

import (
	"fmt"
	"strings"
	"time"
)

type Tone int

const (
	ToneBad Tone = iota
	ToneWarn
	ToneOK
	ToneInfo
	ToneIdle
)

// Attention ranks an MR by how much it needs you; lower sorts first.
func (m MR) Attention() Tone {
	switch {
	case m.Draft:
		return ToneIdle
	case m.PipelineFailed() || m.NeedsRebase() || m.MergeStatus == "blocked_status":
		return ToneBad
	case m.MergeStatus == "mergeable":
		return ToneOK
	case len(m.Threads) > 0 || m.NeedsApproval() || m.MergeStatus == "requested_changes":
		return ToneWarn
	case m.Pipeline != nil && (m.Pipeline.Status == "running" || m.Pipeline.Status == "pending" || m.Pipeline.Status == "created"):
		return ToneInfo
	}
	return ToneIdle
}

func (m MR) PipelineFailed() bool { return m.Pipeline != nil && m.Pipeline.Status == "failed" }
func (m MR) NeedsRebase() bool {
	return m.HasConflicts || m.MergeStatus == "need_rebase" || m.MergeStatus == "conflict"
}
func (m MR) NeedsApproval() bool { return m.Approvals != nil && !m.Approvals.Approved }
func (m MR) Mergeable() bool     { return !m.Draft && m.MergeStatus == "mergeable" && m.SHA != "" }

var mergeStatusLabels = map[string]struct {
	Label string
	Tone  Tone
}{
	"mergeable":                  {"Ready to merge", ToneOK},
	"not_approved":               {"Needs approval", ToneWarn},
	"draft_status":               {"Draft", ToneIdle},
	"ci_must_pass":               {"Pipeline must pass", ToneWarn},
	"ci_still_running":           {"Pipeline running", ToneInfo},
	"discussions_not_resolved":   {"Unresolved threads", ToneWarn},
	"need_rebase":                {"Needs rebase", ToneBad},
	"conflict":                   {"Conflicts", ToneBad},
	"requested_changes":          {"Changes requested", ToneWarn},
	"security_policy_violations": {"Policy check", ToneWarn},
	"jira_association_missing":   {"Jira link missing", ToneWarn},
	"blocked_status":             {"Blocked", ToneBad},
	"unchecked":                  {"Checking", ToneIdle},
	"checking":                   {"Checking", ToneIdle},
	"preparing":                  {"Checking", ToneIdle},
	"approvals_syncing":          {"Checking", ToneIdle},
}

func (m MR) MergeStatusLabel() (string, Tone) {
	if s, ok := mergeStatusLabels[m.MergeStatus]; ok {
		return s.Label, s.Tone
	}
	return strings.ReplaceAll(m.MergeStatus, "_", " "), ToneIdle
}

func (m MR) PipelineLabel() (string, Tone) {
	if m.Pipeline == nil {
		return "no pipeline", ToneIdle
	}
	switch m.Pipeline.Status {
	case "success":
		return "passed", ToneOK
	case "failed":
		return "failed", ToneBad
	case "running":
		return "running", ToneInfo
	case "pending", "created", "waiting_for_resource", "preparing":
		return "pending", ToneInfo
	}
	return m.Pipeline.Status, ToneIdle
}

func (m MR) ApprovalLabel() (string, Tone) {
	switch {
	case m.Approvals == nil:
		return "approvals unknown", ToneIdle
	case m.Approvals.Approved:
		return fmt.Sprintf("approved by %d", len(m.Approvals.By)), ToneOK
	case m.Approvals.Left == 1:
		return "needs 1 approval", ToneWarn
	}
	return fmt.Sprintf("needs %d approvals", m.Approvals.Left), ToneWarn
}

// Synced phrases a sync time for a status line: "just now", "5m ago", "never".
func Synced(t time.Time) string {
	switch ago := Ago(t); ago {
	case "never", "just now":
		return ago
	default:
		return ago + " ago"
	}
}

// Ago renders a short relative time such as "5m" or "3d".
func Ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

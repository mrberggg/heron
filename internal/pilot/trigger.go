package pilot

import (
	"fmt"
	"slices"
	"strings"
)

// Trigger fingerprints what an agent could act on right now. It changes when new
// feedback arrives, and is empty when there's nothing actionable. Each thread
// counts by its newest note from someone other than the user, so the user's own
// replies (including ones agents post as them) never retrigger it.
func (m MR) Trigger(me string) string {
	// Threads waiting on the reviewer join the key so their new notes count, but
	// on their own they're nothing to act on.
	if m.Draft || m.Partial || len(m.Threads) == 0 && !m.PipelineFailed() && !m.NeedsRebase() && !m.ChecksFlagged() {
		return ""
	}
	var parts []string
	for _, t := range slices.Concat(m.Threads, m.Waiting) {
		newest := 0
		for _, n := range t.Notes {
			if n.Author != me {
				newest = max(newest, n.ID)
			}
		}
		parts = append(parts, fmt.Sprintf("t:%s:%d", t.ID, newest))
	}
	slices.Sort(parts)
	if m.PipelineFailed() {
		parts = append(parts, fmt.Sprintf("ci:%d", m.Pipeline.ID))
	}
	if m.NeedsRebase() {
		parts = append(parts, "rebase:"+m.SHA)
	}
	for _, c := range m.Flagged() {
		parts = append(parts, fmt.Sprintf("check:%s:%d", c.Name, c.Total))
	}
	return strings.Join(parts, "|")
}

// OnlyBots reports whether every open thread is a review bot's, with nothing else to fix.
func (m MR) OnlyBots() bool {
	if len(m.Threads) == 0 || m.PipelineFailed() || m.NeedsRebase() || m.ChecksFlagged() {
		return false
	}
	return m.BotThreads() == len(m.Threads)
}

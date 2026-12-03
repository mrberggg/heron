package pilot

import (
	"fmt"
	"time"
)

// Activity is the last thing heron saw a person do on an MR: push a commit
// heron didn't push on its own, comment on a thread a person started, or
// approve.
type Activity struct {
	At        time.Time `json:"at"`
	SHA       string    `json:"sha"`
	Note      int       `json:"note"`
	Approvers int       `json:"approvers"`
}

// newestNote is the latest note on threads people started; bots comment on
// every push, so their threads don't count as anyone working on the MR.
func (m MR) newestNote() int {
	newest := 0
	for _, t := range append(append([]Thread{}, m.Threads...), m.Waiting...) {
		if t.Bot != "" {
			continue
		}
		for _, n := range t.Notes {
			newest = max(newest, n.ID)
		}
	}
	return newest
}

// TrackActivity updates what was last seen on each open MR. heronPushed holds
// the commits heron pushed without asking (automatic rebases), which don't
// count. An MR seen for the first time starts from firstSeen, falling back to
// its last update.
func TrackActivity(prev map[string]Activity, mrs []MR, heronPushed map[string]bool, firstSeen map[string]time.Time, now time.Time) map[string]Activity {
	next := make(map[string]Activity, len(mrs))
	for _, mr := range mrs {
		approvers := 0
		if mr.Approvals != nil {
			approvers = len(mr.Approvals.By)
		}
		seen, ok := prev[mr.Key]
		switch {
		case !ok:
			at, known := firstSeen[mr.Key]
			if !known {
				at = mr.UpdatedAt
			}
			seen = Activity{At: at, SHA: mr.SHA, Note: mr.newestNote(), Approvers: approvers}
		case mr.Partial:
		default:
			if mr.SHA != seen.SHA && !heronPushed[mr.SHA] || mr.newestNote() > seen.Note || approvers != seen.Approvers {
				seen.At = now
			}
			seen.SHA, seen.Note, seen.Approvers = mr.SHA, max(seen.Note, mr.newestNote()), approvers
		}
		next[mr.Key] = seen
	}
	return next
}

// MarkParked parks the MRs nobody has worked on for a while. after of 0 parks nothing.
func MarkParked(mrs []MR, activity map[string]Activity, after time.Duration, now time.Time) {
	for i := range mrs {
		a, ok := activity[mrs[i].Key]
		mrs[i].Parked = after > 0 && ok && !mrs[i].Draft && now.Sub(a.At) >= after
		mrs[i].Quiet = a.At
	}
}

// RebaseOnly reports an MR whose only problem is that it needs a rebase.
func (m MR) RebaseOnly() bool {
	return m.NeedsRebase() && len(m.Threads) == 0 && !m.PipelineFailed() && !m.ChecksFlagged()
}

func (m MR) parkedReason() (string, Tone) {
	active := m
	active.Parked = false
	reason, _ := active.Reason()
	return fmt.Sprintf("quiet %s · %s", Ago(m.Quiet), reason), ToneIdle
}

func (m MR) parkedSummary() (string, Tone) {
	active := m
	active.Parked = false
	summary, _ := active.Summary()
	return fmt.Sprintf("Parked: nobody has pushed, commented or approved in %s. heron rebases it at most once a day and starts no other agents; any of those brings it back. %s", Ago(m.Quiet), summary), ToneIdle
}

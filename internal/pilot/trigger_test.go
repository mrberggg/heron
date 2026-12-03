package pilot

import (
	"testing"

	"github.com/mrberggg/heron/internal/forge"
)

func TestTrigger(t *testing.T) {
	thread := func(notes ...NoteRef) MR { return MR{Threads: []Thread{{ID: "a", Notes: notes}}} }
	opened := thread(NoteRef{1, "lucas"})
	ownReply := thread(NoteRef{1, "lucas"}, NoteRef{2, "me"})
	reviewerReply := thread(NoteRef{1, "lucas"}, NoteRef{2, "me"}, NoteRef{3, "lucas"})

	if opened.Trigger("me") != ownReply.Trigger("me") {
		t.Error("the user's own reply changed the trigger")
	}
	if ownReply.Trigger("me") == reviewerReply.Trigger("me") {
		t.Error("a reviewer reply didn't change the trigger")
	}
	if got := (MR{Draft: true, Pipeline: &forge.Pipeline{Status: "failed"}}).Trigger("me"); got != "" {
		t.Errorf("draft trigger = %q, want empty", got)
	}
	if got := (MR{}).Trigger("me"); got != "" {
		t.Errorf("nothing actionable gave %q", got)
	}
}

func TestTriggerIgnoresThreadsWaitingOnTheReviewer(t *testing.T) {
	mr := MR{Waiting: []Thread{{ID: "a", Notes: []NoteRef{{ID: 1, Author: "dana"}}}}, Pipeline: &forge.Pipeline{ID: 5, Status: "success"}}
	if got := mr.Trigger("me"); got != "" {
		t.Fatalf("nothing to act on, trigger = %q", got)
	}
}

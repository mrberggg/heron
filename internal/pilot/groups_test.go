package pilot

import (
	"testing"

	"github.com/mrberggg/heron/internal/forge"
)

func TestGroupAndReason(t *testing.T) {
	cases := []struct {
		name   string
		mr     MR
		group  Group
		reason string
	}{
		{"failing pipeline beats everything", MR{MergeStatus: "mergeable", SHA: "x", Pipeline: &forge.Pipeline{Status: "failed"}}, GroupYourMove, "ci failed"},
		{"greptile-only threads show the score", MR{Threads: []Thread{{Author: "greptile", Bot: "Greptile"}}, Scores: []BotScore{{Name: "Greptile", Score: 4, Max: 5}}}, GroupYourMove, "greptile · 4/5"},
		{"human threads name the reviewer", MR{Threads: []Thread{{Author: "greptile", Bot: "Greptile"}, {Author: "aagno"}}}, GroupYourMove, "aagno + greptile · 2 threads"},
		{"mergeable is ready", MR{MergeStatus: "mergeable", SHA: "x"}, GroupReady, "m to merge"},
		{"missing approvals wait", MR{MergeStatus: "not_approved", Approvals: &ApprovalState{Left: 2}}, GroupWaiting, "needs 2"},
		{"drafts show their state but stay in drafts", MR{Draft: true, Pipeline: &forge.Pipeline{Status: "failed"}}, GroupDrafts, "ci failed"},
	}
	cases = append(cases, struct {
		name   string
		mr     MR
		group  Group
		reason string
	}{"two bots show the lower score", MR{Threads: []Thread{{Author: "greptile", Bot: "Greptile"}, {Author: "coderabbitai", Bot: "CodeRabbit"}},
		Scores: []BotScore{{Name: "Greptile", Score: 4, Max: 5}, {Name: "CodeRabbit", Score: 2, Max: 10}}}, GroupYourMove, "greptile + coderabbit · 2/10"})
	for _, c := range cases {
		reason, _ := c.mr.Reason()
		if got := c.mr.Group(); got != c.group || reason != c.reason {
			t.Errorf("%s: got (%s, %q), want (%s, %q)", c.name, GroupNames[got], reason, GroupNames[c.group], c.reason)
		}
	}
}

func TestShortTitle(t *testing.T) {
	for title, want := range map[string]string{
		"feat(ABC-5065): map churn_survey_select_reason nodes": "Map churn_survey_select_reason nodes",
		"ABC-5068: map installment_payment nodes":              "Map installment_payment nodes",
		"Fix the thing": "Fix the thing",
	} {
		if got := (MR{Title: title}).ShortTitle(); got != want {
			t.Errorf("ShortTitle(%q) = %q, want %q", title, got, want)
		}
	}
}

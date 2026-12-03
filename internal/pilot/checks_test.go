package pilot

import (
	"regexp"
	"testing"
	"time"
)

// routeBudget is a check on a pipeline comment reporting gzipped JS per route.
var routeBudget = Check{
	Name: "JS budget", Marker: "<!-- route-budget -->", Unit: "KB", Max: 10, Total: 15,
	Measure: regexp.MustCompile(`\(\+(\d+) KB`),
	Flag:    regexp.MustCompile("routes? (?:are|is) over|\\(new, over|^\\| `[^`]+` \\| \\d+ \\| \\d+ \\| [^✔|]*\\|$"),
}

const budgetHeader = "<!-- route-budget -->\n### Route JS budget\n\n| Layout | KB gz | Routes beneath | |\n| :----- | :---- | -------------: | :- |\n| `routes/app+/_layout` | 124 | 423 | ✔ |\n\n"

func TestCheckRead(t *testing.T) {
	cases := []struct {
		name                  string
		body                  string
		total, largest, lines int
		flagged               bool
	}{
		{
			name:  "one small bump is fine",
			body:  budgetHeader + "```diff\n-  routes/app+/retain/referrals/_index  184 → 187 KB  (+2 KB)\n```\n✔ Every route is within its budget.",
			total: 2, largest: 2, lines: 1,
		},
		{
			name: "many small bumps add up",
			body: budgetHeader + "```diff\n" +
				"-  routes/a  624 → 627 KB  (+3 KB)\n-  routes/b  624 → 627 KB  (+3 KB)\n-  routes/c  624 → 627 KB  (+3 KB)\n" +
				"-  routes/d  624 → 627 KB  (+3 KB)\n-  routes/e  624 → 627 KB  (+3 KB)\n+  routes/f  78 → 76 KB  (-2 KB)\n```",
			total: 15, largest: 3, lines: 5, flagged: true,
		},
		{
			name:  "one large route",
			body:  budgetHeader + "```diff\n-  routes/app+/flows  53 → 159 KB  (+106 KB)\n```",
			total: 106, largest: 106, lines: 1, flagged: true,
		},
		{
			name:    "new route over budget",
			body:    budgetHeader + "```diff\n-  routes/app_+/retain/non-retryable/index  643 KB  (new, over 400 KB)\n```\n⚠️ 1 of 506 routes are over their budget app-wide.",
			flagged: true,
		},
		{
			name:    "a layout over its budget",
			body:    "<!-- route-budget -->\n| `routes/app+/_layout` | 524 | 423 | ✘ 400 |\n",
			flagged: true,
		},
		{
			name: "no movement",
			body: budgetHeader + "No route moved more than 1 KB against `master`.\n\n✔ Every route is within its budget.",
		},
	}
	for _, c := range cases {
		r := routeBudget.read(c.body, time.Now())
		if r == nil {
			t.Fatalf("%s: not read", c.name)
		}
		if r.Total != c.total || r.Largest != c.largest || len(r.Lines) != c.lines || r.Flagged != c.flagged {
			t.Errorf("%s: got total=%d largest=%d lines=%d flagged=%v (%q)", c.name, r.Total, r.Largest, len(r.Lines), r.Flagged, r.FlagLine)
		}
	}
	if routeBudget.read("just a comment", time.Now()) != nil {
		t.Error("read a note without the marker")
	}
	if got := routeBudget.read(budgetHeader+"-  routes/a  1 → 4 KB  (+3 KB)\n", time.Now()).Lines[0].Text; got != "routes/a  1 → 4 KB  (+3 KB)" {
		t.Errorf("line text = %q", got)
	}
}

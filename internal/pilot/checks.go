package pilot

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

// Check reads a comment a pipeline posts and keeps updating on each MR, and
// decides when it counts as something to fix.
type Check struct {
	Name string
	// Marker is text only that comment contains.
	Marker string
	// Measure pulls one number from each line it matches, from its first group.
	Measure *regexp.Regexp
	Unit    string
	// Max flags one line's number reaching it; Total flags their sum reaching it. 0 turns either off.
	Max, Total int
	// Flag flags the MR whenever a line matches it.
	Flag *regexp.Regexp
	// Fix tells an agent what to do about a flagged check.
	Fix string
}

type CheckLine struct {
	Text  string `json:"text"`
	Value int    `json:"value"`
}

// CheckResult is a check's reading of the latest comment it found.
type CheckResult struct {
	Name    string      `json:"name"`
	Unit    string      `json:"unit,omitempty"`
	At      time.Time   `json:"at"`
	Lines   []CheckLine `json:"lines,omitempty"`
	Total   int         `json:"total"`
	Largest int         `json:"largest"`
	// FlagLine is the first line Flag matched.
	FlagLine string `json:"flagLine,omitempty"`
	Flagged  bool   `json:"flagged"`
	Fix      string `json:"fix,omitempty"`
}

// read applies the check to one comment, or returns nil when it isn't the check's.
func (c Check) read(body string, at time.Time) *CheckResult {
	if c.Marker == "" || !strings.Contains(body, c.Marker) {
		return nil
	}
	r := &CheckResult{Name: c.Name, Unit: c.Unit, At: at, Fix: c.Fix}
	for _, line := range strings.Split(body, "\n") {
		if c.Flag != nil && r.FlagLine == "" && c.Flag.MatchString(line) {
			r.FlagLine = strings.TrimSpace(line)
		}
		if c.Measure == nil {
			continue
		}
		m := c.Measure.FindStringSubmatch(line)
		if len(m) < 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			continue
		}
		r.Lines = append(r.Lines, CheckLine{Text: strings.TrimSpace(strings.TrimLeft(line, "+- ")), Value: n})
		r.Total += n
		r.Largest = max(r.Largest, n)
	}
	r.Flagged = r.FlagLine != "" || c.Max > 0 && r.Largest >= c.Max || c.Total > 0 && r.Total >= c.Total
	return r
}

// Short is the row reason, e.g. "JS budget +98 KB · 33".
func (r CheckResult) Short() string {
	switch {
	case r.Total == 0 && r.Flagged:
		return r.Name + " flagged"
	case r.Total == 0:
		return r.Name + " fine"
	}
	return fmt.Sprintf("%s +%d%s · %d", r.Name, r.Total, r.unit(), len(r.Lines))
}

// Sentence is the detail-pane version of Short.
func (r CheckResult) Sentence() string {
	text := r.Name + ": nothing to fix."
	if r.Flagged {
		text = r.Name + " flagged this MR."
	}
	if r.Total > 0 {
		text = fmt.Sprintf("%s: +%d%s over %d line%s, the largest +%d%s.", r.Name, r.Total, r.unit(), len(r.Lines), plural(len(r.Lines)), r.Largest, r.unit())
	}
	if r.FlagLine != "" {
		text += " " + r.FlagLine
	}
	return text
}

func (r CheckResult) unit() string {
	if r.Unit == "" {
		return ""
	}
	return " " + r.Unit
}

// readChecks finds each check's newest comment across an MR's discussions.
func readChecks(discussions []forge.Discussion, checks []Check) []CheckResult {
	var out []CheckResult
	for _, c := range checks {
		var latest *CheckResult
		for _, d := range discussions {
			for _, n := range d.Notes {
				if latest != nil && !n.UpdatedAt.After(latest.At) {
					continue
				}
				if r := c.read(n.Body, n.UpdatedAt); r != nil {
					latest = r
				}
			}
		}
		if latest != nil {
			out = append(out, *latest)
		}
	}
	return out
}

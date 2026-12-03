package pilot

import (
	"fmt"
	"slices"
	"strings"
)

// MarkStacks flags MRs in a stack: those targeting a branch other than their
// project's base (isBase says which branches are), and those other open MRs
// build on, since rewriting either breaks the MRs above. It also names the
// stack each belongs to: the
// branch at its bottom, found by following targets down through the other
// open MRs. Only stacks of two or more get a name; a lone stacked MR stays
// an ordinary card.
func MarkStacks(mrs []MR, isBase func(project, branch string) bool) {
	bySource := map[string]int{}
	for i, mr := range mrs {
		bySource[mr.Project+"\x00"+mr.SourceBranch] = i
	}
	parent := func(i int) (int, bool) {
		p, ok := bySource[mrs[i].Project+"\x00"+mrs[i].TargetBranch]
		return p, ok && p != i
	}
	hasChild := map[int]bool{}
	for i := range mrs {
		if p, ok := parent(i); ok {
			hasChild[p] = true
		}
	}
	names := make([]string, len(mrs))
	size := map[string]int{}
	for i := range mrs {
		mrs[i].Stacked = hasChild[i] || !isBase(mrs[i].Project, mrs[i].TargetBranch)
		root, seen := i, map[int]bool{i: true}
		for {
			p, ok := parent(root)
			if !ok || seen[p] {
				break
			}
			seen[p], root = true, p
		}
		bottom := mrs[root].TargetBranch
		if isBase(mrs[root].Project, bottom) {
			bottom = mrs[root].SourceBranch
		}
		names[i] = mrs[i].Project + "\x00" + bottom
		size[names[i]]++
	}
	for i := range mrs {
		mrs[i].Stack = ""
		if size[names[i]] > 1 {
			_, branch, _ := strings.Cut(names[i], "\x00")
			mrs[i].Stack = branch
		}
	}
}

// StackKey identifies the stack an MR belongs to.
func StackKey(m MR) string { return "stack:" + m.Project + ":" + m.Stack }

// StackNode is one MR of a stack in tree order: Depth counts the MRs it
// builds on, and Last marks the last child of its parent; Open lists, per
// ancestor level, whether that ancestor has more children below.
type StackNode struct {
	MR    MR
	Depth int
	Last  bool
	Open  []bool
}

// StackTree orders a stack's MRs parent first, children by IID.
func StackTree(members []MR) []StackNode {
	bySource := map[string]bool{}
	for _, m := range members {
		bySource[m.SourceBranch] = true
	}
	children := map[string][]MR{}
	var roots []MR
	for _, m := range members {
		if bySource[m.TargetBranch] && m.TargetBranch != m.SourceBranch {
			children[m.TargetBranch] = append(children[m.TargetBranch], m)
		} else {
			roots = append(roots, m)
		}
	}
	byIID := func(a, b MR) int { return a.IID - b.IID }
	slices.SortFunc(roots, byIID)
	var out []StackNode
	seen := map[string]bool{}
	var walk func(m MR, depth int, last bool, open []bool)
	walk = func(m MR, depth int, last bool, open []bool) {
		if seen[m.Key] {
			return
		}
		seen[m.Key] = true
		out = append(out, StackNode{MR: m, Depth: depth, Last: last, Open: slices.Clone(open)})
		kids := children[m.SourceBranch]
		slices.SortFunc(kids, byIID)
		for i, k := range kids {
			walk(k, depth+1, i == len(kids)-1, append(slices.Clone(open), !last && depth > 0))
		}
	}
	for i, r := range roots {
		walk(r, 0, i == len(roots)-1, nil)
	}
	return out
}

// StackSummary counts a stack's MRs by where they stand, e.g. "8 MRs · 1 your move · 7 waiting".
func StackSummary(members []MR) string {
	counts := map[Group]int{}
	for _, m := range members {
		counts[m.Group()]++
	}
	parts := []string{fmt.Sprintf("%d MRs", len(members))}
	for _, g := range []Group{GroupYourMove, GroupReady, GroupWaiting, GroupParked, GroupDrafts} {
		if n := counts[g]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, strings.ToLower(GroupNames[g])))
		}
	}
	return strings.Join(parts, " · ")
}

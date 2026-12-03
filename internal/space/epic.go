package space

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/sweep"
)

// buildingWindow is how recently a part's files changed for it to count as
// being built: heron can't see inside the epic's subagents, only their edits.
const buildingWindow = 5 * time.Minute

// quietAfter parks an epic whose conversation went quiet with nothing to send.
const quietAfter = 24 * time.Hour

// Part is one MR's worth of an epic: a branch starting with the epic's key,
// found in a worktree, an open MR or a merged one. heron finds parts; the
// epic's Claude session makes them.
type Part struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// On is the part branch this one builds on, empty when it builds on the repo's base.
	On        string    `json:"on,omitempty"`
	Worktree  string    `json:"worktree,omitempty"`
	Commits   int       `json:"commits"`
	Dirty     int       `json:"dirty"`
	ChangedAt time.Time `json:"changedAt"`
	// BaseChanged says On has commits this part doesn't have yet.
	BaseChanged bool   `json:"baseChanged,omitempty"`
	MRKey       string `json:"mrKey,omitempty"`
	MRIID       int    `json:"mrIid,omitempty"`
	MRURL       string `json:"mrUrl,omitempty"`
	MRTitle     string `json:"mrTitle,omitempty"`
	ProjectID   int    `json:"projectId,omitempty"`
	Draft       bool   `json:"draft,omitempty"`
	Merged      bool   `json:"merged,omitempty"`
}

// Sent reports whether the part is on the Board: an MR that isn't a draft.
func (p Part) Sent() bool { return p.MRKey != "" && !p.Draft && !p.Merged }

// Building reports whether the part's worktree changed in the last few minutes.
func (p Part) Building() bool { return p.Worktree != "" && time.Since(p.ChangedAt) < buildingWindow }

func (p Part) waiting() bool { return !p.Sent() && !p.Merged }

// Slug is the branch without the epic's key: what a part is called until it has an MR.
func (p Part) Slug(key string) string { return trimKey(p.Branch, key) }

func trimKey(branch, key string) string {
	if hasKey(branch, key) {
		return branch[len(key)+1:]
	}
	return branch
}

// hasKey reports whether a branch belongs to the epic: it starts with the key and a dash.
func hasKey(branch, key string) bool {
	return key != "" && len(branch) > len(key)+1 && strings.EqualFold(branch[:len(key)+1], key+"-")
}

var epicKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(-[A-Za-z0-9]+)*$`)

// IsEpic reports whether the space is an epic: one conversation, many MRs.
func (s Space) IsEpic() bool { return s.Epic != "" }

func (s Space) waitingParts() []Part {
	var out []Part
	for _, p := range s.Parts {
		if p.waiting() {
			out = append(out, p)
		}
	}
	return out
}

func (s Space) epicColumn() Column {
	waiting := s.waitingParts()
	switch {
	case len(s.Parts) > 0 && len(waiting) == 0:
		return ColumnShipped
	case slices.ContainsFunc(waiting, func(p Part) bool { return p.BaseChanged }):
		return ColumnNeedsYou
	case slices.ContainsFunc(waiting, Part.Building) || time.Since(s.SessionAt) < buildingWindow:
		return ColumnWorking
	case slices.ContainsFunc(waiting, func(p Part) bool { return p.Commits > 0 }):
		return ColumnReady
	case time.Since(s.lastActive()) > quietAfter:
		return ColumnParked
	}
	return ColumnNeedsYou
}

func (s Space) lastActive() time.Time {
	at := s.CreatedAt
	for _, t := range append([]time.Time{s.SessionAt}, partTimes(s.Parts)...) {
		if t.After(at) {
			at = t
		}
	}
	return at
}

func (s Space) epicReason() string {
	waiting := s.waitingParts()
	newest := func(keep func(Part) bool) (Part, bool) {
		var best Part
		found := false
		for _, p := range waiting {
			if keep(p) && (!found || p.ChangedAt.After(best.ChangedAt)) {
				best, found = p, true
			}
		}
		return best, found
	}
	ready := 0
	for _, p := range waiting {
		if p.Commits > 0 && !p.Building() {
			ready++
		}
	}
	switch col := s.epicColumn(); {
	case s.Error != "":
		return s.Error
	case col == ColumnShipped:
		return "every part is on the Board"
	case col == ColumnNeedsYou && len(s.Parts) > 0:
		p, _ := newest(func(p Part) bool { return p.BaseChanged })
		return p.Slug(s.Epic) + " needs " + trimKey(p.On, s.Epic) + " merged in"
	case col == ColumnWorking:
		if p, ok := newest(Part.Building); ok {
			return "building " + p.Slug(s.Epic)
		}
		return "talking it through"
	case col == ColumnReady:
		return fmt.Sprintf("%d part%s ready to send", ready, plural(ready))
	case col == ColumnParked:
		return "quiet for a day · enter to pick it up"
	}
	return "no parts yet · enter to talk it through"
}

// Summary counts an epic's parts, e.g. "5 parts · 2 on Board · 1 building".
func (s Space) Summary() string {
	if len(s.Parts) == 0 {
		return "no parts yet"
	}
	var board, merged, building, ready int
	for _, p := range s.Parts {
		switch {
		case p.Merged:
			merged++
		case p.Sent():
			board++
		case p.Building():
			building++
		case p.Commits > 0:
			ready++
		}
	}
	parts := []string{fmt.Sprintf("%d part%s", len(s.Parts), plural(len(s.Parts)))}
	for _, c := range []struct {
		n    int
		what string
	}{{merged, "merged"}, {board, "on Board"}, {building, "building"}, {ready, "to send"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	return strings.Join(parts, " · ")
}

// Part finds one of an epic's parts.
func (s Space) Part(repo, branch string) (Part, bool) {
	i := slices.IndexFunc(s.Parts, func(p Part) bool { return p.Repo == repo && p.Branch == branch })
	if i < 0 {
		return Part{}, false
	}
	return s.Parts[i], true
}

// Repos are the repos an epic's parts are in, the main one first.
func (s Space) Repos() []string {
	out := []string{s.Repo}
	for _, p := range s.Parts {
		if !slices.Contains(out, p.Repo) {
			out = append(out, p.Repo)
		}
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// PartNode is a part placed in its epic's tree.
type PartNode struct {
	Part  Part
	Depth int
	Last  bool
	// Open marks the ancestor levels whose line continues below this row.
	Open []bool
}

// PartTree orders one repo's parts parent first, siblings by branch.
func PartTree(parts []Part) []PartNode {
	branches := map[string]bool{}
	for _, p := range parts {
		branches[p.Branch] = true
	}
	children := map[string][]Part{}
	var roots []Part
	for _, p := range parts {
		if branches[p.On] && p.On != p.Branch {
			children[p.On] = append(children[p.On], p)
		} else {
			roots = append(roots, p)
		}
	}
	byBranch := func(a, b Part) int { return strings.Compare(a.Branch, b.Branch) }
	slices.SortFunc(roots, byBranch)
	var out []PartNode
	seen := map[string]bool{}
	var walk func(p Part, depth int, last bool, open []bool)
	walk = func(p Part, depth int, last bool, open []bool) {
		if seen[p.Branch] {
			return
		}
		seen[p.Branch] = true
		out = append(out, PartNode{Part: p, Depth: depth, Last: last, Open: slices.Clone(open)})
		kids := children[p.Branch]
		slices.SortFunc(kids, byBranch)
		for i, k := range kids {
			walk(k, depth+1, i == len(kids)-1, append(slices.Clone(open), !last && depth > 0))
		}
	}
	for i, r := range roots {
		walk(r, 0, i == len(roots)-1, nil)
	}
	return out
}

// Rows are an epic's parts in the order the Dev tab shows them: grouped by
// repo, the main one first, each repo as a tree.
func (s Space) Rows() []PartNode {
	var out []PartNode
	for _, repo := range s.Repos() {
		var parts []Part
		for _, p := range s.Parts {
			if p.Repo == repo {
				parts = append(parts, p)
			}
		}
		out = append(out, PartTree(parts)...)
	}
	return out
}

// PartMR is an MR whose branch may belong to an epic.
type PartMR struct {
	Project, Branch, Target, Key, URL, Title string
	ProjectID, IID                           int
	Draft, Merged                            bool
}

// discoverParts finds an epic's parts in the configured repos' worktrees and
// in the user's MRs. Branch names are the source of truth, so a part made by
// any Claude session, or before heron knew about the epic, shows up.
func discoverParts(ctx context.Context, cfg config.Config, key, home string, mrs []PartMR) []Part {
	trees, _ := sweep.Local(ctx, cfg, sweep.Owners{})
	found := map[[2]string]*Part{}
	var order [][2]string
	add := func(repo, branch string) *Part {
		id := [2]string{repo, branch}
		if p, ok := found[id]; ok {
			return p
		}
		found[id] = &Part{Repo: repo, Branch: branch}
		order = append(order, id)
		return found[id]
	}
	for _, w := range trees {
		// heron's own worktrees check MR branches out under a prefix; the part
		// is the user's worktree on the branch itself.
		if w.Missing || w.Path == home || w.Branch != w.Remote || !hasKey(w.Remote, key) {
			continue
		}
		p := add(w.Repo, w.Remote)
		p.Worktree, p.ChangedAt = w.Path, w.LastCommit
	}
	for _, mr := range mrs {
		if _, ok := cfg.Repos[mr.Project]; !ok || !hasKey(mr.Branch, key) {
			continue
		}
		p := add(mr.Project, mr.Branch)
		if mr.Merged && p.MRKey != "" && !p.Merged {
			continue
		}
		p.MRKey, p.MRIID, p.MRURL, p.MRTitle, p.ProjectID = mr.Key, mr.IID, mr.URL, mr.Title, mr.ProjectID
		p.Draft, p.Merged = mr.Draft, mr.Merged
		if !mr.Merged {
			p.On = mr.Target
		}
	}
	parts := make([]Part, 0, len(order))
	for _, id := range order {
		parts = append(parts, *found[id])
	}
	for i := range parts {
		readPart(ctx, cfg, &parts[i], parts)
	}
	return parts
}

// readPart works out what a part builds on and where it stands in git.
func readPart(ctx context.Context, cfg config.Config, p *Part, all []Part) {
	repo := config.Expand(cfg.Repos[p.Repo].Path)
	base := "origin/" + cfg.Repos[p.Repo].BaseBranch()
	isPart := func(branch string) bool {
		return slices.ContainsFunc(all, func(o Part) bool { return o.Repo == p.Repo && o.Branch == branch && !o.Merged })
	}
	if p.On != "" && !isPart(p.On) {
		p.On = ""
	}
	if p.Merged || !localBranch(ctx, repo, p.Branch) {
		return
	}
	if p.MRKey == "" {
		p.On = nearestPart(ctx, repo, base, p.Branch, all, p.Repo)
	}
	onRef := base
	if p.On != "" {
		onRef = p.On
		if !localBranch(ctx, repo, p.On) {
			onRef = "origin/" + p.On
		}
	}
	p.Commits = revCount(ctx, repo, onRef+".."+p.Branch)
	p.BaseChanged = p.On != "" && revCount(ctx, repo, p.Branch+".."+onRef) > 0
	if p.Worktree == "" {
		return
	}
	status, _ := git(ctx, p.Worktree, "status", "--porcelain")
	for _, line := range strings.Split(strings.TrimRight(status, "\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		p.Dirty++
		path := strings.TrimSpace(line[3:])
		if _, after, ok := strings.Cut(path, " -> "); ok {
			path = after
		}
		if info, err := os.Stat(filepath.Join(p.Worktree, path)); err == nil && info.ModTime().After(p.ChangedAt) {
			p.ChangedAt = info.ModTime()
		}
	}
}

// nearestPart is the part a branch was cut from. Git's reflog says so
// ("Created from X"), and that still holds after X gets new commits. Without
// it: the part in the branch's history furthest ahead of the base. A part with
// no commits of its own doesn't count, since every branch off the base has it.
func nearestPart(ctx context.Context, repo, base, branch string, all []Part, project string) string {
	if from := createdFrom(ctx, repo, branch); from != "" && from != "HEAD" {
		if slices.ContainsFunc(all, func(o Part) bool { return o.Repo == project && o.Branch == from && from != branch && !o.Merged }) {
			return from
		}
		return ""
	}
	best, bestAhead := "", 0
	for _, o := range all {
		if o.Repo != project || o.Branch == branch || o.Merged || !localBranch(ctx, repo, o.Branch) {
			continue
		}
		if _, err := git(ctx, repo, "merge-base", "--is-ancestor", o.Branch, branch); err != nil {
			continue
		}
		if ahead := revCount(ctx, repo, base+".."+o.Branch); ahead > bestAhead {
			best, bestAhead = o.Branch, ahead
		}
	}
	return best
}

// createdFrom is the branch or ref the reflog says a branch started at, or "".
func createdFrom(ctx context.Context, repo, branch string) string {
	out, err := git(ctx, repo, "reflog", "show", "--format=%gs", "refs/heads/"+branch)
	if err != nil || strings.TrimSpace(out) == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	from, ok := strings.CutPrefix(lines[len(lines)-1], "branch: Created from ")
	if !ok {
		return ""
	}
	return strings.TrimPrefix(strings.TrimPrefix(from, "refs/heads/"), "origin/")
}

func localBranch(ctx context.Context, repo, branch string) bool {
	_, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func revCount(ctx context.Context, repo, spec string) int {
	out, err := git(ctx, repo, "rev-list", "--count", spec)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

var (
	newBranchFlag = regexp.MustCompile(`(?:^|\s)-[bBcC]\s+([^\s;&|)]+)`)
	gitDirFlag    = regexp.MustCompile(`\bgit\s+-C\s+\S+`)
)

// NewBranches lists the branches a shell command would create with git
// checkout -b, switch -c or worktree add -b, which is how a Claude session
// starts a part.
func NewBranches(command string) []string {
	var out []string
	for _, segment := range regexp.MustCompile(`&&|\|\||;|\n`).Split(command, -1) {
		segment = gitDirFlag.ReplaceAllString(segment, "git")
		if !strings.Contains(segment, "git") || !regexp.MustCompile(`\b(checkout|switch|worktree\s+add)\b`).MatchString(segment) {
			continue
		}
		for _, m := range newBranchFlag.FindAllStringSubmatch(segment, -1) {
			out = append(out, strings.Trim(m[1], `'"`))
		}
	}
	return out
}

// GuardBranches is the epic's branch rule: every new branch starts with its
// key. It returns why a command breaks the rule, or "" when it doesn't.
func GuardBranches(command, key string) string {
	for _, branch := range NewBranches(command) {
		if !hasKey(branch, key) {
			return fmt.Sprintf("heron finds this epic's parts by branch name, so every new branch must start with %q, like %s-%s. Use that name instead of %q.",
				key+"-", key, slugify(branch), branch)
		}
	}
	return ""
}

func slugify(branch string) string {
	slug := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(filepath.Base(branch)), "-"), "-")
	if slug == "" {
		return "short-name"
	}
	return slug
}

// Launch is how heron opens the epic's Claude session: told the branch rule
// and what's already in review, with a hook that turns away other branch names.
func Launch(s Space, cfg config.Config, heron string, resume bool) coder.InteractiveOptions {
	var dirs []string
	clones := map[string]string{}
	for project, repo := range cfg.Repos {
		path := config.Expand(repo.Path)
		clones[project] = path
		if project != s.Repo {
			dirs = append(dirs, path)
		}
	}
	slices.Sort(dirs)
	dirs = append(dirs, worktreesDir())

	var b strings.Builder
	fmt.Fprintf(&b, "You are working on the epic %s", s.Epic)
	if s.Title != "" && s.Title != s.Epic {
		fmt.Fprintf(&b, " (%s)", s.Title)
	}
	fmt.Fprintf(&b, " from heron, which tracks it as one conversation that produces several MRs (parts). This directory is the epic's home: a detached checkout of %s for reading and planning, never committed to.\n\n", s.Repo)
	fmt.Fprintf(&b, "Each part is its own git worktree on a branch named %s-<short-slug>; when a part has its own ticket, put it after the key, like %s-ABC-123-slug. heron finds parts by that prefix, so never use another name. Make a part with:\n", s.Epic, s.Epic)
	fmt.Fprintf(&b, "  git -C <clone> worktree add -b %s-<slug> %s/<repo>/%s-<slug> <base>\n", s.Epic, worktreesDir(), s.Epic)
	b.WriteString("where <base> is origin/<the repo's base branch> for an independent part, or the branch of the part it builds on.\n\nClones:\n")
	for _, project := range slices.Sorted(maps.Keys(clones)) {
		fmt.Fprintf(&b, "  %s: %s (base %s)\n", project, clones[project], cfg.Repos[project].BaseBranch())
	}
	b.WriteString("\nWhen a part is done, commit it and tell the user it's ready: they send it to review from heron, which runs the checks, pushes and opens the MR. Update a stacked part by merging the part below into it, never by rebasing or force-pushing.\n")
	var review []string
	for _, p := range s.Parts {
		if p.Sent() {
			review = append(review, fmt.Sprintf("%s (!%d)", p.Branch, p.MRIID))
		}
	}
	if len(review) > 0 {
		fmt.Fprintf(&b, "\nIn review on GitLab now, so ask the user before changing them: %s.\n", strings.Join(review, ", "))
	}

	settings := fmt.Sprintf(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":%s}]}]}}`,
		strconv.Quote(shellQuote(heron)+" hook branch --prefix "+shellQuote(s.Epic)))
	return coder.InteractiveOptions{Session: s.WorkSession, New: !resume, SystemPrompt: b.String(), Settings: settings, AddDirs: dirs}
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func partTimes(parts []Part) []time.Time {
	out := make([]time.Time, len(parts))
	for i, p := range parts {
		out[i] = p.ChangedAt
	}
	return out
}

// InEpic reports whether a branch is one of the epic's parts.
func InEpic(branch, key string) bool { return hasKey(branch, key) }

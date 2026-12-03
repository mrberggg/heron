// Package agent runs headless Claude Code agents on merge requests, each in its
// own worktree, and holds their work until the user approves a push.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
)

type Status string

const (
	StatusWorking   Status = "working"
	StatusNeedsYou  Status = "needs_you"
	StatusPushing   Status = "pushing"
	StatusPushed    Status = "pushed"
	StatusDiscarded Status = "discarded"
	StatusFailed    Status = "failed"
	StatusStopped   Status = "stopped"
	// StatusUndone is an automatic push rolled back by the user.
	StatusUndone Status = "undone"
)

// Active runs hold the MR in the Agents group.
func (s Status) Active() bool { return s == StatusWorking || s == StatusNeedsYou || s == StatusPushing }

const (
	maxLogLines  = 300
	maxRunning   = 3
	traceLines   = 120
	bigDiffLines = 300
)

// agents may edit and commit; anything that publishes stays with heron.
var deniedTools = []string{"Bash(git push*)", "Bash(git reset --hard*)", "Bash(git rebase --abort*)", "Bash(glab*)", "Bash(gh *)", "Bash(curl*)"}

type LogLine struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

type ThreadReply struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Reply  string `json:"reply"`
}

type Check struct {
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
}

type Report struct {
	Summary     string        `json:"summary"`
	Risk        string        `json:"risk"`
	RiskReasons []string      `json:"riskReasons"`
	Threads     []ThreadReply `json:"threads"`
	Checks      []Check       `json:"checks"`
}

type Run struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	ProjectID int    `json:"projectId"`
	IID       int    `json:"iid"`
	Ref       string `json:"ref"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	Branch    string `json:"branch"`
	Profile   string `json:"profile"`
	Worktree  string `json:"worktree"`
	BaseSHA   string `json:"baseSha"`
	// Rebase runs replay the branch onto Target; OldBase and NewBase are the
	// fork points before and after, so the diff view can compare each commit.
	Rebase bool `json:"rebase,omitempty"`
	// MergeParent runs update a stacked MR by merging its target in instead:
	// rewriting it would break the MRs stacked on top. NewBase is the target
	// it merged.
	MergeParent bool      `json:"mergeParent,omitempty"`
	Target      string    `json:"target"`
	OldBase     string    `json:"oldBase,omitempty"`
	NewBase     string    `json:"newBase,omitempty"`
	Conflicts   []string  `json:"conflicts,omitempty"`
	Status      Status    `json:"status"`
	StartedAt   time.Time `json:"startedAt"`
	FinishedAt  time.Time `json:"finishedAt,omitzero"`
	Log         []LogLine `json:"log"`
	Report      *Report   `json:"report,omitempty"`
	Commits     int       `json:"commits"`
	DiffStat    string    `json:"diffStat,omitempty"`
	DiffLines   int       `json:"diffLines"`
	// HighRisk merges the agent's own call with heron's checks on the diff.
	HighRisk    bool     `json:"highRisk"`
	RiskReasons []string `json:"riskReasons,omitempty"`
	// ReReview asks the review bots again after the push: the run worked on their feedback.
	ReReview      bool    `json:"reReview"`
	SessionID     string  `json:"sessionId,omitempty"`
	CostUSD       float64 `json:"costUsd"`
	Error         string  `json:"error,omitempty"`
	PushedReplies int     `json:"pushedReplies,omitempty"`
	// Auto runs were started by new feedback rather than a key press; Reason says which.
	Auto   bool   `json:"auto,omitempty"`
	Reason string `json:"reason,omitempty"`
	// AutoPushed rebases went out without asking; AutoVerdict says why they
	// could, or why this one had to ask. PushedSHA is what went out, for undo.
	AutoPushed  bool   `json:"autoPushed,omitempty"`
	AutoVerdict string `json:"autoVerdict,omitempty"`
	PushedSHA   string `json:"pushedSha,omitempty"`
}

// Undoable reports whether an automatic push can still be rolled back.
func (r Run) Undoable() bool {
	return r.AutoPushed && r.Status == StatusPushed && r.PushedSHA != "" && time.Since(r.FinishedAt) < UndoWindow
}

// ErrBusy means every agent slot is taken; try again once one finishes.
var ErrBusy = errors.New("agents are busy")

type Manager struct {
	ctx      context.Context
	client   forge.Forge
	coder    coder.Coder
	bots     func() []config.ReviewBot
	onChange func(Run)
	mu       sync.Mutex
	runs     map[string]*Run
	procs    map[string]*exec.Cmd
}

func runsDir() string      { return filepath.Join(config.DataDir(), "runs") }
func worktreesDir() string { return filepath.Join(config.DataDir(), "worktrees") }

// NewManager loads earlier runs. A run that was working when heron last exited is marked failed.
func NewManager(ctx context.Context, client forge.Forge, cd coder.Coder, bots func() []config.ReviewBot, onChange func(Run)) *Manager {
	m := &Manager{ctx: ctx, client: client, coder: cd, bots: bots, onChange: onChange, runs: map[string]*Run{}, procs: map[string]*exec.Cmd{}}
	entries, _ := os.ReadDir(runsDir())
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(runsDir(), e.Name()))
		var run Run
		if err != nil || json.Unmarshal(raw, &run) != nil {
			continue
		}
		if run.Status == StatusWorking || run.Status == StatusPushing {
			run.Status, run.Error = StatusFailed, "heron exited while this was running"
		}
		m.runs[run.ID] = &run
	}
	return m
}

func (m *Manager) Runs() []Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Run, 0, len(m.runs))
	for _, r := range m.runs {
		copy := *r
		copy.Log = slices.Clone(r.Log)
		out = append(out, copy)
	}
	slices.SortFunc(out, func(a, b Run) int { return b.StartedAt.Compare(a.StartedAt) })
	return out
}

// Active is the MR's run that still needs something to happen.
func (m *Manager) Active(key string) (Run, bool) {
	for _, r := range m.Runs() {
		if r.Key == key && r.Status.Active() {
			return r, true
		}
	}
	return Run{}, false
}

func (m *Manager) change(id string, edit func(r *Run)) {
	m.mu.Lock()
	r, ok := m.runs[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	edit(r)
	snapshot := *r
	snapshot.Log = slices.Clone(r.Log)
	m.mu.Unlock()
	_ = config.WriteJSON(filepath.Join(runsDir(), id+".json"), snapshot)
	m.onChange(snapshot)
}

func (m *Manager) logf(id, format string, args ...any) {
	m.change(id, func(r *Run) {
		r.Log = append(r.Log, LogLine{At: time.Now(), Text: fmt.Sprintf(format, args...)})
		if len(r.Log) > maxLogLines {
			r.Log = r.Log[len(r.Log)-maxLogLines:]
		}
	})
}

type StartRequest struct {
	MR       pilot.MR
	RepoPath string
	Profile  config.Profile
	Auto     bool
	Reason   string
	// AutoRebase lets a rebase-only run push without asking when it's safe.
	AutoRebase bool
}

// Start validates, then runs the agent in the background.
func (m *Manager) Start(req StartRequest) (Run, error) {
	mr := req.MR
	if !mr.PipelineFailed() && len(mr.Threads) == 0 && !mr.ChecksFlagged() && !mr.NeedsRebase() {
		return Run{}, fmt.Errorf("!%d has nothing for an agent to fix: no threads, failing pipeline, JS growth or rebase", mr.IID)
	}
	if mr.Partial {
		return Run{}, fmt.Errorf("!%d's data is incomplete; refresh first", mr.IID)
	}

	run := &Run{
		ID:        fmt.Sprintf("%d-%d-%d", mr.ProjectID, mr.IID, time.Now().Unix()),
		Key:       mr.Key,
		ProjectID: mr.ProjectID,
		IID:       mr.IID,
		Ref:       mr.Ref(),
		Project:   mr.Project,
		Title:     mr.Title,
		Branch:    mr.SourceBranch,
		Profile:   req.Profile.ID,
		// The project and MR keep two branches that read alike apart.
		Worktree:    filepath.Join(worktreesDir(), mr.RepoName(), fmt.Sprintf("%s-%d-%d", strings.ReplaceAll(mr.SourceBranch, "/", "-"), mr.ProjectID, mr.IID)),
		Status:      StatusWorking,
		StartedAt:   time.Now(),
		ReReview:    mr.BotThreads() > 0,
		Rebase:      mr.NeedsRebase() && !mr.Stacked,
		MergeParent: mr.NeedsRebase() && mr.Stacked,
		Auto:        req.Auto,
		Reason:      req.Reason,
		Target:      mr.TargetBranch,
		Log:         []LogLine{},
	}
	// Checking and claiming under one lock, so a key press and an automatic
	// start can't both put an agent on the MR.
	m.mu.Lock()
	working := 0
	for _, r := range m.runs {
		if r.Key == mr.Key && r.Status.Active() {
			m.mu.Unlock()
			return Run{}, fmt.Errorf("!%d already has an agent", mr.IID)
		}
		if r.Status == StatusWorking {
			working++
		}
	}
	if working >= maxRunning {
		m.mu.Unlock()
		return Run{}, fmt.Errorf("%w: %d are already working; wait for one to finish", ErrBusy, working)
	}
	m.runs[run.ID] = run
	m.mu.Unlock()
	m.change(run.ID, func(*Run) {})
	go m.work(run.ID, req)
	return *run, nil
}

func (m *Manager) fail(id string, err error) {
	m.change(id, func(r *Run) {
		if r.Status == StatusStopped {
			return
		}
		r.Status, r.Error, r.FinishedAt = StatusFailed, err.Error(), time.Now()
	})
}

func (m *Manager) work(id string, req StartRequest) {
	mr := req.MR
	run, _ := m.get(id)
	ctx := m.ctx

	m.logf(id, "Preparing a worktree on %s", mr.SourceBranch)
	base, err := prepareWorktree(ctx, config.Expand(req.RepoPath), run.Worktree, mr.SourceBranch)
	if err != nil {
		m.fail(id, err)
		return
	}
	m.change(id, func(r *Run) { r.BaseSHA = base })

	var conflicts []string
	if run.MergeParent {
		newBase, files, err := startMerge(ctx, run.Worktree, mr.TargetBranch)
		if err != nil {
			m.fail(id, err)
			return
		}
		conflicts = files
		m.change(id, func(r *Run) { r.NewBase, r.Conflicts = newBase, files })
		if len(files) == 0 {
			m.logf(id, "Merged %s in cleanly", mr.TargetBranch)
		} else {
			m.logf(id, "Merging %s stopped on conflicts in %d file%s", mr.TargetBranch, len(files), plural(len(files)))
		}
	}
	if run.Rebase {
		oldBase, newBase, files, err := startRebase(ctx, run.Worktree, mr.TargetBranch)
		if err != nil {
			m.fail(id, err)
			return
		}
		conflicts = files
		m.change(id, func(r *Run) { r.OldBase, r.NewBase, r.Conflicts = oldBase, newBase, files })
		if len(files) == 0 {
			m.logf(id, "Rebased cleanly onto %s", mr.TargetBranch)
		} else {
			m.logf(id, "Rebase onto %s stopped on conflicts in %d file%s", mr.TargetBranch, len(files), plural(len(files)))
		}
	}

	var jobs []FailedJob
	if mr.PipelineFailed() {
		m.logf(id, "Reading the failed pipeline jobs")
		jobs = m.failedJobs(ctx, mr)
	}

	var report *Report
	updateOnly := (run.Rebase || run.MergeParent) && len(conflicts) == 0 && !mr.PipelineFailed() && len(mr.Threads) == 0 && !mr.ChecksFlagged()
	switch {
	case updateOnly && run.MergeParent:
		report = &Report{Summary: fmt.Sprintf("Merged %s in with no conflicts. No agent was needed.", mr.TargetBranch), Risk: "low"}
	case updateOnly:
		report = &Report{Summary: fmt.Sprintf("Rebased cleanly onto %s with no conflicts. No agent was needed.", mr.TargetBranch), Risk: "low"}
	default:
		m.logf(id, "Agent started as %s", req.Profile.Label)
		report, err = m.runClaude(ctx, id, req.Profile, run.Worktree, buildPrompt(mr, run.Worktree, jobs, conflicts, run.MergeParent))
		if err != nil {
			m.fail(id, err)
			return
		}
	}

	if run.MergeParent {
		if _, err := git(ctx, run.Worktree, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
			m.fail(id, errors.New("the merge is still unfinished; the agent didn't resolve every conflict"))
			return
		}
	}
	if run.Rebase {
		if inProgress, _ := rebaseInProgress(ctx, run.Worktree); inProgress {
			m.fail(id, errors.New("the rebase is still unfinished; the agent didn't resolve every conflict"))
			return
		}
	}

	// A rebase moves every commit, so its size is measured from the new fork point
	// and isn't compared against the large-change limit.
	from := base
	if current, _ := m.get(id); current.Rebase || current.MergeParent {
		from = current.NewBase
	}
	commits, stat, lines, err := summarizeWork(ctx, run.Worktree, from)
	if err != nil {
		m.fail(id, err)
		return
	}
	dirty, _ := git(ctx, run.Worktree, "status", "--porcelain")

	reasons := slices.Clone(report.RiskReasons)
	if run.MergeParent {
		stat = "merged " + mr.TargetBranch + " in"
		if len(conflicts) > 0 {
			stat += fmt.Sprintf(" · resolved conflicts in %d file%s", len(conflicts), plural(len(conflicts)))
			reasons = append(reasons, "resolved merge conflicts in "+strings.Join(conflicts, ", "))
		}
	} else if run.Rebase {
		stat = "rebased onto " + mr.TargetBranch
		if len(conflicts) > 0 {
			stat += fmt.Sprintf(" · resolved conflicts in %d file%s", len(conflicts), plural(len(conflicts)))
			reasons = append(reasons, "resolved merge conflicts in "+strings.Join(conflicts, ", "))
		}
	} else if lines > bigDiffLines {
		reasons = append(reasons, fmt.Sprintf("large change: %d lines", lines))
	}
	for _, c := range report.Checks {
		if !c.Passed {
			reasons = append(reasons, "check failed: "+c.Command)
		}
	}
	if strings.TrimSpace(dirty) != "" {
		reasons = append(reasons, "the agent left uncommitted changes, which won't be pushed")
	}
	auto, why := false, ""
	if rebaseOnly := run.Rebase && !mr.PipelineFailed() && len(mr.Threads) == 0 && !mr.ChecksFlagged(); rebaseOnly && req.AutoRebase {
		finished, _ := m.get(id)
		finished.Commits = commits
		auto, why = autoPushVerdict(ctx, finished, report, countCommits(ctx, run.Worktree, finished.OldBase, base), strings.TrimSpace(dirty) != "")
	}
	m.change(id, func(r *Run) {
		r.Report = report
		r.Commits, r.DiffStat, r.DiffLines = commits, stat, lines
		r.HighRisk = report.Risk == "high" || len(reasons) > len(report.RiskReasons)
		r.RiskReasons = reasons
		r.AutoVerdict = why
		// A pure rebase changes nothing for the review bots to look at.
		r.AutoPushed, r.ReReview = auto, r.ReReview && !auto
		r.Status, r.FinishedAt = StatusNeedsYou, time.Now()
	})
	switch {
	case auto:
		m.logf(id, "Pushing without asking: %s.", why)
		if err := m.Approve(ctx, id); err != nil {
			m.change(id, func(r *Run) { r.AutoPushed = false })
			m.logf(id, "The automatic push failed (%s); waiting for you.", err)
		}
	case why != "":
		m.logf(id, "Waiting for you: %s.", why)
	default:
		m.logf(id, "Done: %d commit%s, %d lines changed. Waiting for you.", commits, plural(commits), lines)
	}
}

// CleanupClosed removes the worktrees of runs whose MR is no longer open, when
// nothing in them is uncommitted or unpushed. Anything else is left for the sweep.
func (m *Manager) CleanupClosed(ctx context.Context, open map[string]bool, repoPath func(project string) string) {
	byWorktree := map[string][]Run{}
	for _, r := range m.Runs() {
		if r.Worktree != "" {
			byWorktree[r.Worktree] = append(byWorktree[r.Worktree], r)
		}
	}
	for worktree, runs := range byWorktree {
		pushed := map[string]bool{}
		closed := true
		for _, r := range runs {
			closed = closed && !open[r.Key] && !r.Status.Active()
			pushed[r.BaseSHA], pushed[r.PushedSHA] = true, true
		}
		// Missing from the snapshot isn't proof: ask the forge.
		if mr, err := m.client.MergeRequest(ctx, runs[0].ProjectID, runs[0].IID); !closed || err != nil || mr.State == "opened" {
			continue
		}
		repo := repoPath(runs[0].Project)
		if _, err := os.Stat(worktree); err == nil {
			status, err := git(ctx, worktree, "status", "--porcelain")
			head, headErr := git(ctx, worktree, "rev-parse", "HEAD")
			if err != nil || headErr != nil || strings.TrimSpace(status) != "" || !pushed[strings.TrimSpace(head)] || repo == "" {
				continue
			}
			removeWorktree(ctx, repo, worktree, runs[0].Branch)
			m.logf(runs[0].ID, "Removed the worktree: the MR is no longer open")
		}
		m.ForgetWorktree(worktree)
	}
}

// ForgetWorktree clears a removed worktree from its runs.
func (m *Manager) ForgetWorktree(worktree string) {
	for _, r := range m.Runs() {
		if r.Worktree == worktree {
			m.change(r.ID, func(r *Run) { r.Worktree = "" })
		}
	}
}

// Undo force-pushes an automatically pushed rebase back to the commit it
// replaced. The lease refuses if anyone pushed since.
func (m *Manager) Undo(ctx context.Context, id string) error {
	run, ok := m.get(id)
	if !ok || !run.Undoable() {
		return errors.New("only an automatic push from the last day can be undone")
	}
	if _, err := git(ctx, run.Worktree, "push", "--force-with-lease=refs/heads/"+run.Branch+":"+run.PushedSHA, "origin", run.BaseSHA+":refs/heads/"+run.Branch); err != nil {
		return err
	}
	m.change(id, func(r *Run) { r.Status = StatusUndone })
	m.logf(id, "Undone: %s is back at %s", run.Branch, run.BaseSHA[:min(len(run.BaseSHA), 9)])
	return nil
}

func (m *Manager) failedJobs(ctx context.Context, mr pilot.MR) []FailedJob {
	if mr.Pipeline == nil {
		return nil
	}
	jobs, err := m.client.FailedJobs(ctx, mr.ProjectID, mr.Pipeline.ID)
	if err != nil {
		return nil
	}
	var out []FailedJob
	for i, j := range jobs {
		if i == 3 {
			break
		}
		trace, _ := m.client.JobTrace(ctx, mr.ProjectID, j.ID)
		out = append(out, FailedJob{Name: j.Name, Stage: j.Stage, Trace: traceTail(trace, traceLines)})
	}
	return out
}

func (m *Manager) runClaude(ctx context.Context, id string, profile config.Profile, dir, prompt string) (*Report, error) {
	result, err := m.coder.Run(ctx, coder.RunOptions{
		Profile: profile,
		Dir:     dir,
		Prompt:  prompt,
		Schema:  reportSchema,
		Denied:  deniedTools,
		OnLog:   func(line string) { m.logf(id, "%s", line) },
		OnStart: func(cmd *exec.Cmd) {
			m.mu.Lock()
			m.procs[id] = cmd
			m.mu.Unlock()
		},
	})
	m.mu.Lock()
	delete(m.procs, id)
	m.mu.Unlock()
	m.change(id, func(r *Run) { r.SessionID, r.CostUSD = result.SessionID, result.CostUSD })
	if run, _ := m.get(id); run.Status == StatusStopped {
		return nil, errors.New("stopped")
	}
	if err != nil {
		return nil, fmt.Errorf("the agent didn't finish with a report: %w", err)
	}
	var report Report
	if err := json.Unmarshal(result.Output, &report); err != nil {
		return nil, fmt.Errorf("reading the agent's report: %w", err)
	}
	return &report, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (m *Manager) get(id string) (Run, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok {
		return Run{}, false
	}
	return *r, true
}

// Stop ends a working agent; its worktree stays for inspection until discarded.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	cmd := m.procs[id]
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return errors.New("that agent isn't running")
	}
	m.change(id, func(r *Run) { r.Status, r.FinishedAt = StatusStopped, time.Now() })
	return coder.Kill(cmd)
}

// Discard drops the agent's commits by removing its worktree and local branch.
func (m *Manager) Discard(ctx context.Context, id string, repoPath string) error {
	run, ok := m.get(id)
	if !ok {
		return errors.New("unknown run")
	}
	if run.Status == StatusWorking || run.Status == StatusPushing {
		return errors.New("stop the agent before discarding its work")
	}
	removeWorktree(ctx, config.Expand(repoPath), run.Worktree, run.Branch)
	m.change(id, func(r *Run) { r.Status = StatusDiscarded })
	return nil
}

// Diff is the agent's change against where it started.
func (m *Manager) Diff(ctx context.Context, id string) (string, error) {
	run, ok := m.get(id)
	if !ok || run.BaseSHA == "" {
		return "", errors.New("no diff for this run")
	}
	if run.Rebase {
		// How each commit changed in the move, rather than everything the target gained.
		return git(ctx, run.Worktree, "range-diff", "--no-color", run.OldBase+".."+run.BaseSHA, run.NewBase+"..HEAD")
	}
	if run.MergeParent {
		// The MR against its updated parent, as reviewers will see it.
		return git(ctx, run.Worktree, "diff", run.NewBase+"..HEAD")
	}
	return git(ctx, run.Worktree, "diff", run.BaseSHA+"..HEAD")
}

// Approve pushes the agent's commits, replies on the threads it addressed and
// asks the review bots again when it worked on their feedback. The push is fast-forward
// only and refused if the branch moved since the agent started.
func (m *Manager) Approve(ctx context.Context, id string) error {
	// Claimed under one lock, so approving twice can't push or reply twice.
	m.mu.Lock()
	r, ok := m.runs[id]
	var run Run
	if ok {
		run = *r
		if r.Status == StatusNeedsYou {
			r.Status = StatusPushing
		}
	}
	m.mu.Unlock()
	switch {
	case !ok:
		return errors.New("unknown run")
	case run.Status != StatusNeedsYou:
		return fmt.Errorf("this run is %s, not waiting for you", strings.ReplaceAll(string(run.Status), "_", " "))
	}
	m.change(id, func(*Run) {})
	restore := func(err error) error {
		m.change(id, func(r *Run) { r.Status, r.Error = StatusNeedsYou, err.Error() })
		return err
	}
	if _, err := os.Stat(run.Worktree); run.Worktree == "" || err != nil {
		return restore(errors.New("the agent's worktree is gone; discard the run and start it again"))
	}

	if run.Commits > 0 || run.Rebase {
		if _, err := fetchBranch(ctx, run.Worktree, run.Branch); err != nil {
			return restore(err)
		}
		remote, err := git(ctx, run.Worktree, "rev-parse", "origin/"+run.Branch)
		if err != nil {
			return restore(err)
		}
		if strings.TrimSpace(remote) != run.BaseSHA {
			return restore(fmt.Errorf("%s moved since the agent started; discard and run it again", run.Branch))
		}
		push := []string{"push", "origin", "HEAD:refs/heads/" + run.Branch}
		if run.Rebase {
			// The lease pins the overwrite to the commit the agent started from.
			push = []string{"push", "--force-with-lease=refs/heads/" + run.Branch + ":" + run.BaseSHA, "origin", "HEAD:refs/heads/" + run.Branch}
		}
		if _, err := git(ctx, run.Worktree, push...); err != nil {
			return restore(err)
		}
		if head, err := git(ctx, run.Worktree, "rev-parse", "HEAD"); err == nil {
			m.change(id, func(r *Run) { r.PushedSHA = strings.TrimSpace(head) })
		}
		if run.Rebase {
			m.logf(id, "Force-pushed %s rebased onto %s", run.Branch, run.Target)
		} else {
			m.logf(id, "Pushed %d commit%s to %s", run.Commits, plural(run.Commits), run.Branch)
		}
	}

	replies := 0
	if run.Report != nil {
		for _, t := range run.Report.Threads {
			if strings.TrimSpace(t.Reply) == "" {
				continue
			}
			if err := m.client.Reply(ctx, run.ProjectID, run.IID, t.ID, t.Reply); err != nil {
				m.logf(id, "Couldn't reply on thread %s: %s", t.ID, err)
				continue
			}
			replies++
		}
	}
	if replies > 0 {
		m.logf(id, "Replied on %d thread%s", replies, plural(replies))
	}
	if run.ReReview && run.Commits > 0 {
		for _, bot := range m.bots() {
			if err := m.client.RequestBotReview(ctx, run.ProjectID, run.IID, bot.User, bot.Mention); err != nil {
				m.logf(id, "Couldn't ask %s to review again: %s", bot.Name, err)
			} else {
				m.logf(id, "Asked %s to review again", bot.Name)
			}
		}
	}
	m.change(id, func(r *Run) { r.Status, r.Error, r.PushedReplies = StatusPushed, "", replies })
	return nil
}

// ---------- git ----------

func git(ctx context.Context, dir string, args ...string) (string, error) {
	if dir == "" {
		// An empty Dir would run in the daemon's own directory, which may be any clone.
		return "", fmt.Errorf("git %s: no worktree", strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), coder.FirstLine(string(out)))
	}
	return string(out), nil
}

// prepareWorktree checks out a fresh heron/<branch> at origin/<branch> and returns its commit.
func prepareWorktree(ctx context.Context, repo, worktree, branch string) (string, error) {
	if _, err := fetchBranch(ctx, repo, branch); err != nil {
		return "", err
	}
	local := "heron/" + branch
	if _, err := os.Stat(worktree); err == nil {
		// A previous run may have left a rebase half done; this worktree is heron's to reset.
		_, _ = git(ctx, worktree, "rebase", "--abort")
		if _, err := git(ctx, worktree, "checkout", "-B", local, "origin/"+branch); err != nil {
			return "", err
		}
		if _, err := git(ctx, worktree, "clean", "-fd"); err != nil {
			return "", err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
			return "", err
		}
		if _, err := git(ctx, repo, "worktree", "add", "-B", local, worktree, "origin/"+branch); err != nil {
			return "", err
		}
	}
	sha, err := git(ctx, worktree, "rev-parse", "HEAD")
	return strings.TrimSpace(sha), err
}

func summarizeWork(ctx context.Context, worktree, base string) (commits int, stat string, lines int, err error) {
	count, err := git(ctx, worktree, "rev-list", "--count", base+"..HEAD")
	if err != nil {
		return 0, "", 0, err
	}
	commits, _ = strconv.Atoi(strings.TrimSpace(count))
	if commits == 0 {
		return 0, "", 0, nil
	}
	shortstat, err := git(ctx, worktree, "diff", "--shortstat", base+"..HEAD")
	if err != nil {
		return commits, "", 0, err
	}
	stat = strings.TrimSpace(shortstat)
	numstat, _ := git(ctx, worktree, "diff", "--numstat", base+"..HEAD")
	for _, row := range strings.Split(strings.TrimSpace(numstat), "\n") {
		fields := strings.Fields(row)
		if len(fields) >= 2 {
			added, _ := strconv.Atoi(fields[0])
			removed, _ := strconv.Atoi(fields[1])
			lines += added + removed
		}
	}
	return commits, stat, lines, nil
}

func removeWorktree(ctx context.Context, repo, worktree, branch string) {
	if _, err := git(ctx, repo, "worktree", "remove", "--force", worktree); err != nil {
		_ = os.RemoveAll(worktree)
		_, _ = git(ctx, repo, "worktree", "prune")
	}
	_, _ = git(ctx, repo, "branch", "-D", "heron/"+branch, "rd/"+branch)
}

// fetchBranch names the destination ref so origin/<branch> updates even in bare-repo
// setups, whose default fetch refspec doesn't create remote-tracking branches.
func fetchBranch(ctx context.Context, dir, branch string) (string, error) {
	return git(ctx, dir, "fetch", "origin", fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", branch, branch))
}

// startMerge merges origin/<target> into the worktree's branch. It returns
// the target commit and the files left conflicted, if any.
func startMerge(ctx context.Context, worktree, target string) (newBase string, conflicts []string, err error) {
	if _, err = fetchBranch(ctx, worktree, target); err != nil {
		return
	}
	if newBase, err = git(ctx, worktree, "rev-parse", "origin/"+target); err != nil {
		return
	}
	newBase = strings.TrimSpace(newBase)
	cmd := exec.CommandContext(ctx, "git", "merge", "--no-edit", "origin/"+target)
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "GIT_EDITOR=true")
	if out, mergeErr := cmd.CombinedOutput(); mergeErr != nil {
		files, _ := git(ctx, worktree, "diff", "--name-only", "--diff-filter=U")
		conflicts = strings.Fields(files)
		if len(conflicts) == 0 {
			err = fmt.Errorf("git merge: %s", coder.FirstLine(string(out)))
		}
	}
	return
}

// startRebase replays the worktree's branch onto origin/<target>. It returns the
// fork points before and after, and the files left conflicted (none when clean).
func startRebase(ctx context.Context, worktree, target string) (oldBase, newBase string, conflicts []string, err error) {
	if _, err = fetchBranch(ctx, worktree, target); err != nil {
		return
	}
	if oldBase, err = git(ctx, worktree, "merge-base", "HEAD", "origin/"+target); err != nil {
		return
	}
	if newBase, err = git(ctx, worktree, "rev-parse", "origin/"+target); err != nil {
		return
	}
	oldBase, newBase = strings.TrimSpace(oldBase), strings.TrimSpace(newBase)
	cmd := exec.CommandContext(ctx, "git", "rebase", "origin/"+target)
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "GIT_EDITOR=true")
	if out, rebaseErr := cmd.CombinedOutput(); rebaseErr != nil {
		files, _ := git(ctx, worktree, "diff", "--name-only", "--diff-filter=U")
		conflicts = strings.Fields(files)
		if len(conflicts) == 0 {
			err = fmt.Errorf("git rebase: %s", coder.FirstLine(string(out)))
		}
	}
	return
}

func rebaseInProgress(ctx context.Context, worktree string) (bool, error) {
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		path, err := git(ctx, worktree, "rev-parse", "--git-path", dir)
		if err != nil {
			return false, err
		}
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(worktree, path)
		}
		if _, err := os.Stat(path); err == nil {
			return true, nil
		}
	}
	return false, nil
}

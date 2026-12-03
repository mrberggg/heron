// Package engine owns heron's live state: polling GitLab, change events,
// Claude profile status and the actions the TUI and CLI can take.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

const (
	maxEvents       = 60
	profileInterval = 10 * time.Minute
)

// View is a consistent copy of the engine's state for one render or response.
type View struct {
	Config      config.Config               `json:"config"`
	State       config.State                `json:"state"`
	Snapshot    pilot.Snapshot              `json:"snapshot"`
	Events      []pilot.Event               `json:"events"`
	Profiles    map[string]coder.AuthStatus `json:"profiles"`
	RepoExists  map[string]bool             `json:"repoExists"`
	Refreshing  bool                        `json:"refreshing"`
	LastError   string                      `json:"lastError,omitempty"`
	LastAttempt time.Time                   `json:"lastAttempt"`
	// Failures counts refreshes that failed in a row; AuthFailed marks a rejected token.
	Failures   int           `json:"failures"`
	AuthFailed bool          `json:"authFailed"`
	Runs       []agent.Run   `json:"runs"`
	Spaces     []space.Space `json:"spaces"`
	// ReviewsRequested marks MRs waiting on bot reviews heron asked for.
	ReviewsRequested map[string]time.Time `json:"reviewsRequested,omitempty"`
	// Offline and StaleDaemon are set by the TUI's connection, never by the daemon:
	// the daemon isn't reachable, or it's running an older build.
	Offline     bool `json:"-"`
	StaleDaemon bool `json:"-"`
}

// ActiveRun is the agent run an MR is waiting on, if any.
func (v View) ActiveRun(key string) (agent.Run, bool) {
	for _, r := range v.Runs {
		if r.Key == key && r.Status.Active() {
			return r, true
		}
	}
	return agent.Run{}, false
}

const retryAfterError = 20 * time.Second

func authFailed(err error) bool {
	var status *forge.StatusError
	return errors.As(err, &status) && (status.Code == 401 || status.Code == 403)
}

func (v *View) recordFailure(err error) {
	v.LastError = err.Error()
	v.LastAttempt = time.Now()
	v.Failures++
	v.AuthFailed = authFailed(err)
}

type Engine struct {
	client  forge.Forge
	coder   coder.Coder
	agents  *agent.Manager
	spaces  *space.Manager
	mu      sync.RWMutex
	view    View
	subsMu  sync.Mutex
	subs    []chan struct{}
	refresh chan struct{}
	epicNow chan struct{}
	// polls counts fetches, so every fullEvery-th one reads everything again.
	polls int
}

const (
	// fullEvery forces a full read now and then, in case something changed
	// without moving an MR's updated_at.
	fullEvery = 5
	// idlePoll is the slowest heron polls while no dashboard is open and no
	// agent is working; notifications still arrive, just later.
	idlePoll = 5 * time.Minute
)

func snapshotPath() string { return filepath.Join(config.DataDir(), "snapshot.json") }
func eventsPath() string   { return filepath.Join(config.DataDir(), "events.json") }
func activityPath() string { return filepath.Join(config.DataDir(), "activity.json") }

// New loads cached state; ctx bounds the agents the engine starts.
func New(ctx context.Context, cfg config.Config, client forge.Forge, cd coder.Coder) *Engine {
	view := View{
		Config:     cfg,
		State:      config.LoadState(cfg),
		Profiles:   map[string]coder.AuthStatus{},
		RepoExists: map[string]bool{},
	}
	readJSON(snapshotPath(), &view.Snapshot)
	readJSON(eventsPath(), &view.Events)
	view.RepoExists = repoExists(cfg)
	e := &Engine{
		client:  client,
		coder:   cd,
		view:    view,
		refresh: make(chan struct{}, 1),
		epicNow: make(chan struct{}, 1),
	}
	e.agents = agent.NewManager(ctx, client, cd, func() []config.ReviewBot { return e.View().Config.ReviewBots }, e.runChanged)
	e.view.Runs = e.agents.Runs()
	e.spaces = space.NewManager(ctx, client, cd, e.spaceProfile, e.spacesChanged)
	e.view.Spaces = e.spaces.Spaces()
	return e
}

// idle reports that nobody is watching: no dashboard attached and no agent or
// space working.
func (e *Engine) idle() bool {
	e.subsMu.Lock()
	watching := len(e.subs) > 0
	e.subsMu.Unlock()
	if watching {
		return false
	}
	v := e.View()
	for _, r := range v.Runs {
		if r.Status.Active() {
			return false
		}
	}
	return !slices.ContainsFunc(v.Spaces, func(s space.Space) bool { return s.Busy })
}

func (e *Engine) runChanged(run agent.Run) {
	var before agent.Status
	e.update(func(v *View) {
		for _, r := range v.Runs {
			if r.ID == run.ID {
				before = r.Status
			}
		}
		v.Runs = e.agents.Runs()
	})
	if before == run.Status {
		return
	}
	if run.Status == agent.StatusPushed {
		// Until GitLab is polled again, show the MR as the push left it rather
		// than dropping it back into Your move with the threads it just answered.
		e.editMR(run.Key, func(m *pilot.MR) bool { *m = afterPush(*m, run); return true })
		e.RequestRefresh()
	}
	switch {
	case run.Status == agent.StatusPushed && run.AutoPushed:
		desktopNotify(fmt.Sprintf("!%d rebased onto %s", run.IID, run.Target), run.AutoVerdict+". Pushed without asking; u undoes it.")
	case run.Status == agent.StatusNeedsYou && run.AutoPushed:
		// About to push on its own; a failed push reports through the next change.
	case run.Status == agent.StatusNeedsYou && run.AutoVerdict != "":
		desktopNotify(fmt.Sprintf("!%d rebase needs a look", run.IID), run.AutoVerdict)
	case run.Status == agent.StatusNeedsYou:
		desktopNotify(fmt.Sprintf("!%d agent finished", run.IID), "Review its change before it's pushed: "+run.Title)
	case run.Status == agent.StatusFailed:
		desktopNotify(fmt.Sprintf("!%d agent failed", run.IID), run.Error)
	}
}

func readJSON(path string, out any) {
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, out)
	}
}

// Updates fires (coalesced) whenever the view changes.
// Updates returns a new subscription that fires (coalesced) whenever the view changes.
func (e *Engine) Updates() <-chan struct{} {
	ch := make(chan struct{}, 1)
	e.subsMu.Lock()
	e.subs = append(e.subs, ch)
	e.subsMu.Unlock()
	// Idle polling may have let the snapshot age; a dashboard opening wants it fresh.
	if v := e.View(); time.Since(v.Snapshot.FetchedAt) > time.Duration(v.Config.PollSeconds)*time.Second {
		e.RequestRefresh()
	}
	return ch
}

// Unsubscribe stops a subscription from Updates.
func (e *Engine) Unsubscribe(ch <-chan struct{}) {
	e.subsMu.Lock()
	defer e.subsMu.Unlock()
	for i, c := range e.subs {
		if c == ch {
			e.subs = append(e.subs[:i], e.subs[i+1:]...)
			return
		}
	}
}

func (e *Engine) notify() {
	e.subsMu.Lock()
	defer e.subsMu.Unlock()
	for _, ch := range e.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) View() View {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.view
}

func (e *Engine) update(change func(v *View)) {
	e.mu.Lock()
	change(&e.view)
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RequestRefresh() {
	select {
	case e.refresh <- struct{}{}:
	default:
	}
}

// Run polls until ctx ends. It never exits on a GitLab error: it records it and retries sooner.
func (e *Engine) Run(ctx context.Context) {
	go e.profileLoop(ctx)
	go e.epicLoop(ctx)
	// The cached snapshot's user lets polling start even when /user is briefly unreachable.
	username := e.View().Snapshot.User
	for {
		if username == "" {
			user, err := e.client.CurrentUser(ctx)
			if err == nil {
				username = user.Username
			} else {
				e.update(func(v *View) { v.recordFailure(err) })
			}
		}
		if username != "" {
			e.fetch(ctx, username)
		}
		wait := time.Duration(e.View().Config.PollSeconds) * time.Second
		switch {
		case e.View().Failures > 0:
			wait = retryAfterError
		case e.idle():
			wait = max(wait, idlePoll)
		}
		select {
		case <-ctx.Done():
			return
		case <-e.refresh:
		case <-time.After(wait):
		}
	}
}

func (e *Engine) fetch(ctx context.Context, username string) {
	e.update(func(v *View) { v.Refreshing = true })
	opts := fetchOptions(e.View().Config)
	opts.Previous, opts.Full = e.View().Snapshot, e.polls%fullEvery == 0
	e.polls++
	next, err := pilot.Fetch(ctx, e.client, username, opts)
	if errors.Is(err, context.Canceled) {
		return
	}
	if err == nil {
		e.markParked(next.MRs)
		cfg := e.View().Config
		pilot.MarkStacks(next.MRs, func(project, branch string) bool { return isBaseBranch(cfg, project, branch) })
		spaces := e.spaces.Spaces()
		markEpics(next.MRs, spaces)
		markEpics(next.Merged, spaces)
	}
	var fresh []pilot.Event
	e.update(func(v *View) {
		v.Refreshing = false
		if err != nil {
			v.recordFailure(err)
			return
		}
		v.LastAttempt = time.Now()
		v.LastError = ""
		v.Failures = 0
		v.AuthFailed = false
		next.Reviews = pilot.CarryReviews(v.Snapshot.Reviews, next.Reviews)
		if next.MergedFailed {
			next.Merged = v.Snapshot.Merged
		}
		fresh = pilot.Diff(v.Snapshot, next)
		v.Snapshot = next
		v.ReviewsRequested = settleReviews(v.ReviewsRequested, next)
		v.Events = append(fresh, v.Events...)
		if len(v.Events) > maxEvents {
			v.Events = v.Events[:maxEvents]
		}
	})
	if err != nil {
		return
	}
	view := e.View()
	_ = config.WriteJSON(snapshotPath(), view.Snapshot)
	_ = config.WriteJSON(eventsPath(), view.Events)
	for _, event := range fresh {
		if event.Notify {
			desktopNotify(fmt.Sprintf("%s %s", event.Ref, event.Text), event.Title)
		}
	}
	e.autoStart(view.Snapshot)
	e.requestEpics()
	e.spaces.ParkIdle(time.Now(), time.Duration(view.Config.Spaces.ParkAfterDays)*24*time.Hour)
	e.cleanupClosed(ctx, view)
}

func (e *Engine) profileLoop(ctx context.Context) {
	for {
		e.RefreshProfiles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(profileInterval):
		}
	}
}

func (e *Engine) RefreshProfiles(ctx context.Context) {
	profiles := e.View().Config.Profiles
	var wg sync.WaitGroup
	for _, profile := range profiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status := e.coder.Status(ctx, profile)
			e.update(func(v *View) {
				next := make(map[string]coder.AuthStatus, len(v.Profiles)+1)
				for k, s := range v.Profiles {
					next[k] = s
				}
				next[profile.ID] = status
				v.Profiles = next
			})
		}()
	}
	wg.Wait()
}

// desktopNotify passes text as arguments, never as AppleScript source.
func desktopNotify(title, body string) {
	title = "heron · " + title
	if runtime.GOOS == "darwin" {
		_ = exec.Command("osascript",
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			title, body,
		).Start()
		return
	}
	_ = exec.Command("notify-send", title, body).Start()
}

// Find resolves "38053", "!38053", "project!38053" or a "155-38053" key.
func (e *Engine) Find(ref string) (pilot.MR, error) {
	ref = strings.TrimSpace(ref)
	snapshot := e.View().Snapshot
	mrs := slices.Concat(snapshot.MRs, snapshot.Merged)
	var matches []pilot.MR
	for _, mr := range mrs {
		switch {
		case ref == mr.Key, ref == mr.Ref():
			return mr, nil
		case strings.TrimPrefix(ref, "!") == strconv.Itoa(mr.IID):
			matches = append(matches, mr)
		}
	}
	switch len(matches) {
	case 0:
		return pilot.MR{}, fmt.Errorf("no MR of yours matches %q", ref)
	case 1:
		return matches[0], nil
	}
	return pilot.MR{}, fmt.Errorf("%q matches %d MRs; use project!iid", ref, len(matches))
}

// RevertMR opens an MR that reverts a merged one: a new branch off its
// target with the revert commit. It never merges anything.
func (e *Engine) RevertMR(ctx context.Context, ref string) (forge.MergeRequest, error) {
	mr, err := e.Find(ref)
	switch {
	case err != nil:
		return forge.MergeRequest{}, err
	case mr.Merged == nil:
		return forge.MergeRequest{}, fmt.Errorf("!%d hasn't merged", mr.IID)
	case mr.Merged.Commit == "":
		return forge.MergeRequest{}, fmt.Errorf("!%d was fast-forwarded without squashing, so there's no single commit to revert; revert its commits by hand", mr.IID)
	}
	branch := fmt.Sprintf("revert-%d-%s", mr.IID, time.Now().Format("0102-1504"))
	if err := e.client.CreateBranch(ctx, mr.ProjectID, branch, mr.TargetBranch); err != nil {
		return forge.MergeRequest{}, fmt.Errorf("creating %s: %w", branch, err)
	}
	if err := e.client.RevertCommit(ctx, mr.ProjectID, mr.Merged.Commit, branch); err != nil {
		return forge.MergeRequest{}, fmt.Errorf("reverting !%d onto %s (it may conflict with later changes): %w", mr.IID, branch, err)
	}
	me, _ := e.client.CurrentUser(ctx)
	revert, err := e.client.CreateMergeRequest(ctx, mr.ProjectID, forge.NewMergeRequest{
		SourceBranch: branch, TargetBranch: mr.TargetBranch, Title: fmt.Sprintf("Revert %q", mr.Title),
		Description: fmt.Sprintf("Reverts !%d (%s).", mr.IID, mr.Merged.Commit), AssigneeID: me.ID, RemoveSourceBranch: true,
	})
	if err != nil {
		return revert, fmt.Errorf("the revert is on %s, but opening its MR failed: %w", branch, err)
	}
	e.RequestRefresh()
	return revert, nil
}

// Merge merges only an MR GitLab reports as mergeable, pinned to the commit we saw.
func (e *Engine) Merge(ctx context.Context, ref string) (pilot.MR, error) {
	mr, err := e.Find(ref)
	if err != nil {
		return mr, err
	}
	if !mr.Mergeable() {
		label, _ := mr.MergeStatusLabel()
		return mr, fmt.Errorf("%s isn't ready to merge (%s)", mr.Ref(), label)
	}
	if err := e.client.Merge(ctx, mr.ProjectID, mr.IID, mr.SHA, false); err != nil {
		return mr, err
	}
	e.editMR(mr.Key, func(m *pilot.MR) bool { return false })
	e.RequestRefresh()
	return mr, nil
}

// editMR changes one MR in the snapshot ahead of GitLab confirming it; returning
// false from edit drops the MR. It reports the MR as it was, for rolling back.
func (e *Engine) editMR(key string, edit func(m *pilot.MR) bool) (before pilot.MR, found bool) {
	e.update(func(v *View) {
		mrs := make([]pilot.MR, 0, len(v.Snapshot.MRs))
		for _, mr := range v.Snapshot.MRs {
			if mr.Key != key {
				mrs = append(mrs, mr)
				continue
			}
			before, found = mr, true
			if edit(&mr) {
				mrs = append(mrs, mr)
			}
		}
		v.Snapshot.MRs = mrs
	})
	return before, found
}

func (e *Engine) restoreMR(before pilot.MR) {
	e.editMR(before.Key, func(m *pilot.MR) bool { *m = before; return true })
}

func (e *Engine) ActiveProfile() config.Profile { return e.View().ActiveProfile() }

func (e *Engine) AgentProfile(project string) config.Profile { return e.View().AgentProfile(project) }

func (v View) ActiveProfile() config.Profile { return v.Config.Profile(v.State.ActiveProfile) }

// AgentProfile is the profile agents for a project run under: the repo's override, else the active one.
func (v View) AgentProfile(project string) config.Profile {
	if id := v.State.RepoProfiles[project]; id != "" {
		return v.Config.Profile(id)
	}
	return v.Config.Profile(v.State.ActiveProfile)
}

// CycleRepoProfile steps a repo through: default, then each profile.
func (e *Engine) CycleRepoProfile(project string) {
	e.update(func(v *View) {
		ids := []string{""}
		for _, p := range v.Config.Profiles {
			ids = append(ids, p.ID)
		}
		current := v.State.RepoProfiles[project]
		next := ""
		for i, id := range ids {
			if id == current {
				next = ids[(i+1)%len(ids)]
				break
			}
		}
		repoProfiles := make(map[string]string, len(v.State.RepoProfiles)+1)
		for k, id := range v.State.RepoProfiles {
			repoProfiles[k] = id
		}
		if next == "" {
			delete(repoProfiles, project)
		} else {
			repoProfiles[project] = next
		}
		v.State.RepoProfiles = repoProfiles
		_ = config.SaveState(v.State)
	})
}

// StartAgent hands an MR to an agent in the repo's local clone, under the repo's Claude profile.
func (e *Engine) StartAgent(ref string) (agent.Run, error) {
	mr, err := e.Find(ref)
	if err != nil {
		return agent.Run{}, err
	}
	return e.startAgent(mr, false, "")
}

var errProfilePending = errors.New("still checking Claude sign-ins")

func (e *Engine) startAgent(mr pilot.MR, auto bool, reason string) (agent.Run, error) {
	v := e.View()
	repo, ok := v.Config.Repos[mr.Project]
	if !ok || !v.RepoExists[mr.Project] {
		return agent.Run{}, fmt.Errorf("%s has no local clone in config.toml, so agents can't work on it", mr.Project)
	}
	profile := e.AgentProfile(mr.Project)
	status := v.Profiles[profile.ID]
	switch {
	case status.CheckedAt.IsZero():
		return agent.Run{}, fmt.Errorf("%w: try again in a moment", errProfilePending)
	case !status.LoggedIn:
		return agent.Run{}, fmt.Errorf("%s isn't signed in: run %s", profile.Label, e.coder.LoginCommand(profile))
	case status.OrgName != profile.Label:
		return agent.Run{}, fmt.Errorf("the %s profile is signed in to %s; sign it in to the right org first", profile.Label, status.OrgName)
	}
	return e.agents.Start(agent.StartRequest{MR: mr, RepoPath: repo.Path, Profile: profile, Auto: auto, Reason: reason, AutoRebase: v.Config.Agents.AutoRebaseOn()})
}

// isBaseBranch reports a branch work lands on directly, rather than one
// stacked on another MR: the repo's configured base, or a conventional one.
func isBaseBranch(cfg config.Config, project, branch string) bool {
	if repo, ok := cfg.Repos[project]; ok && branch == repo.BaseBranch() {
		return true
	}
	return slices.Contains([]string{"master", "main", "stage", "staging", "develop"}, branch)
}

// markParked records what people did on each MR since the last fetch and
// parks the ones nobody has touched in a while.
func (e *Engine) markParked(mrs []pilot.MR) {
	heronPushed := map[string]bool{}
	for _, r := range e.agents.Runs() {
		if r.AutoPushed && r.PushedSHA != "" {
			heronPushed[r.PushedSHA] = true
		}
	}
	activity := map[string]pilot.Activity{}
	readJSON(activityPath(), &activity)
	// A new MR starts from its newest commit's author date: rebases, ours
	// included, keep it, while updated_at moves with every bot comment.
	firstSeen := map[string]time.Time{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, mr := range mrs {
		if _, known := activity[mr.Key]; known || mr.SHA == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if at, err := e.client.AuthoredAt(context.Background(), mr.ProjectID, mr.SHA); err == nil {
				mu.Lock()
				firstSeen[mr.Key] = at
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	now := time.Now()
	activity = pilot.TrackActivity(activity, mrs, heronPushed, firstSeen, now)
	_ = config.WriteJSON(activityPath(), activity)
	pilot.MarkParked(mrs, activity, time.Duration(e.View().Config.Board.ParkDays())*24*time.Hour, now)
}

// autoState remembers which feedback heron has already acted on, per MR.
type autoState struct {
	Baselined bool              `json:"baselined"`
	Seen      map[string]string `json:"seen"`
	// CapNoticed is when heron last said the daily cap stopped a run.
	CapNoticed time.Time `json:"capNoticed"`
}

func autoPath() string { return filepath.Join(config.DataDir(), "auto.json") }

// autoStart hands new feedback to agents. The first pass only records what's
// already there, so turning heron on never fires agents at an existing backlog.
// Feedback it couldn't act on (agents busy, sign-ins still loading) is retried
// next pass; anything else it skips is remembered so it isn't retried forever.
func (e *Engine) autoStart(snap pilot.Snapshot) {
	v := e.View()
	if !v.Config.Agents.AutoOn() {
		return
	}
	state := autoState{Seen: map[string]string{}}
	readJSON(autoPath(), &state)
	if state.Seen == nil {
		state.Seen = map[string]string{}
	}
	defer func() {
		state.Baselined = true
		_ = config.WriteJSON(autoPath(), state)
	}()

	for _, mr := range snap.MRs {
		trigger := mr.Trigger(snap.User)
		switch {
		case trigger == "":
			delete(state.Seen, mr.Key)
			continue
		case mr.Epic != "":
			// The epic's Claude may be working in the same worktree: the user decides.
			state.Seen[mr.Key] = trigger
			continue
		case state.Seen[mr.Key] == trigger:
			continue
		case !state.Baselined || v.State.AutoPaused:
			state.Seen[mr.Key] = trigger
			continue
		}
		if _, mapped := v.Config.Repos[mr.Project]; !mapped || !v.RepoExists[mr.Project] {
			state.Seen[mr.Key] = trigger
			continue
		}
		if _, busy := e.agents.Active(mr.Key); busy {
			continue
		}
		if mr.Stacked && mr.RebaseOnly() {
			// Updating one MR of a stack rewrites what the ones above build on,
			// and a parent moving would set off every child at once: say so instead.
			state.Seen[mr.Key] = trigger
			e.addEvent(mr, fmt.Sprintf("conflicts with %s; a merges it in (no force-push)", mr.TargetBranch), false)
			continue
		}
		if mr.Parked {
			// A parked MR only gets kept rebasable, once a day.
			if !mr.RebaseOnly() {
				state.Seen[mr.Key] = trigger
				continue
			}
			if e.autoRanWithin(mr.Key, 24*time.Hour) {
				continue
			}
		}
		if mr.OnlyBots() && e.botRounds(mr.Key) >= v.Config.Agents.BotRounds {
			state.Seen[mr.Key] = trigger
			e.addEvent(mr, fmt.Sprintf("review bot loop stopped after %d rounds; over to you", v.Config.Agents.BotRounds), true)
			continue
		}
		if e.autoRunsToday() >= v.Config.Agents.AutoPerDay {
			// Left unseen, so it starts once the day's runs fall under the cap.
			if time.Since(state.CapNoticed) > 24*time.Hour {
				state.CapNoticed = time.Now()
				e.addEvent(mr, fmt.Sprintf("automatic agents paused: %d ran in the last day, the most config allows", v.Config.Agents.AutoPerDay), true)
			}
			continue
		}
		reason, _ := mr.Reason()
		_, err := e.startAgent(mr, true, reason)
		switch {
		case errors.Is(err, agent.ErrBusy), errors.Is(err, errProfilePending):
			continue
		case err != nil:
			state.Seen[mr.Key] = trigger
			e.addEvent(mr, "couldn't start an agent: "+err.Error(), true)
		default:
			state.Seen[mr.Key] = trigger
			e.addEvent(mr, "agent started: "+reason, false)
		}
	}
}

// autoRanWithin reports an automatic run on an MR within d.
func (e *Engine) autoRanWithin(key string, d time.Duration) bool {
	return slices.ContainsFunc(e.agents.Runs(), func(r agent.Run) bool {
		return r.Key == key && r.Auto && time.Since(r.StartedAt) < d
	})
}

// autoRunsToday counts agents heron started on its own in the last day.
func (e *Engine) autoRunsToday() int {
	n := 0
	for _, r := range e.agents.Runs() {
		if r.Auto && time.Since(r.StartedAt) < 24*time.Hour {
			n++
		}
	}
	return n
}

// botRounds counts automatic runs on bot feedback pushed for an MR in the last day.
func (e *Engine) botRounds(key string) int {
	n := 0
	for _, r := range e.agents.Runs() {
		if r.Key == key && r.Auto && r.ReReview && r.Status == agent.StatusPushed && time.Since(r.StartedAt) < 24*time.Hour {
			n++
		}
	}
	return n
}

func (e *Engine) addEvent(mr pilot.MR, text string, notify bool) {
	event := pilot.Event{At: time.Now(), Key: mr.Key, Ref: fmt.Sprintf("!%d", mr.IID), Title: mr.Title, WebURL: mr.WebURL, Text: text, Notify: notify}
	e.update(func(v *View) {
		v.Events = append([]pilot.Event{event}, v.Events...)
		if len(v.Events) > maxEvents {
			v.Events = v.Events[:maxEvents]
		}
	})
	_ = config.WriteJSON(eventsPath(), e.View().Events)
	if notify {
		desktopNotify(event.Ref+" "+text, mr.Title)
	}
}

// AutoActive reports whether agents start on their own right now.
func (e *Engine) AutoActive() bool { return e.View().AutoActive() }

func (v View) AutoActive() bool { return v.Config.Agents.AutoOn() && !v.State.AutoPaused }

func (e *Engine) ToggleAuto() {
	e.update(func(v *View) {
		v.State.AutoPaused = !v.State.AutoPaused
		_ = config.SaveState(v.State)
	})
}

func (e *Engine) ApproveRun(ctx context.Context, id string) error {
	err := e.agents.Approve(ctx, id)
	for _, r := range e.agents.Runs() {
		if r.ID != id || err != nil {
			continue
		}
		if r.ReReview && (r.Commits > 0 || r.Rebase) {
			e.markReviews(r.Key, true)
		}
	}
	e.RequestRefresh()
	return err
}

// afterPush is the MR as an approved run left it: answered threads wait on
// the reviewer, and new commits mean a new pipeline and no rebase or JS flag.
func afterPush(mr pilot.MR, run agent.Run) pilot.MR {
	if run.Report != nil {
		answered := map[string]bool{}
		for _, t := range run.Report.Threads {
			if strings.TrimSpace(t.Reply) != "" {
				answered[t.ID] = true
			}
		}
		var open []pilot.Thread
		waiting := slices.Clone(mr.Waiting)
		for _, t := range mr.Threads {
			if answered[t.ID] {
				waiting = append(waiting, t)
			} else {
				open = append(open, t)
			}
		}
		mr.Threads, mr.Waiting = append([]pilot.Thread{}, open...), waiting
	}
	if run.Commits > 0 || run.Rebase {
		if mr.Pipeline != nil {
			pipeline := *mr.Pipeline
			pipeline.Status = "pending"
			mr.Pipeline = &pipeline
		}
		mr.HasConflicts = false
		if mr.NeedsRebase() || mr.MergeStatus == "mergeable" {
			mr.MergeStatus = "checking"
		}
		checks := slices.Clone(mr.Checks)
		for i := range checks {
			checks[i].Flagged = false
		}
		mr.Checks = checks
	}
	return mr
}

// cleanupClosed removes heron's own worktrees once their MR is merged or closed.
func (e *Engine) cleanupClosed(ctx context.Context, view View) {
	open := map[string]bool{}
	for _, mr := range view.Snapshot.MRs {
		open[mr.Key] = true
	}
	e.agents.CleanupClosed(ctx, open, func(project string) string {
		if repo, ok := view.Config.Repos[project]; ok {
			return config.Expand(repo.Path)
		}
		return ""
	})
	e.spaces.CleanupClosed(open)
}

// worktreeOwners describes the worktrees heron itself uses, and which are busy.
func (e *Engine) worktreeOwners() sweep.Owners {
	owners := sweep.Owners{Names: map[string]string{}, Busy: map[string]bool{}}
	view := e.View()
	for _, r := range view.Runs {
		if r.Worktree == "" {
			continue
		}
		owners.Names[r.Worktree] = fmt.Sprintf("agent on !%d", r.IID)
		// Waiting on approval counts: its commits exist only in this worktree.
		if r.Status == agent.StatusWorking || r.Status == agent.StatusPushing || r.Status == agent.StatusNeedsYou {
			owners.Busy[r.Worktree] = true
		}
	}
	for _, s := range view.Spaces {
		if s.Worktree == "" {
			continue
		}
		owners.Names[s.Worktree] = "space: " + s.Label()
		owners.Busy[s.Worktree] = owners.Busy[s.Worktree] || s.Busy
	}
	return owners
}

// Worktrees lists every worktree of the configured repos for the sweep.
func (e *Engine) Worktrees(ctx context.Context) ([]sweep.Worktree, error) {
	return sweep.List(ctx, e.View().Config, e.client, e.worktreeOwners())
}

// RemoveWorktrees removes the given worktrees, skipping any that became busy.
// force allows losing uncommitted changes. It reports how many went.
func (e *Engine) RemoveWorktrees(ctx context.Context, trees []sweep.Worktree, force bool) (int, error) {
	busy := e.worktreeOwners().Busy
	cfg := e.View().Config
	removed := 0
	var errs []error
	for _, w := range trees {
		if busy[w.Path] {
			errs = append(errs, fmt.Errorf("%s: an agent is working in it", w.Path))
			continue
		}
		if err := sweep.Remove(ctx, cfg, w, force); err != nil {
			errs = append(errs, err)
			continue
		}
		e.agents.ForgetWorktree(w.Path)
		e.spaces.ForgetWorktree(w.Path)
		removed++
	}
	return removed, errors.Join(errs...)
}

// UndoRun rolls an automatically pushed rebase back.
func (e *Engine) UndoRun(ctx context.Context, id string) error {
	err := e.agents.Undo(ctx, id)
	e.RequestRefresh()
	return err
}

func (e *Engine) DiscardRun(ctx context.Context, id string) error {
	v := e.View()
	for _, r := range v.Runs {
		if repo, ok := v.Config.Repos[r.Project]; ok && r.ID == id {
			return e.agents.Discard(ctx, id, repo.Path)
		}
	}
	return errors.New("couldn't find that run's repo")
}

func (e *Engine) StopRun(id string) error { return e.agents.Stop(id) }

// spaceProfile is the account a space's agent runs as: the repo's, once it has one.
func (e *Engine) spaceProfile(repo string) (config.Config, config.Profile) {
	view := e.View()
	if repo == "" {
		return view.Config, view.ActiveProfile()
	}
	return view.Config, view.AgentProfile(repo)
}

func (e *Engine) spacesChanged() {
	var before map[string]space.Space
	e.update(func(v *View) {
		before = make(map[string]space.Space, len(v.Spaces))
		for _, s := range v.Spaces {
			before[s.ID] = s
		}
		v.Spaces = e.spaces.Spaces()
	})
	for _, s := range e.View().Spaces {
		old, ok := before[s.ID]
		if s.IsEpic() {
			for _, notice := range epicNotices(old, s) {
				desktopNotify(s.Epic, notice)
			}
			continue
		}
		if !ok || !old.Busy || s.Busy {
			continue
		}
		switch {
		case s.Error != "":
			desktopNotify("Space stopped", s.Label()+": "+s.Error)
		case s.State == space.StateShipped && s.FromMR():
			desktopNotify(fmt.Sprintf("Pushed to !%d", s.MRIID), s.Label())
			e.RequestRefresh()
		case s.State == space.StateShipped:
			desktopNotify(fmt.Sprintf("Opened !%d", s.MRIID), s.Label())
			e.RequestRefresh()
		case s.Ship != nil && s.Ship.Passed():
			desktopNotify("Checks pass", s.Label()+": press s to ship")
		case s.Ship != nil:
			desktopNotify("A pre-push check failed", s.Label())
		case s.State == space.StateReady:
			desktopNotify("Space ready to ship", s.Label())
		default:
			desktopNotify("Space needs you", s.Label())
		}
	}
}

func (e *Engine) NewSpace(text, repo string) (space.Space, error) { return e.spaces.New(text, repo) }

// AddRepo adds a local clone to config.toml so spaces and agents can use it.
func (e *Engine) AddRepo(ctx context.Context, path string) (string, error) {
	view := e.View()
	project, repo, err := space.DetectRepo(ctx, view.Config.GitLabHost, path)
	if err != nil {
		return "", err
	}
	if _, ok := view.Config.Repos[project]; ok {
		return project, nil
	}
	cfg := view.Config
	cfg.Repos = maps.Clone(cfg.Repos)
	cfg.Repos[project] = repo
	return project, e.SaveConfig(cfg)
}

func fetchOptions(cfg config.Config) pilot.Options {
	return pilot.Options{Checks: cfg.PilotChecks(), Bots: cfg.PilotBots()}
}

// SaveConfig writes the settings and applies them. Everything takes effect
// straight away except the GitLab host, which needs the daemon restarted.
func (e *Engine) SaveConfig(cfg config.Config) error {
	if strings.TrimSpace(cfg.GitLabHost) == "" {
		return errors.New("the GitLab host can't be empty")
	}
	if err := config.Save(cfg); err != nil {
		return err
	}
	saved, err := config.Load()
	if err != nil {
		return err
	}
	e.update(func(v *View) {
		v.Config = saved
		v.RepoExists = repoExists(saved)
	})
	e.RequestRefresh()
	return nil
}

func repoExists(cfg config.Config) map[string]bool {
	exists := map[string]bool{}
	for project, repo := range cfg.Repos {
		_, err := os.Stat(filepath.Join(config.Expand(repo.Path), ".git"))
		exists[project] = err == nil
	}
	return exists
}
func (e *Engine) SpaceSend(id, text string) error { return e.spaces.Send(id, text) }
func (e *Engine) SpaceCreate(id string) error     { return e.spaces.Create(id) }
func (e *Engine) SpacePark(id string) error       { return e.spaces.Park(id) }
func (e *Engine) SpacePrepare(id string) error    { return e.spaces.Prepare(id) }
func (e *Engine) SpaceSync(id string) error {
	err := e.spaces.Sync(id)
	e.requestEpics()
	return err
}

// SpaceFromMR sends an MR back to Dev: a space on its branch, to change and push again.
func (e *Engine) SpaceFromMR(ref string) (space.Space, error) {
	mr, err := e.Find(ref)
	if err != nil {
		return space.Space{}, err
	}
	if _, busy := e.View().ActiveRun(mr.Key); busy {
		return space.Space{}, fmt.Errorf("an agent is already on !%d; finish or discard its run first", mr.IID)
	}
	return e.spaces.FromMR(space.MRRef{
		Key: mr.Key, Project: mr.Project, Title: mr.Title, Branch: mr.SourceBranch, Target: mr.TargetBranch,
		WebURL: mr.WebURL, ProjectID: mr.ProjectID, IID: mr.IID,
	})
}

// OpenableWorktrees lists the user's own worktrees a space can open on:
// not heron's, not a main checkout or base branch, newest first.
func (e *Engine) OpenableWorktrees(ctx context.Context) ([]sweep.Worktree, error) {
	trees, err := sweep.Local(ctx, e.View().Config, e.worktreeOwners())
	var out []sweep.Worktree
	for _, w := range trees {
		if !w.Missing && w.Owner == "" && (w.Kept == "" || w.Kept == "on your keep list") {
			out = append(out, w)
		}
	}
	return out, err
}

// SpaceAdopt opens a space on one of the user's worktrees. When its branch has
// an open MR, the space works on that MR.
func (e *Engine) SpaceAdopt(ctx context.Context, path string) (space.Space, error) {
	trees, _ := e.OpenableWorktrees(ctx)
	i := slices.IndexFunc(trees, func(w sweep.Worktree) bool { return w.Path == path })
	if i < 0 {
		return space.Space{}, fmt.Errorf("%s isn't a worktree a space can open", path)
	}
	w := trees[i]
	ref := space.WorktreeRef{Repo: w.Repo, Path: w.Path, Branch: w.Branch, Remote: w.Remote}
	if projectID, err := e.client.ProjectID(ctx, w.Repo); err == nil {
		if mr, err := e.client.LatestMRForBranch(ctx, projectID, w.Remote); err == nil && mr != nil && mr.State == "opened" {
			key := fmt.Sprintf("%d-%d", projectID, mr.IID)
			if _, busy := e.View().ActiveRun(key); busy {
				return space.Space{}, fmt.Errorf("an agent is already on !%d; finish or discard its run first", mr.IID)
			}
			ref.MR = &space.MRRef{Key: key, Project: w.Repo, Title: mr.Title, Branch: w.Remote, Target: mr.TargetBranch,
				WebURL: mr.WebURL, ProjectID: projectID, IID: mr.IID}
		}
	}
	return e.spaces.Adopt(ref)
}

func (e *Engine) SpaceShip(id string, opts space.ShipOptions) error {
	return e.spaces.Ship(id, opts)
}
func (e *Engine) SpaceStop(id string) error    { return e.spaces.Stop(id) }
func (e *Engine) SpaceDiscard(id string) error { return e.spaces.Discard(id) }
func (e *Engine) SpaceDiff(ctx context.Context, id string) (string, error) {
	return e.spaces.Diff(ctx, id)
}

func (e *Engine) RunDiff(ctx context.Context, id string) (string, error) {
	return e.agents.Diff(ctx, id)
}

// SetDraft marks an MR as draft or ready for review. MR titles are stored without
// their "Draft:" prefix, so the prefix is the whole difference.
func (e *Engine) SetDraft(ctx context.Context, ref string, draft bool) (pilot.MR, error) {
	mr, err := e.Find(ref)
	if err != nil {
		return mr, err
	}
	title := mr.Title
	if draft {
		title = "Draft: " + title
	}
	before, _ := e.editMR(mr.Key, func(m *pilot.MR) bool {
		m.Draft = draft
		m.MergeStatus = map[bool]string{true: "draft_status", false: "checking"}[draft]
		return true
	})
	if err := e.client.SetTitle(ctx, mr.ProjectID, mr.IID, title); err != nil {
		e.restoreMR(before)
		return mr, err
	}
	e.RequestRefresh()
	return mr, nil
}

// RequestReviews asks every configured review bot to review an MR again.
func (e *Engine) RequestReviews(ctx context.Context, ref string) (pilot.MR, error) {
	mr, err := e.Find(ref)
	if err != nil {
		return mr, err
	}
	cfg := e.View().Config
	if len(cfg.ReviewBots) == 0 {
		return mr, errors.New("no review bots are set up; add one in settings (,)")
	}
	e.markReviews(mr.Key, true)
	if err := requestBotReviews(ctx, e.client, cfg.ReviewBots, mr.ProjectID, mr.IID); err != nil {
		e.markReviews(mr.Key, false)
		return mr, err
	}
	e.addEvent(mr, "asked "+cfg.BotNames()+" for a review", false)
	return mr, nil
}

func requestBotReviews(ctx context.Context, client forge.Forge, bots []config.ReviewBot, projectID, iid int) error {
	var errs []error
	for _, bot := range bots {
		if err := client.RequestBotReview(ctx, projectID, iid, bot.User, bot.Mention); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", bot.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) markReviews(key string, requested bool) {
	e.update(func(v *View) {
		next := maps.Clone(v.ReviewsRequested)
		if next == nil {
			next = map[string]time.Time{}
		}
		if requested {
			next[key] = time.Now()
		} else {
			delete(next, key)
		}
		v.ReviewsRequested = next
	})
}

const reviewWait = 45 * time.Minute

// settleReviews clears requests a bot has answered with a newer score, or that timed out.
func settleReviews(requested map[string]time.Time, snap pilot.Snapshot) map[string]time.Time {
	next := map[string]time.Time{}
	for _, mr := range snap.MRs {
		at, ok := requested[mr.Key]
		answered := slices.ContainsFunc(mr.Scores, func(s pilot.BotScore) bool { return s.At.After(at) })
		if !ok || time.Since(at) > reviewWait || answered {
			continue
		}
		next[mr.Key] = at
	}
	return next
}

// SetActiveProfile makes a profile the default for agents.
func (e *Engine) SetActiveProfile(id string) {
	e.update(func(v *View) {
		v.State.ActiveProfile = v.Config.Profile(id).ID
		_ = config.SaveState(v.State)
	})
}

func (e *Engine) MarkAccountsSeen() {
	e.update(func(v *View) {
		v.State.SeenAccounts = true
		_ = config.SaveState(v.State)
	})
}

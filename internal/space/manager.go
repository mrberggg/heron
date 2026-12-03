package space

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/forge"
)

const (
	maxBusy     = 3
	maxActivity = 60
)

// Agents may edit and commit in their worktree; publishing stays with heron.
var deniedTools = []string{"Bash(git push*)", "Bash(git reset --hard*)", "Bash(glab*)", "Bash(gh *)", "Bash(curl*)"}

// Planning reads only.
var planDenied = append([]string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, deniedTools...)

var ErrBusy = errors.New("three spaces are already working; wait for one to finish")

var errEpicChat = errors.New("an epic talks through its Claude session: press enter to jump in")

// Resolver gives the current config and the Claude profile to run a space's
// agent under; repo is empty while the space hasn't picked one.
type Resolver func(repo string) (config.Config, config.Profile)

type Manager struct {
	ctx      context.Context
	client   forge.Forge
	coder    coder.Coder
	resolve  Resolver
	onChange func()
	mu       sync.Mutex
	spaces   map[string]*Space
	procs    map[string]*exec.Cmd
	// partMRs are the MRs the last epic refresh saw.
	partMRs []PartMR
}

func spacesDir() string { return filepath.Join(config.DataDir(), "spaces") }

func scratchDir(id string) string { return filepath.Join(spacesDir(), id) }

// SessionDir is where a space's current Claude session runs, for resuming it by hand.
func SessionDir(s Space) string {
	if s.Created() {
		return s.Worktree
	}
	return scratchDir(s.ID)
}

// Session is the space's current Claude session, empty before its first turn there.
func (s Space) Session() string {
	if s.Created() {
		return s.WorkSession
	}
	return s.PlanSession
}

func worktreesDir() string { return filepath.Join(config.DataDir(), "worktrees") }

// NewManager loads saved spaces. A turn that was running when heron exited is
// marked so the user knows to nudge it.
func NewManager(ctx context.Context, client forge.Forge, cd coder.Coder, resolve Resolver, onChange func()) *Manager {
	m := &Manager{ctx: ctx, client: client, coder: cd, resolve: resolve, onChange: onChange, spaces: map[string]*Space{}, procs: map[string]*exec.Cmd{}}
	entries, _ := os.ReadDir(spacesDir())
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(spacesDir(), e.Name()))
		var s Space
		if err != nil || json.Unmarshal(raw, &s) != nil {
			continue
		}
		if s.Busy {
			s.Busy, s.Shipping, s.Error = false, "", "heron stopped during this turn; send a message to continue"
		}
		m.spaces[s.ID] = &s
	}
	return m
}

func (m *Manager) Spaces() []Space {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Space, 0, len(m.spaces))
	for _, s := range m.spaces {
		out = append(out, clone(*s))
	}
	slices.SortFunc(out, func(a, b Space) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

func clone(s Space) Space {
	s.Messages = slices.Clone(s.Messages)
	s.Activity = slices.Clone(s.Activity)
	s.Plan = slices.Clone(s.Plan)
	s.Files = slices.Clone(s.Files)
	return s
}

func (m *Manager) get(id string) (Space, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.spaces[id]
	if !ok {
		return Space{}, false
	}
	return clone(*s), true
}

func (m *Manager) change(id string, edit func(s *Space)) {
	m.mu.Lock()
	s, ok := m.spaces[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	edit(s)
	s.UpdatedAt = time.Now()
	saved := clone(*s)
	m.mu.Unlock()
	_ = config.WriteJSON(filepath.Join(spacesDir(), id+".json"), saved)
	m.onChange()
}

func (m *Manager) activity(id, line string) {
	m.change(id, func(s *Space) {
		s.Activity = append(s.Activity, line)
		if len(s.Activity) > maxActivity {
			s.Activity = s.Activity[len(s.Activity)-maxActivity:]
		}
	})
}

func (m *Manager) busyCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.spaces {
		if s.Busy {
			n++
		}
	}
	return n
}

// New starts a space from the user's first message; repo is the one the
// user picked, or empty to let the agent choose.
func (m *Manager) New(text, repo string) (Space, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Space{}, errors.New("say what the space is for: a Jira key or a description")
	}
	if m.busyCount() >= maxBusy {
		return Space{}, ErrBusy
	}
	cfg, profile := m.resolve(repo)
	now := time.Now()
	s := &Space{
		ID:        fmt.Sprintf("s%d", now.UnixNano()),
		Profile:   profile.ID,
		State:     StateChat,
		Messages:  []Message{{Who: WhoYou, Text: text, At: now}},
		Activity:  []string{},
		Plan:      []Step{},
		CreatedAt: now,
	}
	if r, ok := cfg.Repos[repo]; ok {
		s.Repo, s.Base = repo, r.BaseBranch()
	}
	m.mu.Lock()
	m.spaces[s.ID] = s
	m.mu.Unlock()
	m.change(s.ID, func(s *Space) { s.Busy = true })
	go m.turn(s.ID, text)
	return clone(*s), nil
}

// Send adds the user's message and runs the next turn: planning before the
// worktree exists, building after.
func (m *Manager) Send(id, text string) error {
	text = strings.TrimSpace(text)
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.IsEpic():
		return errEpicChat
	case text == "":
		return errors.New("nothing to send")
	case s.Busy:
		return errors.New("the agent is still working; wait for it, or stop it first")
	case m.busyCount() >= maxBusy:
		return ErrBusy
	}
	m.change(id, func(s *Space) {
		s.Messages = append(s.Messages, Message{Who: WhoYou, Text: text, At: time.Now()})
		s.Busy, s.Error, s.Suggestion, s.Ship = true, "", "", nil
		s.unpark()
		if s.Created() {
			s.State = StateWorking
		}
	})
	go m.turn(id, text)
	return nil
}

func (m *Manager) turn(id, text string) {
	s, _ := m.get(id)
	started := time.Now()
	var cost float64
	var err error
	if s.Created() {
		cost, err = m.workTurn(s, text)
	} else {
		cost, err = m.planTurn(s, text)
	}
	m.change(id, func(s *Space) {
		s.Busy = false
		s.CostUSD += cost
		s.Active += time.Since(started)
		if err != nil {
			s.Error = err.Error()
			if s.Created() {
				s.State = StateNeedsYou
			}
		}
	})
}

func (m *Manager) run(id string, opts coder.RunOptions) (coder.RunResult, error) {
	started := false
	opts.OnLog = func(line string) { m.activity(id, line) }
	opts.OnStart = func(cmd *exec.Cmd) {
		m.mu.Lock()
		m.procs[id], started = cmd, true
		m.mu.Unlock()
	}
	result, err := m.coder.Run(m.ctx, opts)
	m.mu.Lock()
	_, running := m.procs[id]
	delete(m.procs, id)
	m.mu.Unlock()
	if started && !running {
		return result, errors.New("stopped")
	}
	return result, err
}

func (m *Manager) planTurn(s Space, text string) (float64, error) {
	cfg, profile := m.resolve(s.Repo)
	dir := scratchDir(s.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	var repos, dirs []string
	for project, repo := range cfg.Repos {
		repos = append(repos, project)
		dirs = append(dirs, config.Expand(repo.Path))
	}
	slices.Sort(repos)
	prompt := text
	if s.PlanSession == "" {
		prompt = planPrompt(cfg, profile, s.Repo, text)
	}
	result, err := m.run(s.ID, coder.RunOptions{
		Profile: profile, Dir: dir, Prompt: prompt, Schema: planSchema(repos),
		Resume: s.PlanSession, AddDirs: dirs, Denied: planDenied,
	})
	m.change(s.ID, func(s *Space) {
		if result.SessionID != "" {
			s.PlanSession = result.SessionID
		}
	})
	if err != nil {
		return result.CostUSD, err
	}
	var plan planResult
	if err := json.Unmarshal(result.Output, &plan); err != nil {
		return result.CostUSD, fmt.Errorf("reading the plan: %w", err)
	}
	m.change(s.ID, func(s *Space) {
		s.Messages = append(s.Messages, Message{Who: WhoAgent, Text: plan.Reply, At: time.Now()})
		s.Title, s.Ticket, s.PlanReady = plan.Title, plan.Ticket, plan.Ready
		if repo, ok := cfg.Repos[plan.Repo]; ok {
			s.Repo, s.Base = plan.Repo, repo.BaseBranch()
		}
		if plan.Branch != "" {
			s.Branch = plan.Branch
		}
		s.Plan = s.Plan[:0]
		for _, step := range plan.Plan {
			s.Plan = append(s.Plan, Step{Step: step})
		}
	})
	return result.CostUSD, nil
}

func (m *Manager) workTurn(s Space, text string) (float64, error) {
	cfg, profile := m.resolve(s.Repo)
	prompt := text
	if s.WorkSession == "" {
		prompt = workPrompt(s, cfg, profile)
	}
	result, err := m.run(s.ID, coder.RunOptions{
		Profile: profile, Dir: s.Worktree, Prompt: prompt, Schema: workSchema,
		Resume: s.WorkSession, Denied: deniedTools,
	})
	commits, files := summarize(m.ctx, s.Worktree, s.BaseSHA)
	m.change(s.ID, func(s *Space) {
		if result.SessionID != "" {
			s.WorkSession = result.SessionID
		}
		s.Commits, s.Files = commits, files
	})
	if err != nil {
		return result.CostUSD, err
	}
	var work workResult
	if err := json.Unmarshal(result.Output, &work); err != nil {
		return result.CostUSD, fmt.Errorf("reading the agent's report: %w", err)
	}
	m.change(s.ID, func(s *Space) {
		s.Messages = append(s.Messages, Message{Who: WhoAgent, Text: work.Reply, At: time.Now()})
		if len(work.Plan) > 0 {
			s.Plan = work.Plan
		}
		s.State, s.Suggestion = StateReady, ""
		if work.Status == "question" {
			s.State, s.Suggestion = StateNeedsYou, work.Suggestion
		}
	})
	return result.CostUSD, nil
}

// Prepare runs the repo's pre-push checks in the space's session and drafts the MR.
func (m *Manager) Prepare(id string) error {
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.State != StateReady || s.Busy:
		return errors.New("the space isn't done yet")
	case m.busyCount() >= maxBusy:
		return ErrBusy
	}
	m.change(id, func(s *Space) { s.Busy, s.Shipping, s.Error, s.Ship = true, "checks", "", nil })
	go func() {
		started := time.Now()
		_, profile := m.resolve(s.Repo)
		result, err := m.run(id, coder.RunOptions{
			Profile: profile, Dir: s.Worktree, Prompt: prepPrompt, Schema: prepSchema,
			Resume: s.WorkSession, Denied: deniedTools,
		})
		var prep ShipPrep
		if err == nil {
			err = json.Unmarshal(result.Output, &prep)
		}
		commits, files := summarize(m.ctx, s.Worktree, s.BaseSHA)
		m.change(id, func(s *Space) {
			s.Busy, s.Shipping = false, ""
			s.CostUSD += result.CostUSD
			s.Active += time.Since(started)
			s.Commits, s.Files = commits, files
			if result.SessionID != "" {
				s.WorkSession = result.SessionID
			}
			if err != nil {
				s.Error = err.Error()
				return
			}
			s.Ship = &prep
		})
	}()
	return nil
}

type ShipOptions struct {
	Title          string `json:"title"`
	Draft          bool   `json:"draft"`
	Reviews        bool   `json:"reviews"`
	RemoveWorktree bool   `json:"removeWorktree"`
}

// Ship pushes the branch, opens the MR and, as asked, requests bot reviews and
// removes the worktree. The push is a plain one: it fails rather than
// overwrite a branch that already exists on GitLab.
func (m *Manager) Ship(id string, opts ShipOptions) error {
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.State != StateReady || s.Busy:
		return errors.New("the space isn't ready to ship")
	case s.Ship == nil:
		return errors.New("run the pre-push checks first")
	case !s.Ship.Passed():
		return errors.New("a pre-push check failed; ask the agent to fix it first")
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = s.Ship.Title
	}
	if opts.Draft {
		title = "Draft: " + title
	}
	m.change(id, func(s *Space) { s.Busy, s.Shipping, s.Error = true, "push", "" })
	go func() {
		head, _ := git(m.ctx, s.Worktree, "rev-parse", "HEAD")
		pushedSHA := strings.TrimSpace(head)
		mr, err := m.ship(s, title, opts)
		m.change(id, func(s *Space) {
			s.Busy, s.Shipping = false, ""
			if err != nil {
				s.Error = err.Error()
				return
			}
			s.State, s.MRURL, s.MRIID, s.PushedSHA = StateShipped, mr.WebURL, mr.IID, pushedSHA
			if s.MRKey == "" {
				s.MRKey, s.ProjectID = fmt.Sprintf("%d-%d", mr.ProjectID, mr.IID), mr.ProjectID
			}
			if opts.RemoveWorktree {
				s.Worktree = ""
			}
		})
	}()
	return nil
}

func (m *Manager) ship(s Space, title string, opts ShipOptions) (forge.MergeRequest, error) {
	ctx := m.ctx
	if dirty, err := git(ctx, s.Worktree, "status", "--porcelain"); err != nil || strings.TrimSpace(dirty) != "" {
		return forge.MergeRequest{}, errors.New("the worktree has uncommitted changes; ask the agent to commit or drop them")
	}
	m.activity(s.ID, "Pushing "+s.Branch)
	if _, err := git(ctx, s.Worktree, "push", "origin", s.local()+":refs/heads/"+s.Branch); err != nil {
		return forge.MergeRequest{}, err
	}
	if s.FromMR() {
		if s.Undraft && !opts.Draft {
			if err := m.client.SetTitle(ctx, s.ProjectID, s.MRIID, s.Title); err != nil {
				return forge.MergeRequest{}, fmt.Errorf("pushed, but marking !%d ready failed: %w", s.MRIID, err)
			}
		}
		if opts.Reviews && !opts.Draft {
			m.requestReviews(s, s.ProjectID, s.MRIID)
		}
		if opts.RemoveWorktree {
			m.removeWorktree(s)
		}
		return forge.MergeRequest{IID: s.MRIID, WebURL: s.MRURL}, nil
	}
	projectID, err := m.client.ProjectID(ctx, s.Repo)
	if err != nil {
		return forge.MergeRequest{}, fmt.Errorf("pushed, but couldn't find %s on GitLab: %w", s.Repo, err)
	}
	me, _ := m.client.CurrentUser(ctx)
	m.activity(s.ID, "Opening the MR")
	mr, err := m.client.CreateMergeRequest(ctx, projectID, forge.NewMergeRequest{
		SourceBranch: s.Branch, TargetBranch: s.Base, Title: title, Description: s.Ship.Description + s.EpicNote,
		AssigneeID: me.ID, RemoveSourceBranch: true,
	})
	if err != nil {
		return mr, fmt.Errorf("pushed %s, but opening the MR failed: %w", s.Branch, err)
	}
	if opts.Reviews && !opts.Draft {
		m.requestReviews(s, projectID, mr.IID)
	}
	if opts.RemoveWorktree {
		m.removeWorktree(s)
	}
	return mr, nil
}

func (m *Manager) requestReviews(s Space, projectID, iid int) {
	cfg, _ := m.resolve(s.Repo)
	for _, bot := range cfg.ReviewBots {
		if err := m.client.RequestBotReview(m.ctx, projectID, iid, bot.User, bot.Mention); err != nil {
			m.activity(s.ID, fmt.Sprintf("Couldn't ask %s for a review: %s", bot.Name, err))
		}
	}
}

func (m *Manager) removeWorktree(s Space) {
	if s.Adopted {
		return
	}
	cfg, _ := m.resolve(s.Repo)
	repo := config.Expand(cfg.Repos[s.Repo].Path)
	if _, err := git(m.ctx, repo, "worktree", "remove", "--force", s.Worktree); err != nil {
		_ = os.RemoveAll(s.Worktree)
		_, _ = git(m.ctx, repo, "worktree", "prune")
	}
	if s.local() != "" {
		_, _ = git(m.ctx, repo, "branch", "-D", s.local())
	}
}

// MRRef is the existing MR a space is sent back to work on.
type MRRef struct {
	Key, Project, Title, Branch, Target, WebURL string
	ProjectID, IID                              int
}

var ticketKey = regexp.MustCompile(`[A-Z][A-Z0-9]+-\d+`)

// FromMR opens a space on an existing MR's branch, or returns the one already open.
func (m *Manager) FromMR(mr MRRef) (Space, error) {
	for _, s := range m.Spaces() {
		if s.MRKey == mr.Key && s.State != StateShipped {
			return s, nil
		}
	}
	cfg, profile := m.resolve(mr.Project)
	repo, ok := cfg.Repos[mr.Project]
	if !ok {
		return Space{}, fmt.Errorf("%s has no local clone in config.toml", mr.Project)
	}
	local := "space/" + mr.Branch
	worktree := filepath.Join(worktreesDir(), filepath.Base(mr.Project), "space-"+strings.ReplaceAll(mr.Branch, "/", "-"))
	sha, err := checkoutBranch(m.ctx, config.Expand(repo.Path), worktree, local, mr.Branch)
	if err != nil {
		return Space{}, err
	}
	now := time.Now()
	s := &Space{
		ID: fmt.Sprintf("s%d", now.UnixNano()), Title: mr.Title, Ticket: ticketKey.FindString(mr.Title + " " + mr.Branch),
		Repo: mr.Project, Base: mr.Target, Branch: mr.Branch, LocalBranch: local, Profile: profile.ID,
		State: StateNeedsYou, Worktree: worktree, BaseSHA: sha,
		MRKey: mr.Key, ProjectID: mr.ProjectID, MRIID: mr.IID, MRURL: mr.WebURL,
		Messages: []Message{}, Activity: []string{}, Plan: []Step{}, CreatedAt: now,
	}
	m.mu.Lock()
	m.spaces[s.ID] = s
	m.mu.Unlock()
	m.change(s.ID, func(*Space) {})
	return clone(*s), nil
}

// WorktreeRef is an existing worktree a space opens on. MR is set when its
// branch has an open MR, so shipping pushes to it.
type WorktreeRef struct {
	Repo, Path, Branch, Remote string
	MR                         *MRRef
}

// Adopt opens a space on a worktree the user already has, or returns the one
// already open on it.
func (m *Manager) Adopt(ref WorktreeRef) (Space, error) {
	for _, s := range m.Spaces() {
		if s.Worktree == ref.Path && s.State != StateShipped {
			return s, nil
		}
	}
	cfg, profile := m.resolve(ref.Repo)
	repo, ok := cfg.Repos[ref.Repo]
	if !ok {
		return Space{}, fmt.Errorf("%s has no local clone in config.toml", ref.Repo)
	}
	base := repo.BaseBranch()
	if ref.MR != nil {
		base = ref.MR.Target
	}
	sha, err := git(m.ctx, ref.Path, "merge-base", "HEAD", "origin/"+base)
	if err != nil {
		return Space{}, fmt.Errorf("%s doesn't share history with origin/%s: %w", ref.Branch, base, err)
	}
	now := time.Now()
	s := &Space{
		ID: fmt.Sprintf("s%d", now.UnixNano()), Title: ref.Remote, Ticket: ticketKey.FindString(ref.Remote),
		Repo: ref.Repo, Base: base, Branch: ref.Remote, Profile: profile.ID, State: StateNeedsYou,
		Worktree: ref.Path, BaseSHA: strings.TrimSpace(sha), Adopted: true,
		Messages: []Message{}, Activity: []string{}, Plan: []Step{}, CreatedAt: now,
	}
	if ref.Branch != ref.Remote {
		s.LocalBranch = ref.Branch
	}
	if mr := ref.MR; mr != nil {
		s.Title, s.Ticket = mr.Title, ticketKey.FindString(mr.Title+" "+ref.Remote)
		s.MRKey, s.ProjectID, s.MRIID, s.MRURL = mr.Key, mr.ProjectID, mr.IID, mr.WebURL
	}
	s.Commits, s.Files = summarize(m.ctx, s.Worktree, s.BaseSHA)
	s.WorkSession, _ = m.coder.LatestSession(profile, ref.Path)
	if s.WorkSession != "" {
		history := m.coder.History(profile, ref.Path, s.WorkSession, time.Time{})
		s.Messages = imported(history[max(0, len(history)-importedTurns):])
	}
	m.mu.Lock()
	m.spaces[s.ID] = s
	m.mu.Unlock()
	m.change(s.ID, func(*Space) {})
	return clone(*s), nil
}

// Create makes the worktree off the repo's base branch and starts building the plan.
func (m *Manager) Create(id string) error {
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.Created():
		return errors.New("this space already has a worktree")
	case s.Busy:
		return errors.New("wait for the agent to answer first")
	case s.Repo == "" || s.Branch == "" || len(s.Plan) == 0:
		return errors.New("no plan yet: the agent still needs a repo, a branch name and a plan")
	case m.busyCount() >= maxBusy:
		return ErrBusy
	}
	cfg, _ := m.resolve(s.Repo)
	repo, ok := cfg.Repos[s.Repo]
	if !ok {
		return fmt.Errorf("%s has no local clone in config.toml", s.Repo)
	}
	worktree := filepath.Join(worktreesDir(), filepath.Base(s.Repo), s.Branch)
	m.change(id, func(s *Space) { s.Busy, s.Error, s.State = true, "", StateWorking })
	m.activity(id, "Creating the worktree off "+s.Base)
	go func() {
		sha, err := addWorktree(m.ctx, config.Expand(repo.Path), worktree, s.Branch, s.Base)
		if err != nil {
			m.change(id, func(s *Space) { s.Busy, s.Error, s.State = false, err.Error(), StateChat })
			return
		}
		m.change(id, func(s *Space) { s.Worktree, s.BaseSHA = worktree, sha })
		m.turn(id, "")
	}()
	return nil
}

// Park sets a space aside, or brings a parked one back. A parked space keeps
// its worktree and its chat.
func (m *Manager) Park(id string) error {
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.IsEpic():
		return errors.New("an epic parks itself once its conversation goes quiet")
	case s.Busy:
		return errors.New("wait for the agent to answer first")
	case s.State == StateShipped:
		return errors.New("this space is already shipped")
	}
	m.change(id, func(s *Space) {
		if s.State == StateParked {
			s.unpark()
			return
		}
		s.ParkedFrom, s.State = s.State, StateParked
	})
	return nil
}

// ParkIdle parks spaces that haven't changed in a week, so the Dev board
// shows what's live. Parking isn't a change, so each keeps its UpdatedAt.
func (m *Manager) ParkIdle(now time.Time, idleAfter time.Duration) {
	parked := false
	m.mu.Lock()
	var saves []Space
	for _, s := range m.spaces {
		if s.Busy || s.IsEpic() || s.State == StateParked || s.State == StateShipped || now.Sub(s.UpdatedAt) < idleAfter {
			continue
		}
		s.ParkedFrom, s.State, s.IdleParked = s.State, StateParked, true
		saves = append(saves, clone(*s))
		parked = true
	}
	m.mu.Unlock()
	for _, s := range saves {
		_ = config.WriteJSON(filepath.Join(spacesDir(), s.ID+".json"), s)
	}
	if parked {
		m.onChange()
	}
}

func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	cmd := m.procs[id]
	delete(m.procs, id)
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return errors.New("that space's agent isn't running")
	}
	return coder.Kill(cmd)
}

// Discard deletes the space, its worktree and its local branch. Nothing was
// pushed. An adopted worktree stays where it is.
func (m *Manager) Discard(id string) error {
	s, ok := m.get(id)
	switch {
	case !ok:
		return errors.New("unknown space")
	case s.Busy:
		return errors.New("stop the agent first")
	}
	if s.IsEpic() {
		if err := m.removeHome(s); err != nil {
			return err
		}
	} else if s.Created() && !s.Adopted {
		m.removeWorktree(s)
	}
	m.forget(id)
	return nil
}

// CleanupClosed finishes spaces whose MR is no longer open: the worktree goes
// when nothing in it is uncommitted or unpushed, and the space with it.
func (m *Manager) CleanupClosed(open map[string]bool) {
	for _, s := range m.Spaces() {
		if s.MRKey == "" || open[s.MRKey] || s.Busy || !m.closed(s.ProjectID, s.MRIID) {
			continue
		}
		if s.Created() && !s.Adopted {
			if _, err := os.Stat(s.Worktree); err == nil {
				status, statusErr := git(m.ctx, s.Worktree, "status", "--porcelain")
				head, headErr := git(m.ctx, s.Worktree, "rev-parse", "HEAD")
				head = strings.TrimSpace(head)
				if statusErr != nil || headErr != nil || strings.TrimSpace(status) != "" || head != s.BaseSHA && head != s.PushedSHA {
					continue
				}
				m.removeWorktree(s)
			}
		}
		m.forget(s.ID)
	}
}

// closed asks the forge, since an MR missing from the snapshot may only be
// new, or someone else's.
func (m *Manager) closed(projectID, iid int) bool {
	if m.client == nil {
		return false
	}
	mr, err := m.client.MergeRequest(m.ctx, projectID, iid)
	return err == nil && (mr.State == "merged" || mr.State == "closed")
}

// ForgetWorktree drops the space whose worktree the sweep removed.
func (m *Manager) ForgetWorktree(worktree string) {
	for _, s := range m.Spaces() {
		if s.Worktree == worktree && !s.Busy {
			m.forget(s.ID)
		}
	}
}

func (m *Manager) forget(id string) {
	m.mu.Lock()
	delete(m.spaces, id)
	m.mu.Unlock()
	_ = os.Remove(filepath.Join(spacesDir(), id+".json"))
	_ = os.RemoveAll(scratchDir(id))
	m.onChange()
}

// importedTurns is how much of a hand-run session an adopted space shows.
const importedTurns = 6

func imported(history []coder.Message) []Message {
	out := []Message{}
	for _, h := range history {
		who := WhoAgent
		if h.FromUser {
			who = WhoYou
		}
		out = append(out, Message{Who: who, Text: h.Text, At: h.At, Imported: true})
	}
	return out
}

// Sync catches up after the user worked in the space by hand: what they said
// in the session goes into the chat, and the worktree is reread. When the
// space's session has nothing new, resuming may have forked it, so a newer
// hand-run session becomes the space's. A change to the commits or files drops the checks, so shipping
// runs them again.
func (m *Manager) Sync(id string) error {
	s, ok := m.get(id)
	if !ok {
		return nil
	}
	_, profile := m.resolve(s.Repo)
	dir := SessionDir(s)
	var since time.Time
	if n := len(s.Messages); n > 0 {
		since = s.Messages[n-1].At
	}
	session := s.Session()
	var added []Message
	if session != "" {
		added = imported(m.coder.History(profile, dir, session, since))
	}
	if latest, at := m.coder.LatestSession(profile, dir); len(added) == 0 && latest != "" && latest != session && at.After(since) {
		session, added = latest, imported(m.coder.History(profile, dir, latest, since))
	}
	var commits int
	var files []FileChange
	if s.Created() {
		commits, files = summarize(m.ctx, s.Worktree, s.BaseSHA)
	}
	m.change(id, func(s *Space) {
		if len(added) > 0 {
			s.Messages = append(s.Messages, added...)
			if s.Created() {
				s.WorkSession = session
			} else {
				s.PlanSession = session
			}
		}
		if !s.Created() {
			return
		}
		if commits != s.Commits || !slices.Equal(files, s.Files) {
			s.Ship = nil
		}
		s.Commits, s.Files = commits, files
	})
	return nil
}

// Diff is everything the space changed since it branched, committed or not.
func (m *Manager) Diff(ctx context.Context, id string) (string, error) {
	s, ok := m.get(id)
	if !ok || !s.Created() {
		return "", errors.New("this space has no worktree yet")
	}
	return git(ctx, s.Worktree, "diff", s.BaseSHA)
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

// addWorktree creates branch at origin/base in a new worktree and returns its commit.
// The explicit refspec updates origin/base even in bare-repo clones.
func addWorktree(ctx context.Context, repo, worktree, branch, base string) (string, error) {
	if _, err := git(ctx, repo, "fetch", "origin", fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", base, base)); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		return "", err
	}
	if _, err := git(ctx, repo, "worktree", "add", "--no-track", "-b", branch, worktree, "origin/"+base); err != nil {
		return "", err
	}
	sha, err := git(ctx, worktree, "rev-parse", "HEAD")
	return strings.TrimSpace(sha), err
}

// checkoutBranch puts an existing remote branch in a new worktree on its own
// local branch, and returns the commit it starts from.
func checkoutBranch(ctx context.Context, repo, worktree, local, branch string) (string, error) {
	if _, err := git(ctx, repo, "fetch", "origin", fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", branch, branch)); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		return "", err
	}
	// A local branch left from before may hold commits that were never
	// pushed: keep it when origin is already in it, refuse when they've split.
	args := []string{"worktree", "add", "--no-track", "-B", local, worktree, "origin/" + branch}
	if _, err := git(ctx, repo, "rev-parse", "--verify", "refs/heads/"+local); err == nil {
		if _, err := git(ctx, repo, "merge-base", "--is-ancestor", "origin/"+branch, local); err != nil {
			return "", fmt.Errorf("%s has commits that aren't on %s; merge or delete it first", local, branch)
		}
		args = []string{"worktree", "add", worktree, local}
	}
	if _, err := git(ctx, repo, args...); err != nil {
		return "", err
	}
	sha, err := git(ctx, worktree, "rev-parse", "HEAD")
	return strings.TrimSpace(sha), err
}

// summarize counts commits since base and the files changed, including uncommitted work.
func summarize(ctx context.Context, worktree, base string) (int, []FileChange) {
	count, _ := git(ctx, worktree, "rev-list", "--count", base+"..HEAD")
	commits, _ := strconv.Atoi(strings.TrimSpace(count))
	numstat, _ := git(ctx, worktree, "diff", "--numstat", base)
	var files []FileChange
	for _, row := range strings.Split(strings.TrimSpace(numstat), "\n") {
		fields := strings.Fields(row)
		if len(fields) < 3 {
			continue
		}
		added, _ := strconv.Atoi(fields[0])
		removed, _ := strconv.Atoi(fields[1])
		files = append(files, FileChange{Path: fields[2], Added: added, Removed: removed})
	}
	return commits, files
}

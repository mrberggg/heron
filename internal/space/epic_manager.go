package space

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/config"
)

// NewEpic starts an epic from its key (a ticket, or a short name when there's
// none), an optional title after it, and the repo its home goes in. The home
// is a detached checkout of the base: the epic's conversation runs there with
// the repo's own instructions and skills, and it never gets an MR.
func (m *Manager) NewEpic(text, repo string) (Space, error) {
	key, title, _ := strings.Cut(strings.TrimSpace(text), " ")
	title = strings.TrimSpace(title)
	switch {
	case key == "":
		return Space{}, errors.New("type the epic's key, or a short name if it has no ticket")
	case !epicKey.MatchString(key):
		return Space{}, fmt.Errorf("%q can't start branch names: use letters, digits and dashes", key)
	}
	for _, s := range m.Spaces() {
		if strings.EqualFold(s.Epic, key) {
			return s, nil
		}
	}
	cfg, profile := m.resolve(repo)
	r, ok := cfg.Repos[repo]
	if !ok {
		return Space{}, fmt.Errorf("%s has no local clone in config.toml", repo)
	}
	clonePath, base := config.Expand(r.Path), r.BaseBranch()
	home := filepath.Join(worktreesDir(), filepath.Base(repo), key+"-home")
	if _, err := git(m.ctx, clonePath, "fetch", "origin", fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", base, base)); err != nil {
		return Space{}, err
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return Space{}, err
	}
	if _, err := git(m.ctx, clonePath, "worktree", "add", "--detach", home, "origin/"+base); err != nil {
		return Space{}, err
	}
	sha, _ := git(m.ctx, home, "rev-parse", "HEAD")
	now := time.Now()
	s := &Space{
		ID: fmt.Sprintf("s%d", now.UnixNano()), Title: title, Epic: key, Repo: repo, Base: base,
		Profile: profile.ID, State: StateNeedsYou, Worktree: home, BaseSHA: strings.TrimSpace(sha),
		WorkSession: sessionID(), Messages: []Message{}, Activity: []string{}, Plan: []Step{}, CreatedAt: now,
	}
	if s.Title == "" {
		s.Title = key
	}
	if ticketKey.FindString(key) == key {
		s.Ticket = key
	}
	m.mu.Lock()
	m.spaces[s.ID] = s
	m.mu.Unlock()
	m.change(s.ID, func(*Space) {})
	return clone(*s), nil
}

// sessionID is a new random UUID, so heron knows the epic's session before Claude starts it.
func sessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// RefreshEpics rereads every epic's parts and session. An epic whose parts
// have all merged is finished: its home goes, and the space with it.
func (m *Manager) RefreshEpics(mrs []PartMR) (finished []Space) {
	m.mu.Lock()
	m.partMRs = mrs
	m.mu.Unlock()
	for _, s := range m.Spaces() {
		if !s.IsEpic() {
			continue
		}
		if m.refreshEpic(s, mrs) {
			finished = append(finished, s)
		}
	}
	return finished
}

func (m *Manager) refreshEpic(s Space, mrs []PartMR) (finished bool) {
	cfg, profile := m.resolve(s.Repo)
	parts := discoverParts(m.ctx, cfg, s.Epic, s.Worktree, mrs)
	var at time.Time
	if m.coder != nil {
		_, at = m.coder.LatestSession(profile, s.Worktree)
	}
	// More parts may still come out of the conversation, so every part merging
	// only finishes an epic that has also gone quiet.
	s.Parts, s.SessionAt = parts, at
	if len(parts) > 0 && !slices.ContainsFunc(parts, func(p Part) bool { return !p.Merged }) && time.Since(s.lastActive()) > quietAfter {
		if err := m.removeHome(s); err != nil {
			m.change(s.ID, func(s *Space) { s.Parts, s.SessionAt, s.Error = parts, at, "every part merged, but "+err.Error() })
			return false
		}
		m.forget(s.ID)
		return true
	}
	if partsEqual(parts, s.Parts) && at.Equal(s.SessionAt) {
		return false
	}
	m.change(s.ID, func(s *Space) { s.Parts, s.SessionAt = parts, at })
	return false
}

func partsEqual(a, b []Part) bool {
	return slices.EqualFunc(a, b, func(x, y Part) bool {
		same := x.ChangedAt.Equal(y.ChangedAt)
		x.ChangedAt, y.ChangedAt = time.Time{}, time.Time{}
		return same && x == y
	})
}

// SendPart opens the send sheet's space for one part: the part's own worktree,
// adopted so it's never removed, ready to run the pre-push checks and ship
// against what the part builds on. It shows inside the epic, never on its own.
func (m *Manager) SendPart(epicID, repo, branch string) (Space, error) {
	epic, ok := m.get(epicID)
	if !ok || !epic.IsEpic() {
		return Space{}, errors.New("unknown epic")
	}
	p, ok := epic.Part(repo, branch)
	if !ok {
		return Space{}, errors.New("that part is gone")
	}
	slug := p.Slug(epic.Epic)
	switch {
	case p.Merged:
		return Space{}, fmt.Errorf("%s already merged", slug)
	case p.Sent():
		return Space{}, fmt.Errorf("%s is already on the Board as !%d", slug, p.MRIID)
	case p.Worktree == "":
		return Space{}, fmt.Errorf("%s has no worktree here to push from", slug)
	case p.BaseChanged:
		return Space{}, fmt.Errorf("%s has new commits: merge them in first (m)", trimKey(p.On, epic.Epic))
	case p.Commits == 0:
		return Space{}, fmt.Errorf("nothing to send yet: %s has no commits", slug)
	}
	var on Part
	if p.On != "" {
		on, _ = epic.Part(repo, p.On)
		if !on.Sent() && !on.Merged {
			return Space{}, fmt.Errorf("send %s first: this part builds on it, and reviewers need its MR to review this one against", trimKey(p.On, epic.Epic))
		}
	}
	for _, s := range m.Spaces() {
		if s.Parent == epicID && s.Worktree == p.Worktree && s.State != StateShipped {
			if s.Ship == nil && !s.Busy {
				return s, m.Prepare(s.ID)
			}
			return s, nil
		}
	}
	cfg, profile := m.resolve(repo)
	base, onRef := cfg.Repos[repo].BaseBranch(), ""
	if p.On != "" {
		base = p.On
	}
	onRef = "origin/" + base
	sha, err := git(m.ctx, p.Worktree, "merge-base", "HEAD", onRef)
	if err != nil {
		return Space{}, fmt.Errorf("%s isn't on GitLab yet: %w", base, err)
	}
	note := fmt.Sprintf("\n\nPart of %s.", epic.Epic)
	if on.MRIID != 0 {
		note = fmt.Sprintf("\n\nPart of %s, building on !%d.", epic.Epic, on.MRIID)
	}
	now := time.Now()
	s := &Space{
		ID: fmt.Sprintf("s%d", now.UnixNano()), Parent: epicID, Title: p.MRTitle, Ticket: ticketKey.FindString(branch),
		Repo: repo, Base: base, Branch: branch, Profile: profile.ID, State: StateReady, Worktree: p.Worktree,
		BaseSHA: strings.TrimSpace(sha), Adopted: true, EpicNote: note,
		Messages: []Message{}, Activity: []string{}, Plan: []Step{}, CreatedAt: now,
	}
	if s.Title == "" {
		s.Title = humanize(slug)
	}
	if s.Ticket == "" {
		s.Ticket = epic.Ticket
	}
	if p.MRKey != "" {
		s.MRKey, s.ProjectID, s.MRIID, s.MRURL, s.Undraft = p.MRKey, p.ProjectID, p.MRIID, p.MRURL, true
	}
	s.Commits, s.Files = summarize(m.ctx, s.Worktree, s.BaseSHA)
	m.mu.Lock()
	m.spaces[s.ID] = s
	m.mu.Unlock()
	m.change(s.ID, func(*Space) {})
	return clone(*s), m.Prepare(s.ID)
}

// removeHome removes an epic's home checkout, never forcing it: files Claude
// left there uncommitted, like plans or notes, keep it in place.
func (m *Manager) removeHome(s Space) error {
	cfg, _ := m.resolve(s.Repo)
	repo := config.Expand(cfg.Repos[s.Repo].Path)
	if _, err := os.Stat(s.Worktree); err != nil {
		_, _ = git(m.ctx, repo, "worktree", "prune")
		return nil
	}
	if _, err := git(m.ctx, repo, "worktree", "remove", s.Worktree); err != nil {
		return fmt.Errorf("the home %s has uncommitted files, so heron left it: move what you need, then close the epic", s.Worktree)
	}
	return nil
}

func humanize(slug string) string {
	text := strings.ReplaceAll(strings.TrimPrefix(slug, ticketKey.FindString(slug)+"-"), "-", " ")
	if text == "" {
		return slug
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// MergePartBase merges the part a part builds on into it, after the base
// changed. It merges, never rebases, and backs out on a conflict.
func (m *Manager) MergePartBase(epicID, repo, branch string) error {
	epic, ok := m.get(epicID)
	if !ok || !epic.IsEpic() {
		return errors.New("unknown epic")
	}
	p, ok := epic.Part(repo, branch)
	switch {
	case !ok:
		return errors.New("that part is gone")
	case p.Sent():
		return fmt.Errorf("%s is on the Board: a there merges its base in and pushes", p.Slug(epic.Epic))
	case !p.BaseChanged:
		return fmt.Errorf("%s already has everything from what it builds on", p.Slug(epic.Epic))
	case p.Worktree == "":
		return fmt.Errorf("%s has no worktree here", p.Slug(epic.Epic))
	case p.Dirty > 0:
		return fmt.Errorf("%s has uncommitted changes: commit them first, or ask the epic's Claude", p.Slug(epic.Epic))
	}
	if _, err := git(m.ctx, p.Worktree, "merge", "--no-edit", p.On); err != nil {
		_, _ = git(m.ctx, p.Worktree, "merge", "--abort")
		return fmt.Errorf("%s conflicts with %s; ask the epic's Claude to merge it", p.Slug(epic.Epic), trimKey(p.On, epic.Epic))
	}
	m.mu.Lock()
	mrs := m.partMRs
	m.mu.Unlock()
	m.refreshEpic(epic, mrs)
	return nil
}

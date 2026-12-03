// Package space runs Dev spaces: a chat with an agent that plans a change,
// then a worktree where the agent builds it, until the user ships it as an MR.
package space

import (
	"strings"
	"time"
)

type State string

const (
	// StateChat is planning: there is no worktree yet.
	StateChat State = "chat"
	// StateParked is a chat set aside to start later.
	StateParked   State = "parked"
	StateWorking  State = "working"
	StateNeedsYou State = "needs_you"
	StateReady    State = "ready"
	// StateShipped has an MR; it lives on the Board from here.
	StateShipped State = "shipped"
)

type Message struct {
	Who  string    `json:"who"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Imported marks a message read from a session the user ran by hand.
	Imported bool `json:"imported,omitempty"`
}

const (
	WhoYou   = "you"
	WhoAgent = "agent"
)

type Step struct {
	Step string `json:"step"`
	Done bool   `json:"done"`
}

type FileChange struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

type Check struct {
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
}

// ShipPrep is the pre-push checks and drafted MR for the space's current commits.
type ShipPrep struct {
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Checks      []Check `json:"checks"`
}

// Passed reports whether every check passed.
func (p ShipPrep) Passed() bool {
	for _, c := range p.Checks {
		if !c.Passed {
			return false
		}
	}
	return len(p.Checks) > 0
}

type Space struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Ticket  string `json:"ticket,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Base    string `json:"base,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Profile string `json:"profile"`
	State   State  `json:"state"`
	// Busy marks an agent turn in progress.
	Busy bool   `json:"busy"`
	Plan []Step `json:"plan"`
	// PlanReady is the agent's word that the plan has no open questions.
	PlanReady  bool      `json:"planReady"`
	Suggestion string    `json:"suggestion,omitempty"`
	Messages   []Message `json:"messages"`
	Activity   []string  `json:"activity"`
	Worktree   string    `json:"worktree,omitempty"`
	// BaseSHA is where the worktree branched off Base.
	BaseSHA string `json:"baseSha,omitempty"`
	// PlanSession runs in the space's scratch directory, WorkSession in the
	// worktree; Claude only resumes a session from the directory it ran in.
	PlanSession string       `json:"planSession,omitempty"`
	WorkSession string       `json:"workSession,omitempty"`
	Commits     int          `json:"commits"`
	Files       []FileChange `json:"files,omitempty"`
	CostUSD     float64      `json:"costUsd"`
	// Active is how long agents have spent on the space, not counting time
	// waiting on you.
	Active time.Duration `json:"active"`
	// Ship is set once checks ran on the current commits; any later work clears it.
	Ship *ShipPrep `json:"ship,omitempty"`
	// Shipping names the ship step in progress: "checks" or "push".
	Shipping string `json:"shipping,omitempty"`
	MRURL    string `json:"mrUrl,omitempty"`
	MRIID    int    `json:"mrIid,omitempty"`
	// MRKey is set on a space working on an existing MR, sent back from the
	// Board; shipping pushes to its branch instead of opening a new MR.
	MRKey     string `json:"mrKey,omitempty"`
	ProjectID int    `json:"projectId,omitempty"`
	// LocalBranch is the worktree's branch when it isn't Branch, so an MR's
	// branch can be worked on while it's checked out elsewhere.
	LocalBranch string `json:"localBranch,omitempty"`
	// Adopted marks a worktree the user made: heron works in it but never removes it.
	Adopted bool `json:"adopted,omitempty"`
	// ParkedFrom is the state to return to when a parked space comes back;
	// IdleParked marks one heron parked after a week without changes.
	ParkedFrom State `json:"parkedFrom,omitempty"`
	IdleParked bool  `json:"idleParked,omitempty"`
	// PushedSHA is what shipping pushed, so cleanup knows nothing was added since.
	PushedSHA string `json:"pushedSha,omitempty"`
	// Epic is the key an epic's part branches start with; only epics have one.
	// Their Worktree is the epic's home, a detached checkout for the conversation.
	Epic  string `json:"epic,omitempty"`
	Parts []Part `json:"parts,omitempty"`
	// SessionAt is when the epic's Claude session last changed.
	SessionAt time.Time `json:"sessionAt,omitempty"`
	// Parent is the epic a part's space sends to the Board; such a space only
	// lives for the send sheet. EpicNote ends its MR description, and Undraft
	// marks a draft MR that sending marks ready.
	Parent    string    `json:"parent,omitempty"`
	EpicNote  string    `json:"epicNote,omitempty"`
	Undraft   bool      `json:"undraft,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Column is where a space sits on the Dev board.
type Column int

const (
	ColumnNeedsYou Column = iota
	ColumnWorking
	ColumnReady
	ColumnParked
	// ColumnShipped isn't on the Dev board: the MR is on the Board.
	ColumnShipped
)

var ColumnNames = map[Column]string{
	ColumnNeedsYou: "NEEDS YOU",
	ColumnWorking:  "WORKING",
	ColumnReady:    "READY TO SHIP",
	ColumnParked:   "PARKED",
}

func (s Space) Column() Column {
	if s.IsEpic() {
		return s.epicColumn()
	}
	switch {
	case s.State == StateShipped:
		return ColumnShipped
	case s.Busy:
		return ColumnWorking
	case s.State == StateParked:
		return ColumnParked
	case s.State == StateReady:
		return ColumnReady
	}
	return ColumnNeedsYou
}

// unpark returns a parked space to where it was.
func (s *Space) unpark() {
	if s.State != StateParked {
		return
	}
	s.State, s.ParkedFrom, s.IdleParked = s.ParkedFrom, "", false
	if s.State == "" {
		s.State = StateChat
	}
}

// FromMR reports whether the space works on an existing MR.
func (s Space) FromMR() bool { return s.MRKey != "" }

func (s Space) local() string {
	if s.LocalBranch != "" {
		return s.LocalBranch
	}
	return s.Branch
}

// Created reports whether the space has a worktree.
func (s Space) Created() bool { return s.Worktree != "" }

// LastAgent is the agent's latest message.
func (s Space) LastAgent() string {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Who == WhoAgent {
			return s.Messages[i].Text
		}
	}
	return ""
}

// Label is what the space is called before it has a title.
func (s Space) Label() string {
	if s.Title != "" {
		return s.Title
	}
	for _, m := range s.Messages {
		if m.Who == WhoYou {
			text, _, _ := strings.Cut(m.Text, "\n")
			return text
		}
	}
	return "New space"
}

// Reason is the one short fact a card shows.
func (s Space) Reason() string {
	if s.IsEpic() {
		return s.epicReason()
	}
	switch {
	case s.Busy && !s.Created():
		return "planning"
	case s.Shipping == "checks":
		return "running pre-push checks"
	case s.Shipping == "push":
		return "pushing and opening the MR"
	case s.Busy:
		if n := len(s.Activity); n > 0 {
			return s.Activity[n-1]
		}
		return "working"
	case s.Error != "":
		return s.Error
	case s.State == StateParked && s.IdleParked:
		return "parked · a week without changes"
	case s.State == StateParked && s.Created():
		return "parked · worktree kept"
	case s.State == StateParked:
		return "parked · not started"
	case s.State == StateReady && s.Ship != nil && !s.Ship.Passed():
		return "checks failed · c to fix"
	case s.State == StateReady && s.Ship != nil:
		return "checks pass · s to ship"
	case s.State == StateReady:
		return "done · s to ship"
	case !s.Created() && s.PlanReady:
		return "plan ready · ctrl+s to start"
	case !s.Created():
		return "asking about the plan"
	case s.FromMR() && len(s.Messages) == 0:
		return "say what to change"
	}
	return "asking you"
}

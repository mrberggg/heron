// Package coder is what heron needs from a coding agent CLI: headless turns with
// structured output, resumable sessions, and sign-in per profile. Claude Code
// is the one implementation.
package coder

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mrberggg/heron/internal/config"
)

type Coder interface {
	// Name is what the UI calls it, like "Claude Code".
	Name() string
	// Run is one headless turn. The session and cost come back even when it fails.
	Run(ctx context.Context, opts RunOptions) (RunResult, error)
	// Interactive opens a session for the user to type in.
	Interactive(profile config.Profile, dir string, opts InteractiveOptions) *exec.Cmd
	// LatestSession is the newest session the user ran by hand in dir, or "".
	LatestSession(profile config.Profile, dir string) (id string, at time.Time)
	// History is the user's and agent's messages in a session after since,
	// leaving out headless turns.
	History(profile config.Profile, dir, session string, since time.Time) []Message

	Status(ctx context.Context, profile config.Profile) AuthStatus
	// Login is an interactive sign-in; the caller hands it the terminal.
	Login(profile config.Profile) *exec.Cmd
	// LoginCommand is what someone types to sign a profile in.
	LoginCommand(profile config.Profile) string
}

// InteractiveOptions is how a session the user types in opens.
type InteractiveOptions struct {
	// Session resumes that session, or with New starts one under that ID.
	Session string
	New     bool
	// SystemPrompt is added to the agent's own.
	SystemPrompt string
	// Settings is extra settings JSON for this session only, like hooks.
	Settings string
	AddDirs  []string
}

// RunOptions is one headless turn.
type RunOptions struct {
	Profile config.Profile
	Dir     string
	Prompt  string
	// Schema is the JSON schema the turn's final output must match.
	Schema string
	// Resume continues an earlier session, which must have run in the same Dir.
	Resume string
	Denied []string
	// AddDirs are directories outside Dir the turn may read and edit.
	AddDirs []string
	// OnLog gets one readable line per assistant message or tool call.
	OnLog func(string)
	// OnStart gets the process, so the caller can kill it.
	OnStart func(*exec.Cmd)
}

type RunResult struct {
	SessionID string
	CostUSD   float64
	Output    json.RawMessage
}

type AuthStatus struct {
	LoggedIn  bool      `json:"loggedIn"`
	OrgName   string    `json:"orgName"`
	Email     string    `json:"email"`
	Err       string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// Message is one turn of a session as the user saw it.
type Message struct {
	FromUser bool
	Text     string
	At       time.Time
}

// Kill stops a process started with its own process group, and everything
// it started: test runners and dev servers an agent left running.
func Kill(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// FirstLine is a string's first line, capped for a log.
func FirstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > 160 {
		return string(r[:159]) + "…"
	}
	return s
}

package claude

import (
	"context"
	"os/exec"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
)

// Coder is Claude Code as heron's coding agent.
type Coder struct{}

var _ coder.Coder = Coder{}

func (Coder) Name() string { return "Claude Code" }

func (Coder) Run(ctx context.Context, opts coder.RunOptions) (coder.RunResult, error) {
	return Run(ctx, opts)
}

func (Coder) Interactive(profile config.Profile, dir string, opts coder.InteractiveOptions) *exec.Cmd {
	args := []string{}
	switch {
	case opts.Session != "" && opts.New:
		args = append(args, "--session-id", opts.Session)
	case opts.Session != "":
		args = append(args, "--resume", opts.Session)
	}
	if opts.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", opts.SystemPrompt)
	}
	if opts.Settings != "" {
		args = append(args, "--settings", opts.Settings)
	}
	for _, d := range opts.AddDirs {
		args = append(args, "--add-dir", d)
	}
	cmd := exec.Command("claude", args...)
	cmd.Dir = dir
	cmd.Env = Env(profile)
	return cmd
}

func (Coder) LatestSession(profile config.Profile, dir string) (string, time.Time) {
	return LatestSession(profile, dir)
}

func (Coder) History(profile config.Profile, dir, session string, since time.Time) []coder.Message {
	return History(profile, dir, session, since)
}

func (Coder) Status(ctx context.Context, profile config.Profile) coder.AuthStatus {
	return Status(ctx, profile)
}

func (Coder) Login(profile config.Profile) *exec.Cmd     { return Login(profile) }
func (Coder) LoginCommand(profile config.Profile) string { return LoginCommand(profile) }

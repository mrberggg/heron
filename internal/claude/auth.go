// Package claude talks to the local Claude Code CLI.
package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
)

type AuthStatus = coder.AuthStatus

// Env returns the environment a claude process should run with for a profile.
func Env(profile config.Profile) []string {
	env := os.Environ()
	if profile.ConfigDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+config.Expand(profile.ConfigDir))
	}
	return env
}

// LoginCommand is what someone types to sign a profile in.
func LoginCommand(profile config.Profile) string {
	if profile.ConfigDir == "" {
		return "claude auth login"
	}
	return "CLAUDE_CONFIG_DIR=" + profile.ConfigDir + " claude auth login"
}

func Status(ctx context.Context, profile config.Profile) AuthStatus {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if profile.ConfigDir != "" {
		_ = os.MkdirAll(config.Expand(profile.ConfigDir), 0o700)
	}
	cmd := exec.CommandContext(ctx, "claude", "auth", "status", "--json")
	cmd.Env = Env(profile)
	out, err := cmd.Output()
	status := AuthStatus{CheckedAt: time.Now()}
	if jsonErr := json.Unmarshal(out, &status); jsonErr != nil {
		status.Err = strings.TrimSpace(string(out))
		if err != nil {
			status.Err = err.Error()
		}
	}
	return status
}

// Login is an interactive `claude auth login` for a profile; the caller hands it the terminal.
func Login(profile config.Profile) *exec.Cmd {
	if profile.ConfigDir != "" {
		_ = os.MkdirAll(config.Expand(profile.ConfigDir), 0o700)
	}
	cmd := exec.Command("claude", "auth", "login")
	cmd.Env = Env(profile)
	return cmd
}

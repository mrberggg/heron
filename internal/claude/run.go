package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/mrberggg/heron/internal/coder"
)

type (
	RunOptions = coder.RunOptions
	RunResult  = coder.RunResult
)

// streamEvent is the subset of Claude Code's stream-json output heron reads.
type streamEvent struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	SessionID        string          `json:"session_id"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
}

// Run runs claude -p in auto permission mode and returns its structured output.
// The session and cost come back even when the turn fails.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	args := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "auto", "--json-schema", opts.Schema}
	if opts.Resume != "" {
		args = append(args, "--resume", opts.Resume)
	}
	if len(opts.AddDirs) > 0 {
		args = append(append(args, "--add-dir"), opts.AddDirs...)
	}
	if len(opts.Denied) > 0 {
		args = append(append(args, "--disallowedTools"), opts.Denied...)
	}
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = opts.Dir
	// Pushing is heron's job, after the user approves: git refuses any push to
	// origin from a headless turn, however the agent spells the command.
	cmd.Env = append(Env(opts.Profile), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=remote.origin.pushurl", "GIT_CONFIG_VALUE_0=heron-agents-do-not-push")
	// Its own process group, so stopping a turn also stops what it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return coder.Kill(cmd) }
	cmd.Stdin = strings.NewReader(opts.Prompt)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return RunResult{}, fmt.Errorf("starting claude: %w", err)
	}
	if opts.OnStart != nil {
		opts.OnStart(cmd)
	}

	var result *streamEvent
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		var ev streamEvent
		if json.Unmarshal(scanner.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "assistant":
			for _, c := range ev.Message.Content {
				if line := describe(c.Type, c.Text, c.Name, c.Input); line != "" && opts.OnLog != nil {
					opts.OnLog(line)
				}
			}
		case "result":
			result = &ev
		}
	}
	waitErr := cmd.Wait()
	var out RunResult
	if result != nil {
		out = RunResult{SessionID: result.SessionID, CostUSD: result.TotalCostUSD, Output: result.StructuredOutput}
	}
	if result == nil || result.IsError || len(result.StructuredOutput) == 0 {
		detail := strings.TrimSpace(stderr.String())
		if result != nil && result.Result != "" {
			detail = result.Result
		}
		if detail == "" && waitErr != nil {
			detail = waitErr.Error()
		}
		return out, errors.New(FirstLine(detail))
	}
	return out, nil
}

// describe turns one assistant content block into a log line.
func describe(kind, text, tool string, input json.RawMessage) string {
	if kind == "text" {
		return FirstLine(text)
	}
	if kind != "tool_use" {
		return ""
	}
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	field := func(k string) string { s, _ := in[k].(string); return s }
	switch tool {
	case "Bash":
		return "$ " + FirstLine(field("command"))
	case "Edit", "Write", "MultiEdit":
		return tool + " " + field("file_path")
	case "Read":
		return "Read " + field("file_path")
	case "Grep", "Glob":
		return tool + " " + field("pattern")
	case "TodoWrite":
		return ""
	}
	return tool
}

var FirstLine = coder.FirstLine

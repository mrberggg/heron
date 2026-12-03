package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/mrberggg/heron/internal/space"
)

// runHook is a Claude Code hook heron sets on the sessions it opens.
// "branch --prefix KEY" turns away a Bash command that would create a branch
// without the epic's key, since heron finds an epic's parts by branch name.
// Exit 2 blocks the command and hands Claude the reason; anything heron can't
// read is let through.
func runHook(args []string) int {
	if len(args) != 3 || args[0] != "branch" || args[1] != "--prefix" {
		fmt.Fprintln(os.Stderr, "usage: heron hook branch --prefix <key>")
		return 0
	}
	var call struct {
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	raw, _ := io.ReadAll(os.Stdin)
	if json.Unmarshal(raw, &call) != nil {
		return 0
	}
	if reason := space.GuardBranches(call.ToolInput.Command, args[2]); reason != "" {
		fmt.Fprintln(os.Stderr, reason)
		return 2
	}
	return 0
}

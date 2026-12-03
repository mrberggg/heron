package claude

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
)

var unsafePathChars = regexp.MustCompile(`[^a-zA-Z0-9]`)

func configDir(profile config.Profile) string {
	switch {
	case profile.ConfigDir != "":
		return config.Expand(profile.ConfigDir)
	case os.Getenv("CLAUDE_CONFIG_DIR") != "":
		return os.Getenv("CLAUDE_CONFIG_DIR")
	}
	return config.Expand("~/.claude")
}

// LatestSession is the newest interactive Claude session a profile ran in
// dir, or "". Claude Code keeps each session as projects/<dir, every other
// character a dash>/<id>.jsonl under the profile's config directory.
// Headless runs, heron's agents among them, are skipped.
func LatestSession(profile config.Profile, dir string) (id string, at time.Time) {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	files, _ := filepath.Glob(filepath.Join(configDir(profile), "projects", unsafePathChars.ReplaceAllString(dir, "-"), "*.jsonl"))
	type session struct {
		path string
		at   time.Time
	}
	var sessions []session
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && info.Size() > 0 {
			sessions = append(sessions, session{f, info.ModTime()})
		}
	}
	slices.SortFunc(sessions, func(a, b session) int { return b.at.Compare(a.at) })
	for _, s := range sessions {
		if !headless(s.path) {
			return strings.TrimSuffix(filepath.Base(s.path), ".jsonl"), s.at
		}
	}
	return "", time.Time{}
}

// headless reports whether a session came from claude -p, which marks its
// entries with the sdk-cli entrypoint; interactive ones say cli.
func headless(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for i := 0; i < 50 && scanner.Scan(); i++ {
		var entry struct {
			Entrypoint string `json:"entrypoint"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.Entrypoint != "" {
			return entry.Entrypoint == "sdk-cli"
		}
	}
	return false
}

// History reads a session's transcript for the turns a person would recognise:
// their own prompts and Claude's final reply to each. Headless entries, tool
// output, compaction summaries and slash-command wrappers are skipped.
func History(profile config.Profile, dir, session string, since time.Time) []coder.Message {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	f, err := os.Open(filepath.Join(configDir(profile), "projects", unsafePathChars.ReplaceAllString(dir, "-"), session+".jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []coder.Message
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		var entry struct {
			Type        string    `json:"type"`
			Entrypoint  string    `json:"entrypoint"`
			IsMeta      bool      `json:"isMeta"`
			IsSidechain bool      `json:"isSidechain"`
			IsSummary   bool      `json:"isCompactSummary"`
			Timestamp   time.Time `json:"timestamp"`
			Message     struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry.Entrypoint == "sdk-cli" || entry.IsMeta || entry.IsSidechain || entry.IsSummary ||
			(entry.Type != "user" && entry.Type != "assistant") || !entry.Timestamp.After(since) {
			continue
		}
		text := strings.TrimSpace(contentText(entry.Message.Content))
		if text == "" || strings.HasPrefix(text, "<") {
			continue
		}
		msg := coder.Message{FromUser: entry.Type == "user", Text: text, At: entry.Timestamp}
		// Claude narrates as it works; only its last text in a turn is the reply.
		if n := len(out); n > 0 && !msg.FromUser && !out[n-1].FromUser {
			out[n-1] = msg
			continue
		}
		out = append(out, msg)
	}
	return out
}

// contentText joins a message's text, which is either a string or a list of
// blocks of which only text blocks count.
func contentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

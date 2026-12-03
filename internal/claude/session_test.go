package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mrberggg/heron/internal/config"
)

func TestLatestSession(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	project := filepath.Join(home, "projects", unsafePathChars.ReplaceAllString(work, "-"))
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(id, body string, age time.Duration) {
		path := filepath.Join(project, id+".jsonl")
		_ = os.WriteFile(path, []byte(body), 0o600)
		_ = os.Chtimes(path, time.Now().Add(-age), time.Now().Add(-age))
	}
	write("older", `{"entrypoint":"cli"}`, 3*time.Hour)
	write("yours", "{\"type\":\"summary\"}\n{\"entrypoint\":\"cli\"}", 2*time.Hour)
	write("agent", `{"entrypoint":"sdk-cli"}`, time.Hour)
	write("empty", "", 0)

	profile := config.Profile{ConfigDir: home}
	if id, _ := LatestSession(profile, work); id != "yours" {
		t.Fatalf("LatestSession = %q, want the newest interactive session", id)
	}
	if id, _ := LatestSession(profile, t.TempDir()); id != "" {
		t.Fatalf("a directory Claude never ran in has no session, got %q", id)
	}
}

func TestHistory(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	project := filepath.Join(home, "projects", unsafePathChars.ReplaceAllString(work, "-"))
	_ = os.MkdirAll(project, 0o700)
	lines := []string{
		`{"type":"user","entrypoint":"cli","timestamp":"2026-11-30T13:20:00Z","message":{"content":"rerun the backend tests"}}`,
		`{"type":"assistant","entrypoint":"cli","timestamp":"2026-11-30T13:21:00Z","message":{"content":[{"type":"text","text":"Running them now."}]}}`,
		`{"type":"user","entrypoint":"cli","timestamp":"2026-11-30T13:22:00Z","message":{"content":[{"type":"tool_result","content":"ok"}]}}`,
		`{"type":"assistant","entrypoint":"cli","timestamp":"2026-11-30T13:24:00Z","message":{"content":[{"type":"text","text":"All 42 pass."}]}}`,
		`{"type":"user","entrypoint":"cli","isCompactSummary":true,"timestamp":"2026-11-30T13:25:00Z","message":{"content":"This session is being continued"}}`,
		`{"type":"user","entrypoint":"sdk-cli","timestamp":"2026-11-30T13:26:00Z","message":{"content":"You are continuing work on merge request"}}`,
		`{"type":"user","entrypoint":"cli","timestamp":"2026-11-30T13:27:00Z","message":{"content":"<command-name>/clear</command-name>"}}`,
	}
	_ = os.WriteFile(filepath.Join(project, "s.jsonl"), []byte(strings.Join(lines, "\n")), 0o600)
	got := History(config.Profile{ConfigDir: home}, work, "s", time.Time{})
	if len(got) != 2 || !got[0].FromUser || got[0].Text != "rerun the backend tests" || got[1].FromUser || got[1].Text != "All 42 pass." {
		t.Fatalf("History = %+v", got)
	}
	if later := History(config.Profile{ConfigDir: home}, work, "s", got[0].At); len(later) != 1 {
		t.Fatalf("since should leave only what came after, got %+v", later)
	}
}

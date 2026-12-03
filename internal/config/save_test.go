package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSaveRoundTrips(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	off := false
	cfg := withDefaults(Config{
		GitLabHost: "gitlab.example.com",
		Profiles:   []Profile{{ID: "team", Label: "Team"}, {ID: "inc", Label: "Inc", ConfigDir: "~/.claude-inc"}},
		Repos:      map[string]Repo{"group/app": {Path: "~/code/app", Base: "stage", PlanGuide: "{agent_config}/guides/plan.md", CodeGuide: "~/guides/code.md"}},
		Agents:     Agents{Auto: &off},
		Worktrees:  Worktrees{Keep: []string{"~/code/app-main"}},
		Tracker:    Tracker{Kind: "jira", Site: "abc"},
		ReviewBots: []ReviewBot{BotPresets["greptile"], BotPresets["coderabbit"]},
		CommentChecks: []CommentCheck{
			{Name: "Bundle size", Marker: "<!-- size -->", Measure: `\(\+(\d+) KB\)`, Unit: "KB", Max: 10, Total: 15, Flag: "over budget|`x` \\d", Fix: "Cut what grew."},
			{Name: "Coverage", Marker: "<!-- cov -->", Flag: "coverage dropped"},
		},
	})
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	on, park := true, 14
	cfg.Agents.AutoRebase, cfg.Board.ParkAfterDays = &on, &park
	if !reflect.DeepEqual(got, cfg) {
		t.Fatalf("round trip changed the config:\n got %+v\nwant %+v", got, cfg)
	}
}

func TestOldGreptileSettingBecomesABot(t *testing.T) {
	cfg := withDefaults(Config{Greptile: Greptile{User: "greptile", Mention: "@greptileai"}, Agents: Agents{GreptileRounds: 2}})
	if len(cfg.ReviewBots) != 1 || cfg.ReviewBots[0] != BotPresets["greptile"] || cfg.Agents.BotRounds != 2 {
		t.Fatalf("got bots %+v, rounds %d", cfg.ReviewBots, cfg.Agents.BotRounds)
	}
	if bots := cfg.PilotBots(); bots[0].Score == nil || bots[0].Max != 5 {
		t.Fatalf("Greptile's score pattern didn't compile: %+v", bots[0])
	}
}

func TestGuideResolvesAgentConfig(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "plan.md"), []byte("plan"), 0o600)
	if got := Guide("{agent_config}/plan.md", dir); got != filepath.Join(dir, "plan.md") {
		t.Fatalf("Guide = %q", got)
	}
	if got := Guide("{agent_config}/missing.md", dir); got != "" {
		t.Fatalf("a missing guide should be empty, got %q", got)
	}
}

func TestSaveQuotesControlCharacters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := withDefaults(Config{GitLabHost: "gitlab.example.com", CommentChecks: []CommentCheck{{Name: "Odd\a\vname", Marker: "<!-- \x01 -->", Fix: "line one\nline two"}}})
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load can't read what Save wrote: %v", err)
	}
	if !reflect.DeepEqual(got.CommentChecks, cfg.CommentChecks) {
		t.Fatalf("got %+v", got.CommentChecks)
	}
}

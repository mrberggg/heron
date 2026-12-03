// Package config reads and writes the settings in ~/.config/mr-pilot/config.toml,
// which the user edits in heron or by hand, and the app-written state in ~/.mr-pilot.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mrberggg/heron/internal/pilot"
)

type Profile struct {
	ID        string `toml:"id"`
	Label     string `toml:"label"`
	ConfigDir string `toml:"config_dir"`
}

type Repo struct {
	Path string `toml:"path"`
	// Base is the branch new Dev spaces start from.
	Base string `toml:"base"`
	// PlanGuide and CodeGuide are documents an agent follows when planning or
	// coding in this repo. {agent_config} stands for the agent account's config
	// directory, so one path works for every account.
	PlanGuide string `toml:"plan_guide"`
	CodeGuide string `toml:"code_guide"`
}

// Guide resolves a guide path for an agent account's config directory, or ""
// when the file isn't there.
func Guide(path, agentConfig string) string {
	if path == "" {
		return ""
	}
	path = Expand(strings.ReplaceAll(path, "{agent_config}", agentConfig))
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

// BaseBranch is where new work in the repo starts; master unless configured.
func (r Repo) BaseBranch() string {
	if r.Base == "" {
		return "master"
	}
	return r.Base
}

type Config struct {
	GitLabHost  string          `toml:"gitlab_host"`
	PollSeconds int             `toml:"poll_seconds"`
	Profiles    []Profile       `toml:"profiles"`
	Repos       map[string]Repo `toml:"repos"`
	Agents      Agents          `toml:"agents"`
	Spaces      Spaces          `toml:"spaces"`
	Board       Board           `toml:"board"`
	Worktrees   Worktrees       `toml:"worktrees"`
	Tracker     Tracker         `toml:"tracker"`
	ReviewBots  []ReviewBot     `toml:"review_bots"`
	// CommentChecks read comments a pipeline posts on each MR.
	CommentChecks []CommentCheck `toml:"comment_checks"`
	UI            UI             `toml:"ui"`
	// Jira and Greptile are older settings, read so older files keep working.
	Jira     Jira     `toml:"jira"`
	Greptile Greptile `toml:"greptile"`
}

type Agents struct {
	// Auto starts agents when new feedback lands; nil means on. Pushes always wait for the user.
	Auto *bool `toml:"auto"`
	// BotRounds caps automatic runs on feedback only from review bots, per MR per day.
	BotRounds int `toml:"bot_rounds"`
	// GreptileRounds is the old name for BotRounds.
	GreptileRounds int `toml:"greptile_rounds"`
	// AutoRebase pushes rebase-only runs without asking when they're safe; nil means on.
	AutoRebase *bool `toml:"auto_rebase"`
	// AutoPerDay caps how many agents start on their own in a day.
	AutoPerDay int `toml:"auto_per_day"`
	// CLI is the coding agent agents and spaces run, one of Coders.
	CLI string `toml:"cli"`
}

type Board struct {
	// ParkAfterDays parks an MR nobody has pushed to, commented on or
	// approved in that long; nil means 14, 0 turns parking off.
	ParkAfterDays *int `toml:"park_after_days"`
}

func (b Board) ParkDays() int {
	if b.ParkAfterDays == nil {
		return 14
	}
	return *b.ParkAfterDays
}

type UI struct {
	// Theme is one of Themes.
	Theme string `toml:"theme"`
}

// Themes are the dashboard's color themes, in the order settings cycles
// through them. terminal uses the terminal's own 16 colors.
var Themes = []string{"auto", "terminal", "catppuccin-latte", "catppuccin-frappe", "catppuccin-macchiato", "catppuccin-mocha"}

// Coders names the coding agent CLIs heron can drive, by their config value.
var Coders = map[string]string{"claude": "Claude Code"}

// CoderKinds is Coders' keys in the order settings cycles through them.
var CoderKinds = []string{"claude"}

func (a Agents) AutoOn() bool       { return a.Auto == nil || *a.Auto }
func (a Agents) AutoRebaseOn() bool { return a.AutoRebase == nil || *a.AutoRebase }

type Spaces struct {
	// ParkAfterDays parks a space after this many days without changes.
	ParkAfterDays int `toml:"park_after_days"`
}

type Worktrees struct {
	// Keep lists worktrees the sweep never offers to remove.
	Keep []string `toml:"keep"`
}

type Jira struct {
	CloudID string `toml:"cloud_id"`
}

// Tracker is where tickets live. heron never calls it: agents read tickets
// through their own Claude connector or CLI, and heron tells them which.
type Tracker struct {
	// Kind is jira, linear or github; empty turns tickets off.
	Kind string `toml:"kind"`
	// Site is the Jira cloud id, Linear workspace, or GitHub owner/repo.
	Site string `toml:"site"`
}

// TrackerKinds lists the trackers heron knows how to point agents at, in the
// order settings cycles through them.
var TrackerKinds = []string{"", "jira", "linear", "github"}

func (t Tracker) On() bool { return t.Kind != "" }

func (t Tracker) Name() string {
	return map[string]string{"jira": "Jira", "linear": "Linear", "github": "GitHub Issues", "": "off"}[t.Kind]
}

// SiteLabel names what Site holds for this kind of tracker.
func (t Tracker) SiteLabel() string {
	return map[string]string{"jira": "Atlassian cloud id", "linear": "Linear workspace", "github": "GitHub repo (owner/name)"}[t.Kind]
}

// HowToRead tells an agent how to read a ticket from this tracker.
func (t Tracker) HowToRead() string {
	switch t.Kind {
	case "jira":
		return fmt.Sprintf("read it with your Jira tool (Atlassian cloud id %s)", t.Site)
	case "linear":
		return fmt.Sprintf("read it with your Linear tool (workspace %s)", t.Site)
	case "github":
		return fmt.Sprintf("read it with your GitHub tool or `gh issue view` (repo %s)", t.Site)
	}
	return ""
}

type Greptile struct {
	User    string `toml:"user"`
	Mention string `toml:"mention"`
}

// ReviewBot is a code review bot on the forge, like Greptile or CodeRabbit.
type ReviewBot struct {
	Name string `toml:"name"`
	// User is the bot's GitLab username.
	User string `toml:"user"`
	// Mention is the comment that asks it for a review.
	Mention string `toml:"mention"`
	// ScorePattern finds the bot's score in its comments (first capture
	// group); empty for a bot that doesn't post one. ScoreMax is the best score.
	ScorePattern string `toml:"score_pattern"`
	ScoreMax     int    `toml:"score_max"`
}

// BotPresets fill in what heron knows about popular bots when one is added by name.
var BotPresets = map[string]ReviewBot{
	"greptile":   {Name: "Greptile", User: "greptile", Mention: "@greptileai", ScorePattern: `greptile_confidence_score:(\d)`, ScoreMax: 5},
	"coderabbit": {Name: "CodeRabbit", User: "coderabbitai", Mention: "@coderabbitai review"},
}

// PilotBots compiles the review bots for reading MRs; a bad score pattern
// just means no score.
func (c Config) PilotBots() []pilot.Bot {
	var bots []pilot.Bot
	for _, b := range c.ReviewBots {
		bot := pilot.Bot{Name: b.Name, User: b.User, Max: b.ScoreMax}
		if b.ScorePattern != "" {
			bot.Score, _ = regexp.Compile(b.ScorePattern)
		}
		bots = append(bots, bot)
	}
	return bots
}

// CommentCheck reads a comment a pipeline posts and keeps updating on each MR,
// like a bundle size or coverage report, and says when it needs fixing.
type CommentCheck struct {
	Name string `toml:"name"`
	// Marker is text only that comment contains.
	Marker string `toml:"marker"`
	// Measure is a regular expression whose first group is a number on a line.
	Measure string `toml:"measure"`
	Unit    string `toml:"unit"`
	// Max flags one line's number reaching it, Total their sum; 0 is off.
	Max   int `toml:"max"`
	Total int `toml:"total"`
	// Flag is a regular expression that flags the MR on any line it matches.
	Flag string `toml:"flag"`
	// Fix tells an agent what to do when the check flags an MR.
	Fix string `toml:"fix"`
}

// PilotChecks compiles the comment checks, skipping patterns that don't compile.
func (c Config) PilotChecks() []pilot.Check {
	var checks []pilot.Check
	for _, cc := range c.CommentChecks {
		check := pilot.Check{Name: cc.Name, Marker: cc.Marker, Unit: cc.Unit, Max: cc.Max, Total: cc.Total, Fix: cc.Fix}
		if cc.Measure != "" {
			check.Measure, _ = regexp.Compile(cc.Measure)
		}
		if cc.Flag != "" {
			check.Flag, _ = regexp.Compile(cc.Flag)
		}
		checks = append(checks, check)
	}
	return checks
}

// BotNames lists the review bots for messages: "Greptile and CodeRabbit".
func (c Config) BotNames() string {
	var names []string
	for _, b := range c.ReviewBots {
		names = append(names, b.Name)
	}
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// Default is a fresh install's config: the GitLab host glab is logged in to,
// one Claude account, no repos and no integrations.
func Default() Config {
	host := "gitlab.com"
	if out, err := exec.Command("glab", "config", "get", "host").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		host = strings.TrimSpace(string(out))
	}
	return withDefaults(Config{GitLabHost: host})
}

func withDefaults(cfg Config) Config {
	if !slices.Contains(Themes, cfg.UI.Theme) {
		cfg.UI.Theme = "auto"
	}
	if _, ok := Coders[cfg.Agents.CLI]; !ok {
		cfg.Agents.CLI = "claude"
	}
	if cfg.PollSeconds < 30 {
		cfg.PollSeconds = 120
	}
	if cfg.Agents.AutoPerDay <= 0 {
		cfg.Agents.AutoPerDay = 15
	}
	if cfg.Agents.BotRounds <= 0 {
		cfg.Agents.BotRounds = cfg.Agents.GreptileRounds
	}
	if cfg.Agents.BotRounds <= 0 {
		cfg.Agents.BotRounds = 3
	}
	cfg.Agents.GreptileRounds = 0
	if cfg.Spaces.ParkAfterDays <= 0 {
		cfg.Spaces.ParkAfterDays = 7
	}
	if cfg.Greptile.User != "" && len(cfg.ReviewBots) == 0 {
		bot := BotPresets["greptile"]
		bot.User = cfg.Greptile.User
		if cfg.Greptile.Mention != "" {
			bot.Mention = cfg.Greptile.Mention
		}
		cfg.ReviewBots = []ReviewBot{bot}
	}
	cfg.Greptile = Greptile{}
	for i, b := range cfg.ReviewBots {
		if b.Mention == "" {
			cfg.ReviewBots[i].Mention = "@" + b.User
		}
		if b.ScorePattern != "" && b.ScoreMax <= 0 {
			cfg.ReviewBots[i].ScoreMax = 5
		}
	}
	if len(cfg.Profiles) == 0 {
		cfg.Profiles = []Profile{{ID: "default", Label: "Claude"}}
	}
	if cfg.Tracker.Kind == "" && cfg.Jira.CloudID != "" {
		cfg.Tracker = Tracker{Kind: "jira", Site: cfg.Jira.CloudID}
	}
	cfg.Jira = Jira{}
	if cfg.Repos == nil {
		cfg.Repos = map[string]Repo{}
	}
	return cfg
}

// Expand resolves a leading ~/ to the home directory.
func Expand(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return path
}

func ConfigPath() string { return Expand("~/.config/heron/config.toml") }

// legacyConfigPath and legacyDataDir are where heron kept things when it was
// called rd.
const (
	legacyConfigPath = "~/.config/mr-pilot/config.toml"
	legacyDataDir    = "~/.mr-pilot"
)

// DataDir holds everything heron writes: state, cached snapshot, socket.
// HERON_HOME points it elsewhere, e.g. to try a build without touching the
// real one. A data directory from before the rename stays where it is: git
// has its worktrees registered by absolute path.
func DataDir() string {
	if dir := os.Getenv("HERON_HOME"); dir != "" {
		return dir
	}
	dir := Expand("~/.heron")
	if _, err := os.Stat(dir); err != nil {
		if _, err := os.Stat(Expand(legacyDataDir)); err == nil {
			return Expand(legacyDataDir)
		}
	}
	return dir
}

// LegacyData reports whether DataDir is the directory from before the rename.
func LegacyData() bool { return DataDir() == Expand(legacyDataDir) }

// moveLegacyConfig brings a config from before the rename to its new place.
func moveLegacyConfig() {
	path, old := ConfigPath(), Expand(legacyConfigPath)
	if _, err := os.Stat(path); err == nil {
		return
	}
	if _, err := os.Stat(old); err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = os.Rename(old, path)
	}
}

func Load() (Config, error) {
	moveLegacyConfig()
	path := ConfigPath()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := Save(Default()); err != nil {
			return Config{}, err
		}
	}
	return LoadFile(path)
}

// LoadFile reads a config file from anywhere, such as a team's shared one.
func LoadFile(path string) (Config, error) {
	var cfg Config
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return Config{}, fmt.Errorf("reading %s: %w", path, err)
	}
	if cfg.GitLabHost == "" {
		return Config{}, fmt.Errorf("%s: gitlab_host is required", path)
	}
	return withDefaults(cfg), nil
}

// Profile finds a profile by id, falling back to the first; a config with no
// profiles (such as an empty view before the daemon answers) yields the zero Profile.
func (c Config) Profile(id string) Profile {
	for _, p := range c.Profiles {
		if p.ID == id {
			return p
		}
	}
	if len(c.Profiles) == 0 {
		return Profile{}
	}
	return c.Profiles[0]
}

// State is what the app itself remembers between runs.
type State struct {
	ActiveProfile string            `json:"activeProfile"`
	RepoProfiles  map[string]string `json:"repoProfiles"`
	AutoPaused    bool              `json:"autoPaused"`
	// SeenAccounts is set once the accounts page has been shown on a first launch.
	SeenAccounts bool `json:"seenAccounts"`
}

func statePath() string { return filepath.Join(DataDir(), "state.json") }

func LoadState(cfg Config) State {
	state := State{ActiveProfile: cfg.Profiles[0].ID, RepoProfiles: map[string]string{}}
	if raw, err := os.ReadFile(statePath()); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	if state.RepoProfiles == nil {
		state.RepoProfiles = map[string]string{}
	}
	return state
}

func SaveState(state State) error {
	return WriteJSON(statePath(), state)
}

// WriteJSON writes atomically so a crash never leaves a half-written file.
func WriteJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

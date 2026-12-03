// Command heron is a terminal dashboard for your merge requests and the coding agents working on them.
//
// It runs as two processes, like tmux: a background daemon that polls GitLab and
// runs agents, and the dashboard, which attaches to it. Quitting the dashboard
// leaves the daemon and its agents running.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/claude"
	"github.com/mrberggg/heron/internal/coder"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/engine"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/gitlab"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/remote"
	"github.com/mrberggg/heron/internal/server"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
	"github.com/mrberggg/heron/internal/tui"
)

const usage = `heron: your merge requests, and coding agents that work on them.

Usage:
  heron                      open the dashboard, starting the background daemon if needed;
                             q detaches and leaves polling and agents running
  heron stop [--force]       stop the daemon (--force if agents are still working)
  heron status [--json]      list MRs that aren't drafts
  heron refresh              refresh from GitLab now
  heron merge <ref> --yes    merge an MR GitLab reports as ready (ref: 38053, !38053 or project!38053)
  heron review <ref>         ask the review bots (Greptile, CodeRabbit…) to review an MR again
  heron revert <ref> --yes   open an MR reverting a merged one (it doesn't merge it)
  heron init <file>          start from a shared config, like your team's: finds your clones
                             of its repos and writes your config (--force replaces one)
  heron clean [--yes]        list worktrees you're done with; --yes removes the safe ones
                             (MR merged or closed, nothing uncommitted or unpushed)

Settings: ~/.config/heron/config.toml · daemon log: ~/.heron/daemon.log
`

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 0:
		err = runDashboard()
	case args[0] == "daemon":
		err = runDaemon()
	case args[0] == "stop":
		err = runStop(slices.Contains(args, "--force"))
	case args[0] == "status":
		err = runStatus(slices.Contains(args, "--json"))
	case args[0] == "refresh":
		err = runSimple(server.Request{Cmd: "refresh"}, "Refresh queued.")
	case args[0] == "merge":
		err = runMerge(args[1:])
	case args[0] == "review", args[0] == "greptile":
		err = runReview(args[1:])
	case args[0] == "revert":
		err = runRevert(args[1:])
	case args[0] == "init":
		err = runInit(args[1:])
	case args[0] == "clean":
		err = runClean(slices.Contains(args, "--yes"))
	case args[0] == "hook":
		os.Exit(runHook(args[1:]))
	case args[0] == "help", args[0] == "-h", args[0] == "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "heron:", err)
		os.Exit(1)
	}
}

// runInit starts the config from a shared one: the team's settings, with each
// repo pointed at this person's clone, or left out when there isn't one.
func runInit(args []string) error {
	force := slices.Contains(args, "--force")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--force" })
	if len(args) != 1 {
		return errors.New("usage: heron init <file> [--force]")
	}
	path := config.ConfigPath()
	if _, err := os.Stat(path); err == nil && !force {
		return fmt.Errorf("%s already exists; heron init %s --force replaces it (the old one is kept as config.toml.bak)", path, args[0])
	}
	shared, err := config.LoadFile(config.Expand(args[0]))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	fmt.Println("Looking for your clones…")
	clones := space.FindClones(ctx, shared.GitLabHost, slices.Sorted(maps.Keys(shared.Repos)))
	var missing []string
	for project, repo := range shared.Repos {
		if clone, ok := clones[project]; ok {
			repo.Path = clone
			shared.Repos[project] = repo
			fmt.Printf("  %-40s %s\n", project, clone)
			continue
		}
		delete(shared.Repos, project)
		missing = append(missing, project)
	}
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, path+".bak"); err != nil {
			return err
		}
	}
	if err := config.Save(shared); err != nil {
		return err
	}
	slices.Sort(missing)
	for _, project := range missing {
		fmt.Printf("  %-40s no clone found; add it later in heron's settings (,)\n", project)
	}
	fmt.Printf("Wrote %s. Run heron to start.\n", path)
	return nil
}

// runDaemon is the background process: engine, agents and the socket, until stopped.
func runDaemon() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	client, err := gitlab.New(cfg.GitLabHost)
	if err != nil {
		return err
	}
	listener, err := server.Listen()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	eng := engine.New(ctx, cfg, client, coderFor(cfg))
	go eng.Run(ctx)
	go server.Serve(ctx, listener, eng, cancel)
	fmt.Fprintf(os.Stderr, "%s heron daemon %s started\n", time.Now().Format(time.RFC3339), server.BuildID())
	<-ctx.Done()
	fmt.Fprintf(os.Stderr, "%s heron daemon stopped\n", time.Now().Format(time.RFC3339))
	return nil
}

// coderFor is the coding agent CLI config.toml chooses.
func coderFor(cfg config.Config) coder.Coder {
	switch cfg.Agents.CLI {
	default:
		return claude.Coder{}
	}
}

func runDashboard() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	stale, err := ensureDaemon()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = tea.NewProgram(tui.New(remote.Connect(ctx, stale), coderFor(cfg)), tea.WithAltScreen()).Run()
	return err
}

// ensureDaemon starts the daemon if it isn't running. A daemon from an older build
// is replaced when it's idle; with agents still working it's left alone and
// reported as stale, so their work isn't killed.
func ensureDaemon() (stale bool, err error) {
	var version map[string]string
	err = server.Call(server.Request{Cmd: "version"}, &version)
	if err != nil && !errors.Is(err, server.ErrNotRunning) {
		return false, errors.New("an older heron dashboard is running in another terminal; quit it (q) and run heron again")
	}
	if err == nil {
		if version["build"] == server.BuildID() {
			return false, nil
		}
		if server.Call(server.Request{Cmd: "shutdown"}, nil) != nil {
			return true, nil
		}
		for i := 0; i < 50 && server.Call(server.Request{Cmd: "version"}, nil) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return false, startDaemon()
}

func startDaemon() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.DataDir(), 0o755); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(config.DataDir(), "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "daemon")
	cmd.Stdout, cmd.Stderr = log, log
	// Its own session, so closing this terminal or the dashboard doesn't take it down.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting the daemon: %w", err)
	}
	_ = cmd.Process.Release()
	for range 100 {
		if server.Call(server.Request{Cmd: "version"}, nil) == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the daemon didn't start; see %s", filepath.Join(config.DataDir(), "daemon.log"))
}

func runStop(force bool) error {
	if err := server.Call(server.Request{Cmd: "shutdown", Force: force}, nil); err != nil {
		if errors.Is(err, server.ErrNotRunning) {
			fmt.Println("The daemon isn't running.")
			return nil
		}
		return err
	}
	fmt.Println("Stopped the heron daemon.")
	return nil
}

const notRunning = "the heron daemon isn't running; start it with `heron`"

func call(req server.Request, out any) error {
	err := server.Call(req, out)
	if errors.Is(err, server.ErrNotRunning) {
		return errors.New(notRunning)
	}
	return err
}

func runSimple(req server.Request, done string) error {
	if err := call(req, nil); err != nil {
		return err
	}
	fmt.Println(done)
	return nil
}

func runStatus(asJSON bool) error {
	var view engine.View
	err := call(server.Request{Cmd: "status"}, &view)
	stale := false
	if err != nil {
		cached, readErr := os.ReadFile(filepath.Join(config.DataDir(), "snapshot.json"))
		if readErr != nil {
			return err
		}
		if err := json.Unmarshal(cached, &view.Snapshot); err != nil {
			return err
		}
		stale = true
	}
	if asJSON {
		out, err := json.Marshal(view)
		if err != nil {
			return err
		}
		fmt.Println(string(out))
		return nil
	}
	if stale {
		fmt.Printf("(%s; showing the copy synced %s)\n\n", notRunning, pilot.Synced(view.Snapshot.FetchedAt))
	}
	if view.LastError != "" {
		fmt.Printf("Last refresh failed: %s\n\n", view.LastError)
	}
	mrs := slices.DeleteFunc(slices.Clone(view.Snapshot.MRs), func(m pilot.MR) bool { return m.Draft })
	slices.SortStableFunc(mrs, func(a, b pilot.MR) int { return int(a.Attention()) - int(b.Attention()) })
	for _, mr := range mrs {
		status, _ := mr.MergeStatusLabel()
		pipeline, _ := mr.PipelineLabel()
		approvals, _ := mr.ApprovalLabel()
		parts := []string{status, "pipeline " + pipeline, approvals}
		if n := len(mr.Threads); n > 0 {
			parts = append(parts, fmt.Sprintf("%d open thread%s", n, map[bool]string{true: "", false: "s"}[n == 1]))
		}
		for _, score := range mr.Scores {
			parts = append(parts, fmt.Sprintf("%s %s", score.Name, score))
		}
		if run, ok := view.ActiveRun(mr.Key); ok {
			parts = append(parts, "agent "+strings.ReplaceAll(string(run.Status), "_", " "))
		}
		fmt.Printf("%s  %s\n    %s\n", mr.Ref(), mr.Title, strings.Join(parts, " · "))
	}
	var merged []string
	for _, mr := range view.Snapshot.Merged {
		if g := mr.Group(); g == pilot.GroupFailed || g == pilot.GroupRollingOut || g == pilot.GroupLive {
			reason, _ := mr.Reason()
			merged = append(merged, fmt.Sprintf("%s  %s\n    %s · %s", mr.Ref(), mr.Title, strings.ToLower(pilot.GroupNames[g]), reason))
		}
	}
	if len(merged) > 0 {
		fmt.Printf("\nMerged:\n%s\n", strings.Join(merged, "\n"))
	}
	working := 0
	for _, r := range view.Runs {
		if r.Status == agent.StatusWorking {
			working++
		}
	}
	fmt.Printf("\n%d open, %d drafts, %d agents working · synced %s\n", len(mrs), len(view.Snapshot.MRs)-len(mrs), working, pilot.Synced(view.Snapshot.FetchedAt))

	reviews := slices.DeleteFunc(slices.Clone(view.Snapshot.Reviews), func(m pilot.MR) bool {
		return m.Draft || m.Group() == pilot.GroupReviewed
	})
	if len(reviews) > 0 {
		fmt.Println("\nReview")
		slices.SortStableFunc(reviews, func(a, b pilot.MR) int { return int(a.Group()) - int(b.Group()) })
		for _, mr := range reviews {
			reason, _ := mr.Reason()
			fmt.Printf("%s  %s\n    %s · %s\n", mr.Ref(), mr.Title, strings.ToLower(pilot.GroupNames[mr.Group()]), reason)
		}
	}
	return nil
}

func runMerge(args []string) error {
	var ref string
	yes := false
	for _, a := range args {
		if a == "--yes" {
			yes = true
		} else {
			ref = a
		}
	}
	if ref == "" {
		return fmt.Errorf("usage: heron merge <ref> --yes")
	}
	if !yes {
		return fmt.Errorf("merging can't be undone; rerun with --yes to merge %s", ref)
	}
	var mr pilot.MR
	if err := call(server.Request{Cmd: "merge", Ref: ref}, &mr); err != nil {
		return err
	}
	fmt.Printf("Merged %s: %s\n", mr.Ref(), mr.Title)
	return nil
}

func runReview(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: heron review <ref>")
	}
	var mr pilot.MR
	if err := call(server.Request{Cmd: "request_reviews", Ref: args[0]}, &mr); err != nil {
		return err
	}
	fmt.Printf("Asked the review bots to review %s: %s\n", mr.Ref(), mr.Title)
	return nil
}

func runRevert(args []string) error {
	yes := slices.Contains(args, "--yes")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--yes" })
	if len(args) != 1 || !yes {
		return fmt.Errorf("usage: heron revert <ref> --yes (opens a revert MR; nothing merges)")
	}
	var mr forge.MergeRequest
	if err := call(server.Request{Cmd: "revert", Ref: args[0]}, &mr); err != nil {
		return err
	}
	fmt.Printf("Opened !%d: %s\n%s\n", mr.IID, mr.Title, mr.WebURL)
	return nil
}

func runClean(yes bool) error {
	fmt.Println("Checking worktrees…")
	var trees []sweep.Worktree
	if err := call(server.Request{Cmd: "worktrees"}, &trees); err != nil {
		return err
	}
	var safe []sweep.Worktree
	counts := map[sweep.Group]int{}
	for _, w := range trees {
		counts[w.Group()]++
		if w.Safe {
			safe = append(safe, w)
		}
	}
	for _, w := range safe {
		fmt.Printf("  %-50s %s\n", w.Branch, w.Status())
	}
	fmt.Printf("\n%d worktrees: %d safe to remove, %d all on GitLab but still open, %d with work, %d kept.\n",
		len(trees), counts[sweep.GroupSafe], counts[sweep.GroupPushed], counts[sweep.GroupWork], counts[sweep.GroupKept])
	if len(safe) == 0 {
		return nil
	}
	if !yes {
		fmt.Println("Run heron clean --yes to remove the safe ones, or press W in heron to pick.")
		return nil
	}
	var removed int
	err := call(server.Request{Cmd: "remove_worktrees", Trees: safe}, &removed)
	fmt.Printf("Removed %d worktree%s.\n", removed, map[bool]string{true: "", false: "s"}[removed == 1])
	return err
}

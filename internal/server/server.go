// Package server exposes the heron daemon's engine on a local Unix socket. The TUI,
// `heron status`/`heron merge` and a Remote Control Claude session all drive it here.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/engine"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

type Request struct {
	Cmd     string            `json:"cmd"`
	Ref     string            `json:"ref,omitempty"`
	ID      string            `json:"id,omitempty"`
	Project string            `json:"project,omitempty"`
	Draft   bool              `json:"draft,omitempty"`
	Force   bool              `json:"force,omitempty"`
	Text    string            `json:"text,omitempty"`
	Ship    space.ShipOptions `json:"ship,omitempty"`
	Trees   []sweep.Worktree  `json:"trees,omitempty"`
	Config  *config.Config    `json:"config,omitempty"`
}

type Response struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// maxSocketPath stays under macOS's 104-byte limit for Unix socket paths.
const maxSocketPath = 100

// SocketPath lives in the data directory unless that path is too long for a
// socket, in which case a short per-user path in /tmp stands in for it.
func SocketPath() string {
	name := "heron.sock"
	if config.LegacyData() {
		// The name from before the rename, so heron finds a running rd daemon
		// and replaces it like any older build.
		name = "rd.sock"
	}
	path := filepath.Join(config.DataDir(), name)
	if len(path) <= maxSocketPath {
		return path
	}
	sum := sha256.Sum256([]byte(path))
	return filepath.Join("/tmp", fmt.Sprintf("heron-%d-%s.sock", os.Getuid(), hex.EncodeToString(sum[:])[:10]))
}

var buildID = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return "unknown"
	}
	f, err := os.Open(exe)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))[:12]
})

// BuildID identifies this binary, so a client can tell when the daemon is an older build.
func BuildID() string { return buildID() }

// Listen claims the socket, refusing if a daemon already holds it.
func Listen() (net.Listener, error) {
	path := SocketPath()
	if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
		conn.Close()
		return nil, errors.New("the heron daemon is already running")
	}
	_ = os.Remove(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	return listener, os.Chmod(path, 0o600)
}

// Serve answers requests until ctx ends; shutdown is how a client stops the daemon.
func Serve(ctx context.Context, listener net.Listener, eng *engine.Engine, shutdown func()) {
	go func() {
		<-ctx.Done()
		listener.Close()
		os.Remove(SocketPath())
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go handle(ctx, conn, eng, shutdown)
	}
}

func handle(ctx context.Context, conn net.Conn, eng *engine.Engine, shutdown func()) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		reply(conn, nil, fmt.Errorf("bad request: %w", err))
		return
	}
	if req.Cmd == "subscribe" {
		subscribe(ctx, conn, eng)
		return
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	switch req.Cmd {
	case "status":
		reply(conn, eng.View(), nil)
	case "version":
		reply(conn, map[string]string{"build": BuildID()}, nil)
	case "refresh":
		eng.RequestRefresh()
		reply(conn, nil, nil)
	case "refresh_profiles":
		eng.RefreshProfiles(ctx)
		reply(conn, nil, nil)
	case "merge":
		mr, err := eng.Merge(ctx, req.Ref)
		reply(conn, mr, err)
	case "request_reviews", "greptile":
		mr, err := eng.RequestReviews(ctx, req.Ref)
		reply(conn, mr, err)
	case "set_draft":
		mr, err := eng.SetDraft(ctx, req.Ref, req.Draft)
		reply(conn, mr, err)
	case "start_agent":
		run, err := eng.StartAgent(req.Ref)
		reply(conn, run, err)
	case "approve":
		reply(conn, nil, eng.ApproveRun(ctx, req.ID))
	case "save_config":
		if req.Config == nil {
			reply(conn, nil, errors.New("no config sent"))
			return
		}
		reply(conn, nil, eng.SaveConfig(*req.Config))
	case "worktrees":
		trees, err := eng.Worktrees(ctx)
		if err != nil && len(trees) > 0 {
			err = nil // a repo that couldn't be read still leaves the others worth showing
		}
		reply(conn, trees, err)
	case "remove_worktrees":
		n, err := eng.RemoveWorktrees(ctx, req.Trees, req.Force)
		if err != nil {
			reply(conn, nil, fmt.Errorf("removed %d; %w", n, err))
			return
		}
		reply(conn, n, nil)
	case "undo":
		reply(conn, nil, eng.UndoRun(ctx, req.ID))
	case "discard":
		reply(conn, nil, eng.DiscardRun(ctx, req.ID))
	case "stop_run":
		reply(conn, nil, eng.StopRun(req.ID))
	case "diff":
		diff, err := eng.RunDiff(ctx, req.ID)
		reply(conn, diff, err)
	case "space_new":
		s, err := eng.NewSpace(req.Text, req.Project)
		reply(conn, s, err)
	case "add_repo":
		project, err := eng.AddRepo(ctx, req.Text)
		reply(conn, project, err)
	case "space_send":
		reply(conn, nil, eng.SpaceSend(req.ID, req.Text))
	case "space_create":
		reply(conn, nil, eng.SpaceCreate(req.ID))
	case "space_from_mr":
		s, err := eng.SpaceFromMR(req.Ref)
		reply(conn, s, err)
	case "revert":
		mr, err := eng.RevertMR(ctx, req.Ref)
		reply(conn, mr, err)
	case "openable_worktrees":
		trees, err := eng.OpenableWorktrees(ctx)
		reply(conn, trees, err)
	case "space_adopt":
		s, err := eng.SpaceAdopt(ctx, req.Text)
		reply(conn, s, err)
	case "epic_new":
		s, err := eng.NewEpic(req.Text, req.Project)
		reply(conn, s, err)
	case "epic_send":
		s, err := eng.EpicSend(req.ID, req.Project, req.Ref)
		reply(conn, s, err)
	case "epic_merge":
		reply(conn, nil, eng.EpicMerge(req.ID, req.Project, req.Ref))
	case "space_sync":
		reply(conn, nil, eng.SpaceSync(req.ID))
	case "space_prepare":
		reply(conn, nil, eng.SpacePrepare(req.ID))
	case "space_ship":
		reply(conn, nil, eng.SpaceShip(req.ID, req.Ship))
	case "space_park":
		reply(conn, nil, eng.SpacePark(req.ID))
	case "space_stop":
		reply(conn, nil, eng.SpaceStop(req.ID))
	case "space_discard":
		reply(conn, nil, eng.SpaceDiscard(req.ID))
	case "space_diff":
		diff, err := eng.SpaceDiff(ctx, req.ID)
		reply(conn, diff, err)
	case "cycle_repo_profile":
		eng.CycleRepoProfile(req.Project)
		reply(conn, nil, nil)
	case "set_active_profile":
		eng.SetActiveProfile(req.ID)
		reply(conn, nil, nil)
	case "toggle_auto":
		eng.ToggleAuto()
		reply(conn, nil, nil)
	case "mark_accounts_seen":
		eng.MarkAccountsSeen()
		reply(conn, nil, nil)
	case "shutdown":
		if n := workingAgents(eng); n > 0 && !req.Force {
			reply(conn, nil, fmt.Errorf("%d agent(s) or space(s) still working; stopping the daemon now kills them (use --force)", n))
			return
		}
		reply(conn, nil, nil)
		shutdown()
	default:
		reply(conn, nil, fmt.Errorf("unknown command %q", req.Cmd))
	}
}

func workingAgents(eng *engine.Engine) int {
	n := 0
	for _, r := range eng.View().Runs {
		if r.Status == agent.StatusWorking || r.Status == agent.StatusPushing {
			n++
		}
	}
	for _, s := range eng.View().Spaces {
		if s.Busy {
			n++
		}
	}
	return n
}

// subscribe streams the view as JSON lines: once now, then after each change,
// coalescing bursts (an agent's log can change many times a second).
func subscribe(ctx context.Context, conn net.Conn, eng *engine.Engine) {
	_ = conn.SetDeadline(time.Time{})
	updates := eng.Updates()
	defer eng.Unsubscribe(updates)
	enc := json.NewEncoder(conn)
	// A client that stops reading would otherwise block this goroutine forever.
	send := func(v any) error {
		_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return enc.Encode(v)
	}
	if send(eng.View()) != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-updates:
			time.Sleep(100 * time.Millisecond)
			select {
			case <-updates:
			default:
			}
			if send(eng.View()) != nil {
				return
			}
		}
	}
}

func reply(conn net.Conn, data any, err error) {
	resp := Response{OK: err == nil}
	if err != nil {
		resp.Error = err.Error()
	} else if data != nil {
		resp.Data, _ = json.Marshal(data)
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

var ErrNotRunning = errors.New("the heron daemon isn't running")

// Call sends one request to the daemon and decodes its data into out, if given.
func Call(req Request, out any) error {
	conn, err := net.DialTimeout("unix", SocketPath(), 2*time.Second)
	if err != nil {
		return ErrNotRunning
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Data) > 0 {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

// Subscribe opens a live view stream; each decoded value is a full engine view.
func Subscribe() (*json.Decoder, io.Closer, error) {
	conn, err := net.DialTimeout("unix", SocketPath(), 2*time.Second)
	if err != nil {
		return nil, nil, ErrNotRunning
	}
	if err := json.NewEncoder(conn).Encode(Request{Cmd: "subscribe"}); err != nil {
		conn.Close()
		return nil, nil, err
	}
	return json.NewDecoder(conn), conn, nil
}

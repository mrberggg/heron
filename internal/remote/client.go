// Package remote is the TUI's connection to the heron daemon: a live view stream
// plus one request per action, matching what the in-process engine offers.
package remote

import (
	"context"
	"sync"
	"time"

	"github.com/mrberggg/heron/internal/agent"
	"github.com/mrberggg/heron/internal/config"
	"github.com/mrberggg/heron/internal/engine"
	"github.com/mrberggg/heron/internal/forge"
	"github.com/mrberggg/heron/internal/pilot"
	"github.com/mrberggg/heron/internal/server"
	"github.com/mrberggg/heron/internal/space"
	"github.com/mrberggg/heron/internal/sweep"
)

type Client struct {
	mu      sync.RWMutex
	view    engine.View
	stale   bool
	updates chan struct{}
}

// Connect follows the daemon's view until ctx ends, reconnecting if it restarts.
// stale marks a daemon running an older build than this client.
func Connect(ctx context.Context, stale bool) *Client {
	c := &Client{updates: make(chan struct{}, 1), stale: stale}
	var v engine.View
	if server.Call(server.Request{Cmd: "status"}, &v) == nil {
		c.set(v)
	} else {
		c.view.Offline = true
	}
	go c.follow(ctx)
	return c
}

func (c *Client) follow(ctx context.Context) {
	for ctx.Err() == nil {
		dec, conn, err := server.Subscribe()
		if err == nil {
			for {
				var v engine.View
				if dec.Decode(&v) != nil {
					break
				}
				c.set(v)
			}
			conn.Close()
		}
		c.mu.Lock()
		c.view.Offline = true
		c.mu.Unlock()
		c.notify()
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) set(v engine.View) {
	c.mu.Lock()
	v.StaleDaemon = c.stale
	c.view = v
	c.mu.Unlock()
	c.notify()
}

func (c *Client) notify() {
	select {
	case c.updates <- struct{}{}:
	default:
	}
}

func (c *Client) View() engine.View {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.view
}

func (c *Client) Updates() <-chan struct{} { return c.updates }

func (c *Client) call(req server.Request, out any) error { return server.Call(req, out) }

func (c *Client) RequestRefresh() { _ = c.call(server.Request{Cmd: "refresh"}, nil) }

func (c *Client) RefreshProfiles(context.Context) {
	_ = c.call(server.Request{Cmd: "refresh_profiles"}, nil)
}

func (c *Client) StartAgent(ref string) (agent.Run, error) {
	var run agent.Run
	return run, c.call(server.Request{Cmd: "start_agent", Ref: ref}, &run)
}

func (c *Client) ApproveRun(_ context.Context, id string) error {
	return c.call(server.Request{Cmd: "approve", ID: id}, nil)
}

func (c *Client) SaveConfig(cfg config.Config) error {
	return c.call(server.Request{Cmd: "save_config", Config: &cfg}, nil)
}

func (c *Client) Worktrees(context.Context) ([]sweep.Worktree, error) {
	var trees []sweep.Worktree
	return trees, c.call(server.Request{Cmd: "worktrees"}, &trees)
}

func (c *Client) RemoveWorktrees(_ context.Context, trees []sweep.Worktree, force bool) (int, error) {
	var n int
	return n, c.call(server.Request{Cmd: "remove_worktrees", Trees: trees, Force: force}, &n)
}

func (c *Client) UndoRun(_ context.Context, id string) error {
	return c.call(server.Request{Cmd: "undo", ID: id}, nil)
}

func (c *Client) DiscardRun(_ context.Context, id string) error {
	return c.call(server.Request{Cmd: "discard", ID: id}, nil)
}

func (c *Client) StopRun(id string) error {
	return c.call(server.Request{Cmd: "stop_run", ID: id}, nil)
}

func (c *Client) RunDiff(_ context.Context, id string) (string, error) {
	var diff string
	return diff, c.call(server.Request{Cmd: "diff", ID: id}, &diff)
}

func (c *Client) mrCall(req server.Request) (pilot.MR, error) {
	var mr pilot.MR
	return mr, c.call(req, &mr)
}

func (c *Client) Merge(_ context.Context, ref string) (pilot.MR, error) {
	return c.mrCall(server.Request{Cmd: "merge", Ref: ref})
}

func (c *Client) SetDraft(_ context.Context, ref string, draft bool) (pilot.MR, error) {
	return c.mrCall(server.Request{Cmd: "set_draft", Ref: ref, Draft: draft})
}

func (c *Client) RequestReviews(_ context.Context, ref string) (pilot.MR, error) {
	return c.mrCall(server.Request{Cmd: "request_reviews", Ref: ref})
}

func (c *Client) NewSpace(text, repo string) (space.Space, error) {
	var s space.Space
	return s, c.call(server.Request{Cmd: "space_new", Text: text, Project: repo}, &s)
}

func (c *Client) AddRepo(_ context.Context, path string) (string, error) {
	var project string
	return project, c.call(server.Request{Cmd: "add_repo", Text: path}, &project)
}

func (c *Client) SpaceSend(id, text string) error {
	return c.call(server.Request{Cmd: "space_send", ID: id, Text: text}, nil)
}

func (c *Client) SpaceCreate(id string) error {
	return c.call(server.Request{Cmd: "space_create", ID: id}, nil)
}

func (c *Client) SpaceFromMR(ref string) (space.Space, error) {
	var s space.Space
	return s, c.call(server.Request{Cmd: "space_from_mr", Ref: ref}, &s)
}

func (c *Client) RevertMR(_ context.Context, ref string) (forge.MergeRequest, error) {
	var mr forge.MergeRequest
	return mr, c.call(server.Request{Cmd: "revert", Ref: ref}, &mr)
}

func (c *Client) OpenableWorktrees(_ context.Context) ([]sweep.Worktree, error) {
	var trees []sweep.Worktree
	return trees, c.call(server.Request{Cmd: "openable_worktrees"}, &trees)
}

func (c *Client) SpaceAdopt(_ context.Context, path string) (space.Space, error) {
	var s space.Space
	return s, c.call(server.Request{Cmd: "space_adopt", Text: path}, &s)
}

func (c *Client) SpaceSync(id string) error {
	return c.call(server.Request{Cmd: "space_sync", ID: id}, nil)
}

func (c *Client) SpacePrepare(id string) error {
	return c.call(server.Request{Cmd: "space_prepare", ID: id}, nil)
}

func (c *Client) SpaceShip(id string, opts space.ShipOptions) error {
	return c.call(server.Request{Cmd: "space_ship", ID: id, Ship: opts}, nil)
}

func (c *Client) SpacePark(id string) error {
	return c.call(server.Request{Cmd: "space_park", ID: id}, nil)
}

func (c *Client) SpaceStop(id string) error {
	return c.call(server.Request{Cmd: "space_stop", ID: id}, nil)
}

func (c *Client) SpaceDiscard(id string) error {
	return c.call(server.Request{Cmd: "space_discard", ID: id}, nil)
}

func (c *Client) SpaceDiff(_ context.Context, id string) (string, error) {
	var diff string
	return diff, c.call(server.Request{Cmd: "space_diff", ID: id}, &diff)
}

func (c *Client) CycleRepoProfile(project string) {
	_ = c.call(server.Request{Cmd: "cycle_repo_profile", Project: project}, nil)
}

func (c *Client) SetActiveProfile(id string) {
	_ = c.call(server.Request{Cmd: "set_active_profile", ID: id}, nil)
}

func (c *Client) ToggleAuto() { _ = c.call(server.Request{Cmd: "toggle_auto"}, nil) }

func (c *Client) MarkAccountsSeen() { _ = c.call(server.Request{Cmd: "mark_accounts_seen"}, nil) }

func (c *Client) ActiveProfile() config.Profile { return c.View().ActiveProfile() }

func (c *Client) AgentProfile(project string) config.Profile { return c.View().AgentProfile(project) }

func (c *Client) AutoActive() bool { return c.View().AutoActive() }

func (c *Client) NewEpic(text, repo string) (space.Space, error) {
	var s space.Space
	return s, c.call(server.Request{Cmd: "epic_new", Text: text, Project: repo}, &s)
}

func (c *Client) EpicSend(id, repo, branch string) (space.Space, error) {
	var s space.Space
	return s, c.call(server.Request{Cmd: "epic_send", ID: id, Project: repo, Ref: branch}, &s)
}

func (c *Client) EpicMerge(id, repo, branch string) error {
	return c.call(server.Request{Cmd: "epic_merge", ID: id, Project: repo, Ref: branch}, nil)
}

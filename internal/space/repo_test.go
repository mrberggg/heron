package space

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProjectFromRemote(t *testing.T) {
	for remote, want := range map[string][2]string{
		"git@gitlab.example.com:acme/web.git":       {"acme/web", "gitlab.example.com"},
		"https://gitlab.example.com/acme/api.git":   {"acme/api", "gitlab.example.com"},
		"ssh://git@gitlab.example.com/acme/sdk.git": {"acme/sdk", "gitlab.example.com"},
	} {
		project, host := projectFromRemote(remote)
		if project != want[0] || host != want[1] {
			t.Errorf("projectFromRemote(%q) = %q, %q", remote, project, host)
		}
	}
}

func TestFindClones(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clone := func(dir, remote string) {
		t.Helper()
		path := filepath.Join(home, dir)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
			if out, err := exec.Command("git", append([]string{"-C", path}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s", args, out)
			}
		}
	}
	clone("code/web", "git@gitlab.example.com:acme/web.git")
	clone("code/group/api", "https://gitlab.example.com/acme/api.git")
	clone("code/other", "git@github.com:acme/web.git")
	got := FindClones(context.Background(), "gitlab.example.com", []string{"acme/web", "acme/api", "acme/sdk"})
	if got["acme/web"] != "~/code/web" || got["acme/api"] != "~/code/group/api" || got["acme/sdk"] != "" {
		t.Fatalf("FindClones = %v", got)
	}
}

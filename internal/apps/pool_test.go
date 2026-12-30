package apps

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestRestartAppsOfThePool(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const other = "services:\n  x:\n    image: x\n"
	for _, n := range []string{"media", "nopool", "rec", "off", "crashed", "once"} {
		if err := e.m.Create(ctx, Input{Name: n, Compose: other}, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.m.SetRunning(ctx, "off", false); err != nil {
		t.Fatal(err)
	}
	with := func(app, state, status, source string) Container {
		c := running(app, app+"-id", state)
		c.Status = status
		c.Mounts = append(c.Mounts, struct {
			Type        string `json:"Type"`
			Source      string `json:"Source"`
			Destination string `json:"Destination"`
		}{"bind", source, "/x"})
		return c
	}
	e.eng.containers = []Container{
		with("media", "running", "Up", "/mnt/user/media"),
		with("nopool", "running", "Up", "/mnt/username"),
		with("rec", "running", "Up", "/mnt/user"),
		with("off", "exited", "Exited (143)", "/mnt/user/off"),
		with("crashed", "exited", "Exited (1)", "/mnt"),
		with("once", "exited", "Exited (0) 1 hour ago", "/mnt/user/once"),
	}
	using := e.m.UsingPath(ctx, "/mnt/user")
	slices.Sort(using)
	if want := []string{"crashed", "media", "rec"}; !slices.Equal(using, want) {
		t.Fatalf("using %q", using)
	}
	e.calls = nil
	done, left, failed := e.m.RestartNow(ctx, using, func(id string) bool { return id == "rec-id" })
	if !slices.Equal(done, []string{"crashed", "media"}) || !slices.Equal(left, []string{"rec"}) || failed != nil {
		t.Errorf("done %q left %q failed %q", done, left, failed)
	}
	if n := strings.Count(e.joined(), " restart"); n != 2 {
		t.Errorf("calls:\n%s", e.joined())
	}
}

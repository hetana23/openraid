package apps

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// UsingPath are the apps, in start order, that run (or crashed) with a
// folder of dir inside: a container keeps the mount it started with, so
// after dir was mounted anew it only sees the old one until it restarts.
func (m *Manager) UsingPath(ctx context.Context, dir string) []string {
	names := m.Names()
	if len(names) == 0 || !m.engineUp(ctx) {
		return nil
	}
	cs, err := m.Engine.Containers(ctx)
	if err != nil {
		slog.Warn("apps that use the pool", "err", err)
		return nil
	}
	use := map[string]bool{}
	for _, c := range cs {
		crashed := (c.State == "exited" || c.State == "created") && !strings.HasPrefix(c.Status, "Exited (0)")
		if c.State != "running" && c.State != "restarting" && c.State != "paused" && !crashed {
			continue
		}
		for _, v := range c.Mounts {
			if v.Source != "" && (within(v.Source, dir) || within(dir, v.Source)) {
				use[c.Labels["com.docker.compose.project"]] = true
			}
		}
	}
	return slices.DeleteFunc(m.startOrder(names), func(n string) bool { return !use[n] || m.stoppedByUser(n) })
}

// within: p is dir or below it.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// RestartNow restarts apps one after the other and waits for them. busy
// says that a container must not be interrupted now (it records). It returns
// the restarted apps, those still to do and those that failed (their row in
// the app list says why).
func (m *Manager) RestartNow(ctx context.Context, names []string, busy func(containerID string) bool) (done, left, failed []string) {
	for _, n := range names {
		if ctx.Err() != nil || m.records(ctx, n, busy) || !m.begin(n, "restart") {
			left = append(left, n)
			continue
		}
		err := m.restartHeld(ctx, n)
		m.end(n, err)
		if err != nil {
			slog.Error("app restart after the pool came back", "app", n, "err", err)
			if ctx.Err() != nil {
				left = append(left, n)
			} else {
				failed = append(failed, n)
			}
			continue
		}
		done = append(done, n)
	}
	return done, left, failed
}

// records: a container of the app, or of one that restarts with it, is busy.
func (m *Manager) records(ctx context.Context, name string, busy func(string) bool) bool {
	cs, err := m.Engine.Containers(ctx)
	if err != nil {
		return false
	}
	apps := append([]string{name}, m.dependents(name)...)
	return slices.ContainsFunc(cs, func(c Container) bool {
		return slices.Contains(apps, c.Labels["com.docker.compose.project"]) && c.State == "running" && busy(c.ID)
	})
}

func (m *Manager) restartHeld(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	release, err := m.hold(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	p, err := m.Locate()
	if err != nil {
		return err
	}
	paused := false
	if cs, err := m.Engine.Containers(ctx); err == nil {
		paused = slices.ContainsFunc(cs, func(c Container) bool {
			return c.Labels["com.docker.compose.project"] == name && c.State == "paused"
		})
	}
	if paused {
		_ = m.compose(ctx, p, name, "unpause")
	}
	if err := m.compose(ctx, p, name, "restart"); err != nil {
		return err
	}
	m.rejoin(ctx, p, name)
	if paused {
		return m.compose(ctx, p, name, "pause")
	}
	return nil
}

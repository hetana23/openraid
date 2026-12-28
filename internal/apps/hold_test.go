package apps

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/sysexec"
)

// The VPN and the app that goes through it are updated at the same time
// (seen on a real NAS: the app's update and its reconnection collided).
func TestConnectedAppsChangeOneAfterTheOther(t *testing.T) {
	settle = time.Millisecond
	defer func() { settle = 0 }()
	for _, first := range []string{"gluetun", "qbittorrent"} {
		e := newEnv(t)
		ctx := context.Background()
		for _, in := range []Input{{Name: "gluetun", Compose: gluetunApp}, {Name: "qbittorrent", Compose: qbitApp}} {
			if err := e.m.Create(ctx, in, true); err != nil {
				t.Fatal(err)
			}
		}
		e.eng.containers = []Container{running("gluetun", "g", "running"), running("qbittorrent", "q", "running")}

		var mu sync.Mutex
		var ups []string // the order the containers changed in
		busy := map[string]bool{}
		pulled := make(chan struct{})
		run := func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
			app := ""
			if i := slices.Index(args, "-p"); i >= 0 {
				app = args[i+1]
			}
			switch {
			case slices.Contains(args, "pull") && app == "qbittorrent":
				close(pulled) // the app is ready long before the VPN
			case slices.Contains(args, "pull"):
				<-pulled
				time.Sleep(20 * time.Millisecond)
			case slices.Contains(args, "up"):
				mu.Lock()
				if busy[app] {
					t.Errorf("%s is recreated twice at once", app)
				}
				busy[app] = true
				ups = append(ups, app)
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				busy[app] = false
				mu.Unlock()
			}
			return sysexec.Result{}, nil
		}
		e.m.Run = run
		e.m.Stream = func(ctx context.Context, _ func(string), name string, args ...string) (sysexec.Result, error) {
			return run(ctx, name, args...)
		}
		var wg sync.WaitGroup
		e.m.Async = func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
		second := map[string]string{"gluetun": "qbittorrent", "qbittorrent": "gluetun"}[first]
		for _, n := range []string{first, second} {
			if err := e.m.ApplyUpdate(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
		wg.Wait()
		// The VPN, the app reconnected to it, then the app's own update.
		if got := strings.Join(ups, " "); got != "gluetun qbittorrent qbittorrent" {
			t.Errorf("%s pressed first: %s", first, got)
		}
		e.m.mu.Lock()
		if len(e.m.errs)+len(e.m.held)+len(e.m.ops) != 0 {
			t.Errorf("left over: %v %v %v", e.m.errs, e.m.held, e.m.ops)
		}
		e.m.mu.Unlock()
	}
}

// Waiting ends with the operation's time; nothing stays held.
func TestHoldGivesUp(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, in := range []Input{{Name: "gluetun", Compose: gluetunApp}, {Name: "qbittorrent", Compose: qbitApp}} {
		if err := e.m.Create(ctx, in, true); err != nil {
			t.Fatal(err)
		}
	}
	release, err := e.m.hold(ctx, "gluetun")
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := e.m.hold(short, "qbittorrent"); err == nil || !strings.Contains(err.Error(), "시간 초과") {
		t.Errorf("held twice: %v", err)
	}
	release()
	if release, err = e.m.hold(ctx, "qbittorrent"); err != nil {
		t.Fatal(err)
	}
	release()
	if len(e.m.held) != 0 {
		t.Errorf("still held: %v", e.m.held)
	}
}

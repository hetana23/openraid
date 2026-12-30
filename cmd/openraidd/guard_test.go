package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/notify"
)

type fakeNAS struct {
	broken, stays bool
	recording     bool
	fell          bool
	did, told     []string
}

func (f *fakeNAS) CheckPool() bool   { return f.broken }
func (f *fakeNAS) PoolMount() string { return "/mnt/user" }
func (f *fakeNAS) WithPool(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}
func (f *fakeNAS) RemountPool(context.Context) error {
	f.did = append(f.did, "remount")
	if f.stays {
		return errors.New("no")
	}
	f.broken = false
	return nil
}
func (f *fakeNAS) Watch(context.Context) bool                 { return f.fell }
func (f *fakeNAS) Stop(context.Context) error                 { f.did = append(f.did, "stop"); return nil }
func (f *fakeNAS) Apply(context.Context) error                { f.did = append(f.did, "apply"); return nil }
func (f *fakeNAS) UsingPath(context.Context, string) []string { return []string{"media", "rec"} }
func (f *fakeNAS) RestartNow(_ context.Context, names []string, _ func(string) bool) (done, left, failed []string) {
	for _, n := range names {
		if n == "rec" && f.recording {
			left = append(left, n)
			continue
		}
		f.did = append(f.did, "restart "+n)
		done = append(done, n)
	}
	return
}

func TestGuard(t *testing.T) {
	f := &fakeNAS{broken: true, recording: true}
	now := time.Now()
	g := &guard{pool: f, shares: f, apps: f, now: func() time.Time { return now },
		notify: func(_ notify.Level, title, msg string) { f.told = append(f.told, title+": "+msg) }}
	ctx := context.Background()
	g.checkPool(ctx)
	if want := []string{"stop", "remount", "apply", "restart media"}; !slices.Equal(f.did, want) {
		t.Errorf("did %q", f.did)
	}
	if len(f.told) != 1 || !strings.Contains(f.told[0], "media") || !strings.Contains(f.told[0], "다시 시작할 앱: rec") {
		t.Errorf("told %q", f.told)
	}
	f.did = nil
	g.restartWaiting(ctx) // still recording
	f.recording = false
	g.restartWaiting(ctx)
	g.restartWaiting(ctx)
	if !slices.Equal(f.did, []string{"restart rec"}) {
		t.Errorf("after the recording: %q", f.did)
	}

	// It does not come back: three tries an hour, no success message.
	f.did, f.broken, f.stays = nil, true, true
	for range 6 {
		g.checkPool(ctx)
	}
	if n := len(f.did); n != 4 || len(f.told) != 1 { // two more tries of stop+remount
		t.Errorf("did %q, told %q", f.did, f.told)
	}
	now = now.Add(61 * time.Minute)
	f.stays = false
	g.checkPool(ctx)
	if f.broken || len(f.told) != 2 {
		t.Error("tries again an hour later")
	}

	f.fell = true
	g.checkShares(ctx)
	g.checkShares(ctx)
	if len(f.told) != 3 {
		t.Errorf("a restart of file sharing is told once an hour: %q", f.told)
	}
}

func TestAliveLoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Setenv("NOTIFY_SOCKET", path)
	t.Setenv("WATCHDOG_USEC", strconv.Itoa(50_000)) // looks every 10 ms
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	looks := make(chan struct{}, 100)
	n := 0
	go aliveLoop(ctx, func(context.Context) error {
		n++
		looks <- struct{}{}
		if n > 1 {
			return errors.New("hangs")
		}
		return nil
	})
	b := make([]byte, 64)
	_ = l.SetReadDeadline(time.Now().Add(5 * time.Second))
	if k, err := l.Read(b); err != nil || string(b[:k]) != "WATCHDOG=1" {
		t.Fatalf("%q %v", b[:k], err)
	}
	for range 4 {
		<-looks
	}
	_ = l.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := l.Read(b); err == nil {
		t.Error("says it is alive although the web UI does not answer")
	}
}

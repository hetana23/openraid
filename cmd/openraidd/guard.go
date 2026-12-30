package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/notify"
	"github.com/openraid/openraid/internal/storage/snapraid"
)

// guard brings back what the NAS cannot do without when it dies by itself:
// the pool (/mnt/user) with the apps that use it, and file sharing. What it
// cannot repair is reported as a problem (Array, shares.Trouble).
type guard struct {
	pool interface {
		CheckPool() bool
		PoolMount() string
		WithPool(ctx context.Context, fn func(ctx context.Context) error) error
		RemountPool(ctx context.Context) error
	}
	shares interface {
		Watch(ctx context.Context) (fell bool)
		Stop(ctx context.Context) error
		Apply(ctx context.Context) error
	}
	apps interface {
		UsingPath(ctx context.Context, dir string) []string
		RestartNow(ctx context.Context, names []string, busy func(containerID string) bool) (done, left, failed []string)
	}
	notify  func(level notify.Level, title, msg string)
	records func(containerID string) bool
	now     func() time.Time

	repairs   []time.Time // of the pool, in the last hour
	waiting   []string    // apps to restart when they finished recording
	toldSMB   time.Time
	toldLimit bool
}

const (
	guardEvery  = 10 * time.Second
	maxRepairs  = 3 // of the pool per hour: more means something else is wrong
	repairLimit = 15 * time.Minute
)

func (g *guard) run(ctx context.Context) {
	t := time.NewTicker(guardEvery)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.checkPool(ctx)
		if n%3 == 0 {
			g.checkShares(ctx)
			g.restartWaiting(ctx)
		}
	}
}

func (g *guard) checkPool(ctx context.Context) {
	if !g.pool.CheckPool() {
		return
	}
	now := g.now()
	for len(g.repairs) > 0 && now.Sub(g.repairs[0]) > time.Hour {
		g.repairs = g.repairs[1:]
	}
	if len(g.repairs) >= maxRepairs {
		if !g.toldLimit {
			g.toldLimit = true
			slog.Error("the pool keeps breaking; not repaired again for now")
		}
		return
	}
	g.toldLimit = false
	slog.Error("the pool lost its program (mergerfs); connecting it again", "pool", g.pool.PoolMount())
	var done, failed []string
	err := g.pool.WithPool(ctx, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, repairLimit)
		defer cancel()
		if !g.pool.CheckPool() { // stopped or started meanwhile
			return snapraid.ErrPoolInUse
		}
		g.repairs = append(g.repairs, now)
		if err := g.shares.Stop(ctx); err != nil {
			slog.Warn("stop sharing before the pool repair", "err", err)
		}
		if err := g.pool.RemountPool(ctx); err != nil {
			return err
		}
		if err := g.shares.Apply(ctx); err != nil {
			slog.Error("sharing after the pool repair", "err", err)
		}
		done, g.waiting, failed = g.apps.RestartNow(ctx, g.apps.UsingPath(ctx, g.pool.PoolMount()), g.records)
		return nil
	})
	switch {
	case errors.Is(err, snapraid.ErrPoolInUse):
		return // the next look decides
	case err != nil:
		slog.Error("the pool is still broken", "err", err)
		return
	}
	slog.Info("the pool is back", "apps", done, "waiting", g.waiting, "failed", failed)
	msg := "저장소 풀이 갑자기 끊겨 자동으로 다시 연결했습니다. 디스크의 파일은 그대로입니다. 그 순간에 쓰던 파일은 확인하세요."
	if len(done) > 0 {
		msg += " 다시 시작한 앱: " + strings.Join(done, ", ") + "."
	}
	if len(g.waiting) > 0 {
		msg += " 녹화나 다른 작업이 끝나면 다시 시작할 앱: " + strings.Join(g.waiting, ", ") + "."
	}
	if len(failed) > 0 {
		msg += " 다시 시작하지 못한 앱: " + strings.Join(failed, ", ") + " (Docker 화면에서 확인하세요)."
	}
	g.notify(notify.LevelWarning, "저장소 풀을 다시 연결함", msg)
}

func (g *guard) checkShares(ctx context.Context) {
	fell := false
	// Not while the array starts or stops: that switches sharing itself.
	_ = g.pool.WithPool(ctx, func(ctx context.Context) error {
		fell = g.shares.Watch(ctx)
		return nil
	})
	if fell && (g.toldSMB.IsZero() || g.now().Sub(g.toldSMB) > time.Hour) {
		g.toldSMB = g.now()
		g.notify(notify.LevelWarning, "파일 공유가 꺼졌었음", "파일 공유 서비스가 갑자기 꺼져 자동으로 다시 켰습니다. 복사하던 파일이 있으면 확인하세요.")
	}
}

func (g *guard) restartWaiting(ctx context.Context) {
	if len(g.waiting) == 0 {
		return
	}
	_ = g.pool.WithPool(ctx, func(ctx context.Context) error {
		// Not those the user stopped meanwhile.
		using := g.apps.UsingPath(ctx, g.pool.PoolMount())
		names := slices.DeleteFunc(slices.Clone(g.waiting), func(n string) bool { return !slices.Contains(using, n) })
		_, left, failed := g.apps.RestartNow(ctx, names, g.records)
		if len(left) != len(g.waiting) {
			slog.Info("apps restarted after the pool repair", "still waiting", left, "failed", failed)
		}
		g.waiting = left
		return nil
	})
}

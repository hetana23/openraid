package snapraid

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"
	"time"
)

// The pool is a program (mergerfs). When it dies, /mnt/user stays in the
// mount table but nothing in it opens ("Transport endpoint is not
// connected"), and systemd still calls the unit active.

// ErrPoolInUse: the array is being started, stopped or repaired.
var ErrPoolInUse = errors.New("the array is being started or stopped")

const poolProblem = "저장소 풀이 끊겨 공유 폴더와 앱이 파일을 열 수 없습니다. 디스크의 파일은 그대로입니다 — 자동으로 다시 연결합니다. 몇 분 뒤에도 그대로면 서버를 다시 시작하세요"

func statPool(p string) error {
	_, err := os.Stat(p)
	return err
}

// CheckPool looks whether the mounted pool has lost its program; Array
// reports the last result. A pool that does not answer in time is not
// "broken": its disk may be slow or waking up.
func (b *Backend) CheckPool() bool {
	broken := false
	if mounts, err := b.mounts(); err == nil {
		if _, up := mounts[b.layout.Pool.Mount]; up {
			b.mu.Lock()
			if b.poolAnswer == nil {
				answer := make(chan error, 1)
				b.poolAnswer = answer
				go func() { answer <- b.statPool(b.layout.Pool.Mount) }()
			}
			answer := b.poolAnswer
			b.mu.Unlock()
			select {
			case err := <-answer:
				broken = errors.Is(err, syscall.ENOTCONN)
				b.mu.Lock()
				b.poolAnswer = nil
				b.mu.Unlock()
			case <-time.After(b.poolWait):
			}
		}
	}
	b.mu.Lock()
	b.poolBroken = broken
	b.mu.Unlock()
	return broken
}

// WithPool runs fn while the array is neither started nor stopped. A stop
// does not wait for fn: it cancels fn's context first.
func (b *Backend) WithPool(ctx context.Context, fn func(ctx context.Context) error) error {
	if !b.opMu.TryLock() {
		return ErrPoolInUse
	}
	defer b.opMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.mu.Lock()
	b.cancelOp = cancel
	b.mu.Unlock()
	return fn(ctx)
}

// lockOp takes the array for a start or stop.
func (b *Backend) lockOp() {
	b.mu.Lock()
	if b.cancelOp != nil {
		b.cancelOp()
	}
	b.mu.Unlock()
	b.opMu.Lock()
}

// RemountPool connects a broken pool again. Call it inside WithPool, with
// the services that serve the pool stopped.
func (b *Backend) RemountPool(ctx context.Context) error {
	unit, dir := MountUnitName(b.layout.Pool.Mount), b.layout.Pool.Mount
	err := b.systemctl(ctx, "restart", unit)
	if err != nil || b.CheckPool() {
		// A program still has a file or folder of the dead pool open.
		slog.Warn("pool remount; detaching the old one", "err", err)
		if r, uerr := b.run(ctx, "umount", "-l", dir); uerr != nil || r.ExitCode != 0 {
			slog.Warn("detach the dead pool", "err", uerr, "output", string(r.Output))
		}
		if err := b.systemctl(ctx, "restart", unit); err != nil {
			return err
		}
	}
	mounts, err := b.mounts()
	if err != nil {
		return err
	}
	if _, up := mounts[dir]; !up || b.CheckPool() {
		return fmt.Errorf("%s is still not connected", dir)
	}
	return nil
}

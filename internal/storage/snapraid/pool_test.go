package snapraid

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

func TestBrokenPoolIsReportedAndRemounted(t *testing.T) {
	e := newEnv(t)
	e.mountAll()
	ctx := context.Background()
	dead := false
	e.b.statPool = func(string) error {
		if dead {
			return &syscallErr{syscall.ENOTCONN}
		}
		return nil
	}
	told := func() bool {
		a, err := e.b.Array(ctx)
		if err != nil {
			t.Fatal(err)
		}
		has := slices.Contains(a.Problems, poolProblem)
		if has != (a.State == storage.ArrayDegraded) {
			t.Errorf("state %s, problems %q", a.State, a.Problems)
		}
		return has
	}
	if e.b.CheckPool() || told() {
		t.Error("a healthy pool")
	}
	dead = true
	if !e.b.CheckPool() || !told() {
		t.Error("a dead pool is not reported")
	}

	// The first restart fails (a program holds the old mount): detach it.
	var calls []string
	e.b.run = func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if len(calls) == 1 {
			return sysexec.Result{ExitCode: 1, Output: []byte("target is busy")}, nil
		}
		dead = name != "systemctl"
		return sysexec.Result{}, nil
	}
	if err := e.b.RemountPool(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"systemctl restart mnt-user.mount", "umount -l /mnt/user", "systemctl restart mnt-user.mount"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q", calls)
	}
	if told() {
		t.Error("still reported after the repair")
	}

	// A slow answer (a disk waking up) is not a dead pool, and there is only
	// one look at a time.
	hold, looks := make(chan struct{}), 0
	e.b.poolWait = time.Millisecond
	e.b.statPool = func(string) error { looks++; <-hold; return nil }
	if e.b.CheckPool() || e.b.CheckPool() {
		t.Error("slow is not broken")
	}
	close(hold)
	e.b.poolWait = time.Second
	if e.b.CheckPool() || looks != 1 {
		t.Errorf("%d looks", looks)
	}
}

// Stopping the array ends a repair instead of waiting for it.
func TestStopCancelsARepair(t *testing.T) {
	e := newEnv(t)
	e.mountAll()
	started, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- e.b.WithPool(context.Background(), func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-started
	if err := e.b.WithPool(context.Background(), func(context.Context) error { return nil }); !errors.Is(err, ErrPoolInUse) {
		t.Errorf("second repair: %v", err)
	}
	if err := e.b.Stop(context.Background(), func(storage.Progress) {}); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("repair ended with %v", err)
	}
}

type syscallErr struct{ error }

func (e *syscallErr) Unwrap() error { return e.error }

package apps

import (
	"context"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/sysexec"
)

func TestPullProgress(t *testing.T) {
	var p pull
	last := 0.0
	step := func(line string, low, high float64, bytes int64) {
		t.Helper()
		if !p.line(line) {
			t.Fatalf("not read: %q", line)
		}
		f, n := p.progress()
		if f < low || f > high || n != bytes {
			t.Errorf("%q: %.3f %d, want %.2f-%.2f %d", line, f, n, low, high, bytes)
		}
		last = f
	}
	step(" 4f4fb700ef54 Already exists ", 0, 0, 0)
	step(" 710f3da1112f Pulling fs layer ", 0, 0, 0)
	step(" 4bda9ae471e2 Waiting ", 0, 0, 0)
	step(" 4bda9ae471e2 Downloading [=====>     ]  6MB/12MB", .17, .18, 6e6) // the other one counts as 12 MB
	step(" 710f3da1112f Downloading [>          ]  40kB/4MB", .26, .27, 6.04e6)
	step(" 710f3da1112f Download complete ", .43, .44, 10e6)
	step(" 4bda9ae471e2 Extracting [=====>      ]  6MB/12MB", .81, .82, 16e6)
	step(" 710f3da1112f Pull complete ", .88, .89, 16e6)
	step(" 4bda9ae471e2 Pull complete ", 1, 1, 16e6)
	for _, s := range []string{" a Pulling ", " web Pulled ", "Error response from daemon: x", ""} {
		if p.line(s) {
			t.Errorf("read as a layer: %q", s)
		}
	}
	if last != 1 {
		t.Error("not complete at the end")
	}
}

func TestUpdateRun(t *testing.T) {
	settle = 0
	e := newEnv(t)
	ctx := context.Background()
	for _, n := range []string{"a", "b"} {
		e.m.Create(ctx, Input{Name: n, Compose: strings.ReplaceAll(whoami, "8081", map[string]string{"a": "8081", "b": "8082"}[n])}, false)
	}
	e.eng.containers = []Container{running("a", "c1", "running"), running("b", "c2", "running")}
	var later []func()
	e.m.Async = func(f func()) { later = append(later, f) }
	get := func(n string) *UpdateProgress {
		l, _ := e.m.List(ctx)
		for _, a := range l {
			if a.Name == n {
				return a.Update
			}
		}
		return nil
	}
	if get("a") != nil {
		t.Error("progress without an update")
	}
	// During the pull of b, a has finished: both belong to the same run.
	e.m.Stream = func(_ context.Context, line func(string), _ string, args ...string) (sysexec.Result, error) {
		line(" 4bda9ae471e2 Downloading [=====>     ]  6MB/12MB")
		n := args[1]
		if p := get(n); p == nil || p.State != "running" || p.Stage != "pull" || p.Percent != 28 || p.Bytes != 6e6 {
			t.Errorf("%s while pulling: %+v", n, p)
		}
		if n == "b" {
			if p := get("a"); p == nil || p.State != "done" || p.Percent != 100 {
				t.Errorf("a while b is pulled: %+v", p)
			}
			return sysexec.Result{ExitCode: 1, Output: []byte("denied")}, nil
		}
		return sysexec.Result{}, nil
	}
	start := func(n string) {
		t.Helper()
		if err := e.m.ApplyUpdate(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	work := func() {
		l := later
		later = nil
		for _, f := range l {
			f()
		}
	}
	later = nil
	start("a")
	start("b")
	work()
	if p := get("b"); p == nil || p.State != "failed" {
		t.Errorf("b: %+v", p)
	}
	// The next run starts empty.
	start("a")
	if p := get("b"); p != nil {
		t.Errorf("b is still in the new run: %+v", p)
	}
	work()
}

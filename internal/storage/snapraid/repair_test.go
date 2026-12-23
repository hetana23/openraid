package snapraid

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

// SnapRAID's words, captured with real files.
func TestRepair(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.mountAll()
	check := "Checking...\n11%, 0 MB          \runrecoverable tv/a\nrecoverable it\\'s\\ b\n100% completed, 3 MB accessed in 0:00\n"
	run := e.b.run
	e.b.run = func(ctx context.Context, name string, args ...string) (sysexec.Result, error) {
		if strings.HasSuffix(strings.Join(args, " "), "-e check") {
			return sysexec.Result{Output: []byte(check), ExitCode: 1}, nil
		}
		return run(ctx, name, args...)
	}
	p, err := e.b.PlanOp(ctx, OpRepair, nil)
	if err != nil || !strings.Contains(p.Steps[0].Title, "1개") || !strings.Contains(p.Steps[0].Title, "it's b") || !strings.Contains(strings.Join(p.Warnings, "\n"), "그대로 둡니다: tv/a") {
		t.Fatalf("%+v %v", p, err)
	}

	// The lost file keeps its name and content.
	dir := filepath.Join(e.b.root+e.b.layout.Data[0].Dir, "tv")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.unrecoverable"), []byte("bad"), 0o644)
	var ran []string
	exit := 1
	e.b.lineRun = func(_ context.Context, line func(string), _ string, args ...string) (sysexec.Result, error) {
		ran = append(ran, strings.Join(args[2:], " "))
		if args[len(args)-1] != "fix" {
			return sysexec.Result{}, nil
		}
		if exit == 1 {
			line("unrecoverable tv/a")
		}
		line("recovered it\\'s\\ b")
		return sysexec.Result{ExitCode: exit}, nil
	}
	err = e.b.ApplyOp(ctx, p, func(storage.Progress) {})
	if err == nil || !strings.Contains(err.Error(), "파일 1개를 되살렸고, 1개는") {
		t.Errorf("%v", err)
	}
	if c, _ := os.ReadFile(filepath.Join(dir, "a")); string(c) != "bad" {
		t.Errorf("lost file: %q", c)
	}
	if strings.Join(ran, "|") != "-e fix|-p bad scrub" {
		t.Errorf("ran %q", ran)
	}
	exit = 0
	if err := e.b.ApplyOp(ctx, p, func(storage.Progress) {}); err != nil {
		t.Error(err)
	}
	var r *storage.RefusedError
	check = "Checking...\n"
	if _, err := e.b.PlanOp(ctx, OpRepair, nil); !errors.As(err, &r) {
		t.Errorf("nothing damaged: %v", err)
	}
}

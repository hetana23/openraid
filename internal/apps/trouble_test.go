package apps

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/sysexec"
)

func TestTroubles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	names := []string{"loop", "exits", "oom", "sick", "job", "fine", "stopped", "slow"}
	for _, n := range names {
		if err := e.m.Create(ctx, Input{Name: n, Compose: "services:\n  a:\n    image: x\n"}, true); err != nil {
			t.Fatal(err)
		}
	}
	e.m.mark("stopped", "stopped", true)
	run := e.m.Run
	e.m.Run = func(ctx context.Context, name string, args ...string) (sysexec.Result, error) {
		if slices.Contains(args, "logs") {
			return sysexec.Result{Output: []byte("a-1  | starting\na-1  | mkdir: Permission denied\n")}, nil
		}
		return run(ctx, name, args...)
	}
	now := time.Now()
	e.m.now = func() time.Time { return now }
	look := func(status map[string]string) string {
		e.eng.containers = nil
		for n, s := range status {
			state := "running"
			if strings.HasPrefix(s, "Exited") {
				state = "exited"
			} else if strings.HasPrefix(s, "Restarting") {
				state = "restarting"
			}
			e.eng.containers = append(e.eng.containers, Container{ID: n, State: state, Status: s, Labels: map[string]string{"com.docker.compose.project": n}})
		}
		out := strings.Join(e.m.Troubles(ctx), "\n")
		now = now.Add(2 * time.Minute)
		return out
	}
	bad := map[string]string{"loop": "Restarting (1) 3 seconds ago", "exits": "Exited (3) 5 minutes ago", "oom": "Restarting (137) 1 second ago", "sick": "Up 2 hours (unhealthy)",
		"job": "Exited (0) 1 hour ago", "fine": "Up 3 days", "stopped": "Exited (143) 1 hour ago", "slow": "Up 5 seconds"}
	if got := look(bad); got != "" {
		t.Errorf("first look already complains: %s", got)
	}
	got := look(bad)
	for _, want := range []string{"앱 loop: 켜지자마자", "앱 exits: 스스로 꺼졌습니다 (종료 코드 3)", "앱 oom: 켜지자마자 꺼지기를 반복합니다. 메모리", "앱 sick: 켜져 있지만", "공유 계정으로 실행", "마지막 로그: mkdir: Permission denied"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n") + 1; n != 4 {
		t.Errorf("%d troubles, want 4:\n%s", n, got)
	}
	// Caught in the second it runs: still the same trouble, same words.
	bad["loop"] = "Up Less than a second"
	if again := look(bad); again != got {
		t.Errorf("changed:\n%s", again)
	}
	if l, _ := e.m.List(ctx); !slices.ContainsFunc(l, func(a App) bool { return a.Name == "loop" && a.Trouble != "" }) {
		t.Error("not in the list")
	}
	for _, n := range names {
		bad[n] = "Up 3 minutes"
	}
	if got := look(bad); got != "" {
		t.Errorf("after recovery: %s", got)
	}
}

func TestMakeShareDirs(t *testing.T) {
	e := newEnv(t)
	e.m.Root = t.TempDir()
	os.MkdirAll(filepath.Join(e.m.Root, "mnt/user/movie"), 0o755)
	var owned []string
	e.m.Chown = func(p string) error { owned = append(owned, strings.TrimPrefix(p, e.m.Root)); return nil }
	f := composeFile{Services: map[string]service{"a": {Volumes: []any{"/mnt/user/movie:/m", "/mnt/user/gone/tv:/t", "/mnt/user/x.conf:/c", "/mnt/user/../../etc/no:/e", "/etc:/e"}}}}
	if err := e.m.makeShareDirs(f); err != nil || owned != nil {
		t.Fatalf("pool not known to be up: %v %v", owned, err)
	}
	e.m.PoolUp = func() bool { return true }
	if err := e.m.makeShareDirs(f); err != nil || !slices.Equal(owned, []string{"/mnt/user/gone", "/mnt/user/gone/tv"}) {
		t.Errorf("made %v, err %v", owned, err)
	}
}

func TestRootWriters(t *testing.T) {
	e := newEnv(t)
	add := func(n, body string) {
		if err := e.m.Create(context.Background(), Input{Name: n, Compose: "services:\n  a:\n    image: x\n" + body}, true); err != nil {
			t.Fatal(err)
		}
	}
	add("puid", "    environment: [PUID=65534]\n    volumes: [\"/mnt/user/a:/a\"]\n")
	add("good", "    user: nobody:users\n    volumes: [\"/mnt/user/a:/a\"]\n")
	add("none", "    volumes: [\"./a:/a\"]\n")
	if got := e.m.RootWriters(); !slices.Equal(got, []string{"puid"}) {
		t.Errorf("%v", got)
	}
	add("root", "    volumes: [\"/mnt/user/a:/a\"]\n")
	if got := e.m.RootWriters(); !slices.Equal(got, []string{"root"}) {
		t.Errorf("%v", got)
	}
}

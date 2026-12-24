package schedule

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCatchUp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "system")
	ran := map[string]int{}
	start := func(ctx context.Context) *Scheduler {
		s := NewScheduler(ctx)
		s.Path = filepath.Join(dir, "schedule.json")
		e := func(name, spec string, catch bool) Entry {
			return Entry{Name: name, Spec: spec, CatchUp: catch, Run: func() { ran[name]++ }}
		}
		if err := s.Set([]Entry{e("daily", "30 5 * * *", true), e("off", Off, true), e("sync", "0 3 * * *", false)}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Without the array nothing is written, and it is due again later.
	start(ctx).CatchUp()
	if _, err := os.Stat(dir); err == nil {
		t.Error("made the folder under the mount point")
	}
	os.Mkdir(dir, 0o755)
	s := start(ctx)
	s.CatchUp()
	s.CatchUp()
	start(ctx).CatchUp() // a restart on the same day
	if ran["daily"] != 2 || ran["off"] != 0 || ran["sync"] != 0 {
		t.Errorf("%v", ran)
	}

	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, time.Local) }
	for _, c := range []struct {
		last, now time.Time
		want      int
	}{
		{at(23, 5, 30), at(24, 9, 10), 1}, // off from 04:20 to 09:00
		{at(24, 9, 10), at(24, 20, 0), 0},
		{at(24, 9, 10), at(25, 4, 0), 0}, // not due yet
		{at(20, 9, 10), at(25, 9, 10), 1},
		{at(30, 0, 0), at(25, 4, 0), 1}, // the clock was wrong
	} {
		s.st.Ran["daily"] = c.last
		if got := s.missed(c.now); len(got) != c.want {
			t.Errorf("%v at %v: %d", c.last, c.now, len(got))
		}
	}

	// Cut short by a shutdown: due again.
	s.st.Ran["daily"] = at(1, 0, 0)
	cut, stop := context.WithCancel(context.Background())
	s.ctx = cut
	s.run(Entry{Name: "daily", CatchUp: true, Run: stop})
	if !s.st.Ran["daily"].Equal(at(1, 0, 0)) {
		t.Error("a task cut short counts as done")
	}
}

func TestOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	s := NewScheduler(t.Context())
	s.Path = p
	if !s.Once("os", "7") || s.Once("os", "7") {
		t.Error("once")
	}
	s = NewScheduler(t.Context())
	s.Path = p
	if s.Once("os", "7") || !s.Once("os", "8") {
		t.Error("across a restart")
	}
	os.WriteFile(p, []byte("{"), 0o600)
	s = NewScheduler(t.Context())
	s.Path = p
	if !s.Once("os", "8") {
		t.Error("a broken file")
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"os":"8"`) {
		t.Errorf("%s", b)
	}
}

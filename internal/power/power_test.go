package power

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/config"
)

func newEnv(t *testing.T) (*Manager, chan bool) {
	d := t.TempDir()
	if err := config.Save(filepath.Join(d, "c.yaml"), config.Default()); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "since_epoch"), []byte("1000\n"), 0o644)
	os.WriteFile(filepath.Join(d, "wakealarm"), nil, 0o644)
	m, off := New(filepath.Join(d, "c.yaml"), true, config.PowerSchedule{}), make(chan bool, 9)
	m.RTC, m.Shutdown, m.Notify = d, func() { off <- true }, func(string, string) {}
	m.started = time.Time{}
	return m, off
}

func isOff(c chan bool) bool {
	select {
	case <-c:
		return true
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

func at(h, m int) time.Time { return time.Date(2026, 12, 3, h, m, 5, 0, time.Local) }

func TestSave(t *testing.T) {
	m, _ := newEnv(t)
	var r *RefusedError
	for _, s := range []config.PowerSchedule{{Off: "1", On: "07:00"}, {Off: "07:00", On: "07:10"}, {Off: "07:10", On: "07:00"}, {Off: "07:00", On: "07:00"}, {Off: "07:00", OffDays: "17"}} {
		if err := m.Save(s); !errors.As(err, &r) {
			t.Errorf("%v: %v", s, err)
		}
	}
	m.Missed = func(in func(time.Time) bool) []string {
		if in(at(2, 15)) {
			return []string{"동기화 02:15"}
		}
		return nil
	}
	if err := m.Save(config.PowerSchedule{Off: "23:30", On: "07:00"}); !errors.As(err, &r) || !strings.Contains(r.Reason, "02:15") {
		t.Errorf("a missed sync: %v", err)
	}
	if err := m.Save(config.PowerSchedule{Off: "03:00", On: "07:00"}); err != nil {
		t.Error(err)
	}
	if err := m.Save(config.PowerSchedule{}); err != nil || m.Status().Off != "" {
		t.Error(err)
	}
}

func TestTick(t *testing.T) {
	m, off := newEnv(t)
	m.set = config.PowerSchedule{Off: "23:30", On: "07:00"}
	m.tick(at(23, 29))
	if isOff(off) {
		t.Error("too early")
	}
	busy := true
	m.Busy = func() bool { return busy }
	m.tick(at(23, 30))
	if isOff(off) {
		t.Error("must wait for the job")
	}
	busy = false
	m.tick(at(23, 59))
	if !isOff(off) {
		t.Error("off after the job")
	}
	// 7 h 0 min 55 s later, in the clock's own time.
	if b, _ := os.ReadFile(filepath.Join(m.RTC, "wakealarm")); string(b) != strconv.Itoa(1000+7*3600+55) {
		t.Errorf("alarm %s", b)
	}
	// Turned on at the switch-off minute: stays on.
	m.started = at(23, 29)
	m.tick(at(23, 30))
	if isOff(off) {
		t.Error("just started")
	}
	// No alarm, no shutdown.
	m.started = time.Time{}
	os.Remove(filepath.Join(m.RTC, "since_epoch"))
	m.tick(at(23, 30))
	if isOff(off) {
		t.Error("would never come back on")
	}
}

func TestRecording(t *testing.T) {
	m, off := newEnv(t)
	m.set = config.PowerSchedule{Off: "04:20", On: "09:00"}
	rec, told := "streamlink", 0
	m.Recording = func() string { return rec }
	m.Notify = func(string, string) { told++ }
	m.tick(at(4, 20))
	if isOff(off) || !m.Status().Waiting {
		t.Error("must wait for the recording")
	}
	rec = "" // a short break, then it goes on
	m.tick(at(5, 0))
	m.tick(at(5, 1))
	rec = "ffmpeg"
	m.tick(at(5, 2))
	rec = ""
	m.tick(at(5, 3))
	m.tick(at(5, 4))
	if isOff(off) {
		t.Error("too soon after the recording")
	}
	m.tick(at(5, 5))
	if !isOff(off) || m.Status().Waiting || told != 0 {
		t.Error("off after the recording", told)
	}
	// It goes on until morning: stays on and says so, once.
	rec = "streamlink"
	m.tick(at(4, 20))
	m.tick(at(8, 50))
	rec = ""
	for i := range 5 {
		m.tick(at(8, 51+i))
	}
	if isOff(off) || told != 1 || m.Status().Waiting {
		t.Error("stays on", told)
	}
}

func TestRecorders(t *testing.T) {
	for cmd, want := range map[string]string{
		"/usr/bin/python3 /usr/local/bin/streamlink -o x.ts url best": "streamlink",
		"/usr/local/bin/python3.12 -u -m yt_dlp url":                  "yt_dlp",
		"/usr/lib/jellyfin-ffmpeg/ffmpeg -i a":                        "ffmpeg",
		"node /usr/bin/minyami -d url":                                "minyami",
		"python -m app.main streamlink":                               "",
		"/usr/bin/tini -- /entrypoint.sh python -m app.main":          "",
		"grep ffmpeg": "",
		"python":      "",
		"python -m":   "",
	} {
		d := t.TempDir()
		os.MkdirAll(filepath.Join(d, "7"), 0o755)
		os.MkdirAll(filepath.Join(d, "2"), 0o755)
		os.WriteFile(filepath.Join(d, "2", "cmdline"), nil, 0o644)
		os.WriteFile(filepath.Join(d, "7", "cmdline"), []byte(strings.ReplaceAll(cmd, " ", "\x00")+"\x00"), 0o644)
		if got := recording(d); got != want {
			t.Errorf("%s: %q", cmd, got)
		}
	}
}

func TestDownloading(t *testing.T) {
	for _, c := range []struct{ cgroup, file, flags, want string }{
		{"0::/system.slice/docker-1.scope", "/downloads/a.mp4.part", "0100001", "a.mp4.part"},
		{"0::/system.slice/docker-1.scope", "/stage/ab.wav.part3", "02", "ab.wav.part3"},
		{"0::/system.slice/docker-1.scope", "/downloads/.RJ1.zip.partial", "01", ".RJ1.zip.partial"},
		{"0::/system.slice/docker-1.scope", "/downloads/a.mp4.part", "0100000", ""}, // only read
		{"0::/system.slice/docker-1.scope", "/downloads/.ab.parts", "02", ""},       // qBittorrent
		{"0::/system.slice/docker-1.scope", "/config/app.db", "02", ""},
		{"0::/system.slice/smbd.service", "/mnt/user/data/a.part", "02", ""},
	} {
		d := t.TempDir()
		for _, s := range []string{"fd", "fdinfo"} {
			os.MkdirAll(filepath.Join(d, "7", s), 0o755)
		}
		os.WriteFile(filepath.Join(d, "7", "cgroup"), []byte(c.cgroup+"\n"), 0o644)
		os.Symlink(c.file, filepath.Join(d, "7", "fd", "5"))
		os.WriteFile(filepath.Join(d, "7", "fdinfo", "5"), []byte("pos:\t0\nflags:\t"+c.flags+"\nmnt_id:\t1\n"), 0o644)
		if got := downloading(d); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestRecordingIn(t *testing.T) {
	for _, c := range []struct {
		cgroup, cmd, file string
		want              bool
	}{
		{"0::/system.slice/docker-abc.scope", "/usr/bin/ffmpeg -i x", "/dev/null", true},
		{"0::/system.slice/docker-abc.scope", "python3 /app/server.py", "/out/a.mp4.part", true},
		{"0::/system.slice/docker-abc.scope", "python3 /app/server.py", "/out/a.mp4", false},
		{"0::/system.slice/docker-other.scope", "/usr/bin/ffmpeg -i x", "/dev/null", false},
	} {
		d := t.TempDir()
		for _, s := range []string{"fd", "fdinfo"} {
			os.MkdirAll(filepath.Join(d, "7", s), 0o755)
		}
		os.WriteFile(filepath.Join(d, "7", "cgroup"), []byte(c.cgroup+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "7", "cmdline"), []byte(strings.ReplaceAll(c.cmd, " ", "\x00")+"\x00"), 0o644)
		os.Symlink(c.file, filepath.Join(d, "7", "fd", "5"))
		os.WriteFile(filepath.Join(d, "7", "fdinfo", "5"), []byte("flags:\t0100001\n"), 0o644)
		if got := recordingIn(d, "abc"); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestBeforeShutdown(t *testing.T) {
	m, _ := newEnv(t)
	alarm := func() string { b, _ := os.ReadFile(filepath.Join(m.RTC, "wakealarm")); return string(b) }
	if m.BeforeShutdown(true, at(20, 0)); alarm() != "" {
		t.Error("no schedule: the BIOS alarm is not ours")
	}
	m.set = config.PowerSchedule{Off: "23:30", On: "07:00"}
	if m.BeforeShutdown(true, at(20, 0)); alarm() != strconv.Itoa(1000+11*3600-5) {
		t.Errorf("alarm %s", alarm())
	}
	if m.BeforeShutdown(false, at(20, 0)); alarm() != "0" {
		t.Error("stays off after a power failure")
	}
	m.BeforeShutdown(true, at(20, 0))
	if err := m.Save(config.PowerSchedule{}); err != nil || alarm() != "0" {
		t.Error("turning the schedule off removes the alarm", err)
	}
}

func TestDays(t *testing.T) {
	// Off on Friday night, on again on Monday morning.
	s := config.PowerSchedule{Off: "23:30", OffDays: "5", On: "07:00", OnDays: "1"}
	in := within(s)
	day := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.Local) } // the 4th is a Friday
	for _, c := range []struct {
		t    time.Time
		want bool
	}{{day(4, 23), false}, {day(5, 0), true}, {day(6, 12), true}, {day(7, 6), true}, {day(7, 7), false}, {day(10, 3), false}} {
		if in(c.t) != c.want {
			t.Errorf("%v: %v", c.t, !c.want)
		}
	}
	if got := next(day(5, 8), s.On, s.OnDays); !got.Equal(day(7, 7)) {
		t.Errorf("next on: %v", got)
	}
	// The same clock time is fine on days far apart.
	if tooClose(config.PowerSchedule{Off: "07:00", OffDays: "6", On: "07:00", OnDays: "1"}) {
		t.Error("two days apart")
	}
	m, off := newEnv(t)
	m.set = s
	if m.tick(at(23, 30)); isOff(off) { // a Thursday
		t.Error("wrong day")
	}
	if m.tick(at(23, 30).AddDate(0, 0, 1)); !isOff(off) {
		t.Error("Friday")
	}
}

func TestOneOnly(t *testing.T) {
	m, off := newEnv(t)
	m.Missed = func(in func(time.Time) bool) []string {
		if in(at(2, 15)) {
			return []string{"동기화 02:15"}
		}
		return nil
	}
	alarm := func() string { b, _ := os.ReadFile(filepath.Join(m.RTC, "wakealarm")); return string(b) }
	// Off only: allowed, with a warning; no alarm. The paused time is kept.
	if err := m.Save(config.PowerSchedule{Off: "23:30", On: "07:00", OnDays: "12345", OnPaused: true}); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st.Missed) != 1 || st.On != "07:00" || st.OnDays != "12345" {
		t.Errorf("%+v", st)
	}
	if m.tick(at(23, 30)); !isOff(off) || alarm() != "" {
		t.Error("off without an alarm", alarm())
	}
	// On only: never off by itself, on again after a shutdown by hand.
	if err := m.Save(config.PowerSchedule{Off: "23:30", OffPaused: true, On: "07:00"}); err != nil {
		t.Fatal(err)
	}
	if m.tick(at(23, 30)); isOff(off) {
		t.Error("paused")
	}
	if m.BeforeShutdown(true, at(20, 0)); alarm() == "" {
		t.Error("no alarm")
	}
	// Without a clock alarm only off works.
	os.Remove(filepath.Join(m.RTC, "wakealarm"))
	if m.Save(config.PowerSchedule{On: "07:00"}) == nil || m.Save(config.PowerSchedule{Off: "23:30"}) != nil {
		t.Error("no alarm on this PC")
	}
}

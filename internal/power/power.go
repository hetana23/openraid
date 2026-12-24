// Package power turns the NAS off and on at set times —
// docs/ko/design-settings.md §8. The PC's clock wakes it up (RTC alarm).
package power

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openraid/openraid/internal/config"
)

// Status is GET /system/power-schedule.
type Status struct {
	config.PowerSchedule
	Supported bool   `json:"supported"` // can switch itself on
	Now       string `json:"now"`       // the NAS's own time
	// Missed are scheduled tasks that fall into the time the NAS is off. When
	// nothing turns it on again, that can be any of them.
	Missed []string `json:"missed,omitempty"`
	// Waiting: the switch-off time has come, but a recording or
	// a download still runs.
	Waiting bool `json:"waiting,omitempty"`
}

// RefusedError is a request that cannot be done as asked.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// Manager keeps the schedule.
type Manager struct {
	ConfigPath string
	Writable   bool
	RTC        string                                           // sysfs folder of the clock
	Missed     func(within func(clock time.Time) bool) []string // tasks that would not run
	Busy       func() bool                                      // a job runs: wait for it
	Recording  func() string                                    // what records or downloads, "" for none
	Notify     func(title, msg string)
	Shutdown   func()

	mu      sync.Mutex
	set     config.PowerSchedule
	started time.Time
	due     time.Time // switch-off time that has come
	records string    // the recording it waits for
	quiet   int       // ticks in a row without one
}

// New returns a manager for the saved settings.
func New(configPath string, writable bool, set config.PowerSchedule) *Manager {
	return &Manager{ConfigPath: configPath, Writable: writable, RTC: "/sys/class/rtc/rtc0", set: set, started: time.Now()}
}

func minutes(hhmm string) (int, error) {
	t, err := time.Parse("15:04", hhmm)
	return t.Hour()*60 + t.Minute(), err
}

// on tells whether days ("" is every day) has the weekday of t.
func on(t time.Time, days string) bool {
	return days == "" || strings.Contains(days, strconv.Itoa(int(t.Weekday())))
}

// find returns the nearest time from t on (step 1: after t, -1: at or before
// t) with this clock time and weekday, or a zero time.
func find(t time.Time, hhmm, days string, step int) time.Time {
	min, err := minutes(hhmm)
	if err != nil {
		return time.Time{}
	}
	for i := 0; i <= 7; i++ {
		c := time.Date(t.Year(), t.Month(), t.Day()+i*step, min/60, min%60, 0, 0, t.Location())
		if on(c, days) && c.After(t) == (step > 0) {
			return c
		}
	}
	return time.Time{}
}

func next(t time.Time, hhmm, days string) time.Time { return find(t, hhmm, days, 1) }

// within tells whether a time lies in an off period that ends by itself.
func within(s config.PowerSchedule) func(time.Time) bool {
	return func(t time.Time) bool {
		return s.TurnsOff() && s.TurnsOn() && find(t, s.Off, s.OffDays, -1).After(find(t, s.On, s.OnDays, -1))
	}
}

func (m *Manager) missed(s config.PowerSchedule) []string {
	switch {
	case !s.TurnsOff() || m.Missed == nil:
		return nil
	case !s.TurnsOn():
		return m.Missed(func(time.Time) bool { return true })
	}
	return m.Missed(within(s))
}

// tooClose tells whether the NAS would go off and on within half an hour.
func tooClose(s config.PowerSchedule) bool {
	day := time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC) // a Sunday
	near := func(a, aDays, b, bDays string) bool {
		for i := range 7 {
			t := next(day.AddDate(0, 0, i).Add(-time.Minute), a, aDays)
			if next(t.Add(-time.Minute), b, bDays).Sub(t) < 30*time.Minute {
				return true
			}
		}
		return false
	}
	return near(s.Off, s.OffDays, s.On, s.OnDays) || near(s.On, s.OnDays, s.Off, s.OffDays)
}

func (m *Manager) supported() bool {
	_, err := os.Stat(filepath.Join(m.RTC, "wakealarm"))
	return err == nil
}

// Status reports the schedule.
func (m *Manager) Status() Status {
	m.mu.Lock()
	s, waiting := m.set, m.records != ""
	m.mu.Unlock()
	return Status{Waiting: waiting, PowerSchedule: s, Supported: m.supported(), Now: time.Now().In(time.Local).Format("2006-01-02T15:04:05"), Missed: m.missed(s)}
}

// Save changes the schedule.
func (m *Manager) Save(s config.PowerSchedule) error {
	for _, v := range []string{s.Off, s.On} {
		if _, err := time.Parse("15:04", v); err != nil && v != "" {
			return &RefusedError{"시각은 00:30 같은 형식이어야 합니다"}
		}
	}
	if strings.Trim(s.OffDays+s.OnDays, "0123456") != "" {
		return &RefusedError{"요일은 0(일요일)부터 6(토요일)까지의 숫자여야 합니다"}
	}
	if s.TurnsOn() && !m.supported() {
		return &RefusedError{"이 PC 는 정해진 시각에 켜는 기능이 없습니다"}
	}
	if s.TurnsOff() && s.TurnsOn() {
		if tooClose(s) {
			return &RefusedError{"끄는 시각과 켜는 시각은 30분 이상 떨어져야 합니다"}
		}
		if l := m.missed(s); len(l) > 0 {
			return &RefusedError{"꺼져 있는 동안 예약된 작업이 있습니다: " + strings.Join(l, ", ") + ". 먼저 그 작업의 시각을 켜져 있는 시간으로 바꾸세요"}
		}
	}
	if !m.Writable {
		return &RefusedError{"설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다"}
	}
	cfg, err := config.Load(m.ConfigPath, false)
	if err != nil {
		return err
	}
	cfg.System.PowerSchedule = s
	if err := config.Save(m.ConfigPath, cfg); err != nil {
		return err
	}
	m.mu.Lock()
	was := m.set
	m.set = s
	m.forget()
	m.mu.Unlock()
	if !s.TurnsOn() && was.TurnsOn() {
		m.clear() // one may still be waiting
	}
	return nil
}

// Watch runs until ctx ends.
func (m *Manager) Watch(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.tick(now.In(time.Local))
		}
	}
}

func (m *Manager) forget() { m.due, m.records, m.quiet = time.Time{}, "", 0 }

// quietTicks (a minute) without a recording before switching off: recorders
// start again after a break in the stream, or convert the file at the end.
const quietTicks = 3

func (m *Manager) tick(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.set.TurnsOff() {
		return
	}
	// Someone who turns the NAS on at that very minute wants it on.
	if now.Format("15:04") == m.set.Off && on(now, m.set.OffDays) && m.due.IsZero() && now.Sub(m.started) > 3*time.Minute {
		m.due = now
	}
	if m.due.IsZero() {
		return
	}
	// A long job took most of the night: stay on.
	wake := next(now, m.set.On, m.set.OnDays)
	late := now.Sub(m.due) > 6*time.Hour
	if m.set.TurnsOn() {
		late = !within(m.set)(now) || wake.Sub(now) < 15*time.Minute
	}
	if late {
		if m.records != "" {
			m.Notify("예약 종료를 하지 않았습니다", "녹화·영상 변환이나 내려받기("+m.records+")가 끝나지 않아 NAS 를 켜 두었습니다.")
		}
		m.forget()
		return
	}
	if m.Recording != nil {
		if r := m.Recording(); r != "" {
			if m.records == "" {
				slog.Info("scheduled power off waits for a recording or download", "what", r)
			}
			m.records, m.quiet = r, 0
			return
		}
		if m.quiet++; m.quiet < quietTicks {
			return
		}
	}
	if m.Busy != nil && m.Busy() {
		return
	}
	m.forget()
	if m.set.TurnsOn() {
		if err := m.alarm(wake.Sub(now)); err != nil {
			slog.Error("scheduled power off", "err", err)
			m.Notify("예약 종료를 하지 않았습니다", "다시 켜지는 알람을 맞추지 못해 NAS 를 켜 둡니다: "+err.Error())
			return
		}
	}
	slog.Info("scheduled power off", "wakes", m.set.TurnsOn(), "on", wake.Format(time.RFC3339))
	go m.Shutdown()
}

// BeforeShutdown is for a shutdown outside the schedule: with wake the NAS
// still comes on at the set time, without (power failure) it stays off. An
// alarm set in the BIOS is left alone when nothing is to turn it on.
func (m *Manager) BeforeShutdown(wake bool, now time.Time) {
	m.mu.Lock()
	s := m.set
	m.mu.Unlock()
	switch {
	case !s.TurnsOn():
	case !wake:
		m.clear()
	default:
		if err := m.alarm(next(now, s.On, s.OnDays).Sub(now)); err != nil {
			slog.Error("wake-up alarm", "err", err)
		}
	}
}

func (m *Manager) clear() { _ = os.WriteFile(filepath.Join(m.RTC, "wakealarm"), []byte("0"), 0o644) }

// alarm sets the clock's alarm. It counts in the clock's own time, which is
// not UTC on every PC.
func (m *Manager) alarm(in time.Duration) error {
	read := func(f string) (int64, error) {
		b, err := os.ReadFile(filepath.Join(m.RTC, f))
		if err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	now, err := read("since_epoch")
	if err != nil {
		return err
	}
	at := now + int64(in.Seconds())
	p := filepath.Join(m.RTC, "wakealarm")
	m.clear() // an old alarm must go first
	if err := os.WriteFile(p, []byte(strconv.FormatInt(at, 10)), 0o644); err != nil {
		return err
	}
	if got, err := read("wakealarm"); err != nil || got != at {
		return errors.Join(fmt.Errorf("the clock did not keep the alarm"), err)
	}
	return nil
}

// Package notify records events (disk missing, sync refused, ...) and sends
// them by email, Telegram or Discord — docs/ko/design-notify.md.
package notify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Level of an event.
type Level string

const (
	LevelInfo    Level = "info"
	LevelWarning Level = "warning"
	LevelError   Level = "error"
)

func (l Level) rank() int { return map[Level]int{LevelInfo: 0, LevelWarning: 1, LevelError: 2}[l] }

// Event is one notification. Its JSON matches the dashboard's list
// (id, level, message, time) plus a title.
type Event struct {
	ID      string    `json:"id"`
	Level   Level     `json:"level"`
	Title   string    `json:"title"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
}

// Settings is /boot/config/notifications.yaml. It is kept apart from
// openraid.yaml because it holds secrets (tokens, SMTP password).
type Settings struct {
	MinLevel Level     `yaml:"min_level" json:"minLevel"` // send this level and above (default warning)
	Channels []Channel `yaml:"channels" json:"channels"`
}

// Delivery is the last send result per channel (for the settings page).
type Delivery struct {
	Channel string    `json:"channel"`
	Time    time.Time `json:"time"`
	Error   string    `json:"error"`
}

// keep is how many events the log holds.
const keep = 200

// Manager records and sends events.
type Manager struct {
	SettingsPath string // /boot/config/notifications.yaml
	Writable     bool
	Hostname     func() string
	Now          func() time.Time

	mu       sync.Mutex
	settings Settings
	events   []Event // newest first
	logPath  string  // on the array; "" while it is not up
	seq      int
	last     map[string]Delivery
	sender   *sender
	problems map[string]bool // currently open problem keys (for change detection)
	primed   bool
	// ProblemsPath keeps the open problems on the boot USB, so that one that
	// came up while the NAS was off is told after the start ("": not kept).
	ProblemsPath string
	started      time.Time       // the first Observe
	unseen       map[string]bool // known from before the start, not seen since
}

// New loads the settings (a missing file means no channels).
func New(settingsPath string, writable bool) *Manager {
	m := &Manager{SettingsPath: settingsPath, Writable: writable, Now: time.Now,
		Hostname: func() string { h, _ := os.Hostname(); return h },
		last:     map[string]Delivery{}, sender: newSender(), problems: map[string]bool{}}
	if b, err := os.ReadFile(settingsPath); err == nil {
		if err := yaml.Unmarshal(b, &m.settings); err != nil {
			slog.Warn("notification settings unreadable; notifications go to the log only", "err", err)
		}
	}
	if m.settings.MinLevel == "" {
		m.settings.MinLevel = LevelWarning
	}
	return m
}

// SetLogPath keeps the event log on the array (called when it is up).
// Events from before are merged in.
func (m *Manager) SetLogPath(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logPath = p
	var old []Event
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &old)
	}
	merged := append(slices.Clone(m.events), old...)
	slices.SortStableFunc(merged, func(a, b Event) int { return b.Time.Compare(a.Time) })
	if len(merged) > keep {
		merged = merged[:keep]
	}
	m.events = merged
	m.persistLocked()
}

func (m *Manager) persistLocked() {
	if m.logPath == "" {
		return
	}
	b, _ := json.Marshal(m.events)
	tmp := m.logPath + ".tmp"
	if err := os.MkdirAll(filepath.Dir(m.logPath), 0o755); err == nil && os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, m.logPath)
	}
}

// Events returns the log, newest first.
func (m *Manager) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Event{}, m.events...)
}

// Notify records an event and sends it to every enabled channel whose
// level it reaches. Sending happens in the background.
func (m *Manager) Notify(level Level, title, message string) Event {
	m.mu.Lock()
	m.seq++
	e := Event{ID: fmt.Sprintf("%d-%d", m.Now().Unix(), m.seq), Level: level, Title: title, Message: message, Time: m.Now()}
	m.events = append([]Event{e}, m.events...)
	if len(m.events) > keep {
		m.events = m.events[:keep]
	}
	m.persistLocked()
	s := m.settings
	m.mu.Unlock()
	slog.Info("notification", "level", level, "title", title, "message", message)
	if level.rank() < s.MinLevel.rank() {
		return e
	}
	for _, c := range s.Channels {
		if c.Enabled {
			go m.deliver(c, e)
		}
	}
	return e
}

func (m *Manager) deliver(c Channel, e Event) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := m.sender.send(ctx, c, m.Hostname(), e)
	if err != nil {
		// One retry after a short wait (network blips, rate limits).
		time.Sleep(5 * time.Second)
		err = m.sender.send(ctx, c, m.Hostname(), e)
	}
	d := Delivery{Channel: c.Name, Time: m.Now()}
	if err != nil {
		d.Error = err.Error()
		slog.Warn("notification not delivered", "channel", c.Name, "err", err)
	}
	m.mu.Lock()
	m.last[c.Name] = d
	m.mu.Unlock()
	return err
}

// Settings returns the settings with secrets masked, and the last results.
func (m *Manager) Settings() (Settings, []Delivery) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Settings{MinLevel: m.settings.MinLevel, Channels: []Channel{}}
	var ds []Delivery
	for _, c := range m.settings.Channels {
		s.Channels = append(s.Channels, c.Masked())
		if d, ok := m.last[c.Name]; ok {
			ds = append(ds, d)
		}
	}
	return s, ds
}

// RefusedError is shown to the user.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// SetSettings validates and saves new settings. Masked secrets keep their
// stored values.
func (m *Manager) SetSettings(s Settings) error {
	if !m.Writable {
		return &RefusedError{Reason: "부팅 USB의 설정을 쓸 수 없어 변경을 저장할 수 없습니다 (내장 설정으로 동작 중)"}
	}
	if s.MinLevel == "" {
		s.MinLevel = LevelWarning
	}
	if s.MinLevel.rank() == 0 && s.MinLevel != LevelInfo {
		return &RefusedError{Reason: "알림 수준은 info, warning, error 중 하나"}
	}
	m.mu.Lock()
	old := m.settings
	m.mu.Unlock()
	seen := map[string]bool{}
	for i := range s.Channels {
		c := &s.Channels[i]
		if j := slices.IndexFunc(old.Channels, func(o Channel) bool { return o.Name == c.Name }); j >= 0 {
			c.keepSecrets(old.Channels[j])
		}
		if err := c.Validate(); err != nil {
			return &RefusedError{Reason: err.Error()}
		}
		if seen[c.Name] {
			return &RefusedError{Reason: fmt.Sprintf("알림 이름 %q 가 겹칩니다", c.Name)}
		}
		seen[c.Name] = true
	}
	b, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	if err := writeSecret(m.SettingsPath, append([]byte("# OpenRAID notifications — written by openraidd; holds secrets, keep private.\n"), b...)); err != nil {
		return err
	}
	m.mu.Lock()
	m.settings = s
	m.mu.Unlock()
	return nil
}

// Test sends a test message through one channel (stored or given) and
// waits for the result.
func (m *Manager) Test(c Channel) error {
	m.mu.Lock()
	if j := slices.IndexFunc(m.settings.Channels, func(o Channel) bool { return o.Name == c.Name }); j >= 0 {
		c.keepSecrets(m.settings.Channels[j])
	}
	m.mu.Unlock()
	if err := c.Validate(); err != nil {
		return &RefusedError{Reason: err.Error()}
	}
	return m.deliver(c, Event{Level: LevelInfo, Title: "테스트 알림", Message: "OpenRAID 알림이 이 채널로 잘 도착합니다.", Time: m.Now()})
}

// startGrace: right after a start some problems have not shown again yet (an
// app needs minutes to count as failing). Until then those not seen since the
// start do not count as solved.
const startGrace = 10 * time.Minute

// Observe compares the current problems with the last ones and notifies
// about new and resolved ones. The first call after a start only loads what
// was known before it: a problem that is new since then is told by the next
// call, when it is still there, and an old one is not told at every boot.
func (m *Manager) Observe(level Level, problems []string) {
	cur := map[string]string{}
	for _, p := range problems {
		cur[key(p)] = p
	}
	m.mu.Lock()
	if !m.primed {
		m.primed, m.started = true, m.Now()
		if known, ok := m.loadProblems(); ok {
			m.problems, m.unseen = known, maps.Clone(known)
		} else { // the very first time: nothing to compare with
			for k := range cur {
				m.problems[k] = true
			}
			m.saveProblems()
		}
		m.mu.Unlock()
		return
	}
	prev := m.problems
	next := map[string]bool{}
	for k := range cur {
		next[k] = true
	}
	maps.DeleteFunc(m.unseen, func(k string, _ bool) bool { return next[k] })
	if m.Now().Sub(m.started) < startGrace {
		maps.Copy(next, m.unseen)
	}
	m.problems = next
	if !maps.Equal(prev, next) {
		m.saveProblems()
	}
	m.mu.Unlock()
	for k, p := range cur {
		if !prev[k] {
			m.Notify(level, "문제 발생", p)
		}
	}
	if len(prev) > 0 && len(next) == 0 {
		m.Notify(LevelInfo, "문제 해결됨", "모든 문제가 해결되었습니다.")
	}
}

func (m *Manager) loadProblems() (map[string]bool, bool) {
	if m.ProblemsPath == "" {
		return nil, false
	}
	b, err := os.ReadFile(m.ProblemsPath)
	var keys []string
	if err != nil || json.Unmarshal(b, &keys) != nil {
		return nil, false
	}
	known := map[string]bool{}
	for _, k := range keys {
		known[k] = true
	}
	return known, true
}

// saveProblems is called with m.mu held, only when something changed (it
// writes to the boot USB).
func (m *Manager) saveProblems() {
	if m.ProblemsPath == "" || !m.Writable {
		return
	}
	b, _ := json.Marshal(slices.Sorted(maps.Keys(m.problems)))
	if err := writeSecret(m.ProblemsPath, b); err != nil {
		slog.Warn("keep the open problems", "err", err)
	}
}

// key identifies a problem across checks. Numbers are ignored so "last
// sync 7 days ago" and "8 days ago", or a changing free-space figure, stay
// the same problem instead of a new notification every day.
func key(problem string) string {
	sum := sha256.Sum256([]byte(digits.ReplaceAllString(problem, "#")))
	return hex.EncodeToString(sum[:8])
}

var digits = regexp.MustCompile(`[0-9]+([.,][0-9]+)?`)

func base64Std(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func writeSecret(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

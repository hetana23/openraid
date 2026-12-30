package notify

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type capture struct {
	mu   sync.Mutex
	reqs []string
}

func (c *capture) server(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, r.URL.Path+" "+r.Header.Get("Title")+" "+r.Header.Get("Authorization")+" "+string(b))
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newManager(t *testing.T) *Manager {
	m := New(filepath.Join(t.TempDir(), "notifications.yaml"), true)
	m.Hostname = func() string { return "mynas" }
	return m
}

func TestChannelsDeliver(t *testing.T) {
	var cap capture
	srv := cap.server(t)
	m := newManager(t)
	m.sender.http = srv.Client()
	m.sender.telegramAPI = srv.URL
	var mails []string
	m.sender.smtpSend = func(addr, sec string, _ smtp.Auth, host, from string, to []string, msg []byte) error {
		mails = append(mails, addr+" "+sec+" "+from+" "+strings.Join(to, ",")+"\n"+string(msg))
		return nil
	}
	for _, c := range []Channel{
		{Name: "tg", Type: "telegram", Enabled: true, Telegram: &Telegram{Token: "123:ABC", ChatID: "42"}},
		{Name: "dc", Type: "discord", Enabled: true, Discord: &Discord{Webhook: srv.URL + "/api/webhooks/1/x"}},
		{Name: "mail", Type: "email", Enabled: true, Email: &Email{Host: "smtp.example.com", Security: "starttls", From: "nas@example.com", To: []string{"me@example.com"}}},
	} {
		if err := m.Test(c); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
	}
	all := strings.Join(cap.reqs, "\n")
	for _, want := range []string{"/bot123:ABC/sendMessage", `"chat_id":"42"`, "/api/webhooks/1/x", "**[mynas] 테스트 알림**"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if len(mails) != 1 || !strings.HasPrefix(mails[0], "smtp.example.com:587 starttls nas@example.com me@example.com") ||
		!strings.Contains(mails[0], "Subject: =?UTF-8?B?") {
		t.Errorf("mail: %q", mails)
	}
}

func TestNotifyLevelsAndLog(t *testing.T) {
	var cap capture
	srv := cap.server(t)
	m := newManager(t)
	m.sender.http = srv.Client()
	if err := m.SetSettings(Settings{MinLevel: LevelWarning, Channels: []Channel{
		{Name: "dc", Type: "discord", Enabled: true, Discord: &Discord{Webhook: srv.URL + "/hook"}},
		{Name: "off", Type: "discord", Enabled: false, Discord: &Discord{Webhook: srv.URL + "/never"}},
	}}); err != nil {
		t.Fatal(err)
	}
	m.Notify(LevelInfo, "info", "below the level")
	m.Notify(LevelError, "디스크 없음", "disk2 를 찾을 수 없음")
	time.Sleep(200 * time.Millisecond)
	cap.mu.Lock()
	n := len(cap.reqs)
	got := strings.Join(cap.reqs, "\n")
	cap.mu.Unlock()
	if n != 1 || !strings.Contains(got, "disk2") || strings.Contains(got, "/never") {
		t.Errorf("sent: %s", got)
	}
	if ev := m.Events(); len(ev) != 2 || ev[0].Level != LevelError {
		t.Errorf("log: %+v", ev)
	}
	// The log moves to the array and survives a restart.
	logPath := filepath.Join(t.TempDir(), "system", "notifications.json")
	m.SetLogPath(logPath)
	m2 := newManager(t)
	m2.SetLogPath(logPath)
	if len(m2.Events()) != 2 {
		t.Errorf("persisted log: %+v", m2.Events())
	}
}

func TestSecretsMaskedAndKept(t *testing.T) {
	m := newManager(t)
	ch := Channel{Name: "tg", Type: "telegram", Enabled: true, Telegram: &Telegram{Token: "SECRET:TOKEN", ChatID: "1"}}
	if err := m.SetSettings(Settings{Channels: []Channel{ch}}); err != nil {
		t.Fatal(err)
	}
	s, _ := m.Settings()
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), "SECRET") {
		t.Errorf("secret shown: %s", b)
	}
	// Saving the masked settings back keeps the real token.
	if err := m.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(m.SettingsPath)
	if !strings.Contains(string(raw), "SECRET:TOKEN") {
		t.Errorf("token lost: %s", raw)
	}
	if fi, _ := os.Stat(m.SettingsPath); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	var r *RefusedError
	if err := m.SetSettings(Settings{Channels: []Channel{{Name: "x", Type: "email", Email: &Email{Host: "h", Security: "starttls", From: "bad", To: []string{"a@b"}}}}}); !errors.As(err, &r) {
		t.Errorf("bad address accepted: %v", err)
	}
}

func TestObserveChanges(t *testing.T) {
	m := newManager(t)
	m.Observe(LevelWarning, []string{"old problem at boot"})
	if len(m.Events()) != 0 {
		t.Error("the first check only records")
	}
	m.Observe(LevelWarning, []string{"old problem at boot", "마지막 동기화가 7일 전입니다"})
	m.Observe(LevelWarning, []string{"old problem at boot", "마지막 동기화가 8일 전입니다"}) // same problem, new number
	if ev := m.Events(); len(ev) != 1 || !strings.Contains(ev[0].Message, "7일") {
		t.Errorf("events: %+v", ev)
	}
	m.Observe(LevelWarning, nil)
	if ev := m.Events(); len(ev) != 2 || ev[0].Title != "문제 해결됨" {
		t.Errorf("resolved: %+v", ev)
	}
}

// A NAS that is switched off every night: what broke meanwhile is told.
func TestObserveAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "open-problems.json")
	now := time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC)
	boot := func() *Manager {
		m := newManager(t)
		m.ProblemsPath, m.Writable = path, true
		m.Now = func() time.Time { return now }
		return m
	}
	m := boot()
	m.Observe(LevelWarning, []string{"보호 안 됨"}) // the first time ever
	m.Observe(LevelWarning, []string{"보호 안 됨"})
	if ev := m.Events(); len(ev) != 0 {
		t.Fatalf("nothing is new: %+v", ev)
	}

	m = boot() // overnight a disk went missing; an app's failure shows later
	m.Observe(LevelError, []string{"보호 안 됨", "disk2 없음"})
	if len(m.Events()) != 0 {
		t.Error("told by the second look, when it is still there")
	}
	m.Observe(LevelError, []string{"보호 안 됨", "disk2 없음"})
	m.Observe(LevelError, []string{"보호 안 됨", "disk2 없음", "앱 x"})
	if ev := m.Events(); len(ev) != 2 || !strings.Contains(ev[1].Message, "disk2") {
		t.Fatalf("events: %+v", ev)
	}

	m = boot() // the same problems again: silence, also while the app is still quiet
	for _, p := range [][]string{{"보호 안 됨", "disk2 없음"}, {"보호 안 됨", "disk2 없음"}, {"보호 안 됨", "disk2 없음", "앱 x"}} {
		m.Observe(LevelError, p)
		now = now.Add(2 * time.Minute)
	}
	if ev := m.Events(); len(ev) != 0 {
		t.Fatalf("told twice: %+v", ev)
	}

	m = boot() // all well: said once the start is over
	m.Observe(LevelWarning, nil)
	now = now.Add(2 * time.Minute)
	m.Observe(LevelWarning, nil)
	if len(m.Events()) != 0 {
		t.Error("too early to call it solved")
	}
	now = now.Add(startGrace)
	m.Observe(LevelWarning, nil)
	m.Observe(LevelWarning, nil)
	if ev := m.Events(); len(ev) != 1 || ev[0].Title != "문제 해결됨" {
		t.Fatalf("solved: %+v", ev)
	}
}

func TestMoreChannels(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.URL.Path+" key="+r.Header.Get("X-Gotify-Key")+" "+string(b))
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	m := newManager(t)
	m.sender.http = srv.Client()
	pushoverAPI = srv.URL + "/1/messages.json"
	for _, c := range []Channel{
		{Name: "hook", Type: "webhook", Enabled: true, Webhook: &Webhook{URL: srv.URL + "/hook?token=s3cret"}},
		{Name: "gotify", Type: "gotify", Enabled: true, Gotify: &Gotify{Server: srv.URL + "/", Token: "AppTok"}},
		{Name: "po", Type: "pushover", Enabled: true, Pushover: &Pushover{User: "uKey", Token: "aTok"}},
	} {
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := m.Test(c); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if mc := c.Masked(); strings.Contains(fmtJSON(mc), "s3cret") || strings.Contains(fmtJSON(mc), "AppTok") || strings.Contains(fmtJSON(mc), "aTok") {
			t.Errorf("secret shown: %s", fmtJSON(mc))
		}
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{`/hook key= {"host":"mynas"`, `"level":"info"`, "/message key=AppTok", `"priority":2`, "/1/messages.json", "token=aTok", "user=uKey"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	for _, bad := range []Channel{
		{Name: "a", Type: "webhook", Webhook: &Webhook{URL: "ftp://x"}},
		{Name: "b", Type: "gotify", Gotify: &Gotify{Server: "https://g"}},
		{Name: "c", Type: "pushover", Pushover: &Pushover{User: "u"}},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %s", bad.Name)
		}
	}
}

func fmtJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

package drives

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

type env struct {
	m     *Manager
	mu    sync.Mutex
	calls []string
	stdin []string
	ls    sysexec.Result
}

func (e *env) ran(part string) (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{ls: sysexec.Result{Output: []byte("영화/\na.txt\n")}}
	d := t.TempDir()
	e.m = New(filepath.Join(d, "drives"), true)
	e.m.RunDir = filepath.Join(d, "run")
	e.m.Mounted = func(string) bool { return false }
	e.m.Run = func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.calls = append(e.calls, name+" "+strings.Join(args, " "))
		if name == "rclone" {
			return e.ls, nil
		}
		return sysexec.Result{}, nil
	}
	e.m.RunInput = func(_ context.Context, in []byte, name string, args ...string) (sysexec.Result, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.calls = append(e.calls, name+" "+strings.Join(args, " "))
		e.stdin = append(e.stdin, string(in))
		return sysexec.Result{Output: []byte("HIDDEN\n")}, nil
	}
	return e
}

var pik = Drive{Name: "pikpak", URL: "https://dav.example.com/user", User: "me", Password: "s3cret", Access: config.AccessPrivate, Users: []string{"alice"}}

func TestSaveKeepsThePasswordPrivate(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Save(t.Context(), "", pik); err != nil {
		t.Fatal(err)
	}
	l := e.m.List()
	if len(l) != 1 || l[0].Password != "" || !l[0].HasPassword || l[0].State != StateOff {
		t.Errorf("list: %+v", l)
	}
	b, _ := os.ReadFile(filepath.Join(e.m.Dir, "pikpak.yaml"))
	if strings.Contains(string(b), "s3cret") {
		t.Errorf("password in the settings file:\n%s", b)
	}
	if fi, err := os.Stat(filepath.Join(e.m.Dir, "pikpak.secret")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("secret file: %v %v", fi, err)
	}
	// Another server never gets it, the same one does.
	d := pik
	d.Password, d.URL = "", "https://evil.example.com/user"
	if err := e.m.Save(t.Context(), "pikpak", d); err == nil {
		t.Error("the saved password went to another server")
	}
	if _, err := e.m.Test(t.Context(), "pikpak", d); err == nil || e.ran("rclone lsf") != 0 {
		t.Error("tested another server with the saved password")
	}
	d.URL = "https://DAV.example.com/other"
	if f, err := e.m.Test(t.Context(), "pikpak", d); err != nil || f.Count != 2 || f.Names[0] != "영화/" {
		t.Errorf("test: %+v %v", f, err)
	}
	if e.ran("s3cret") != 0 {
		t.Error("password on a command line")
	}
	if left, _ := filepath.Glob(filepath.Join(e.m.RunDir, ".test*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestAttach(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Save(t.Context(), "", pik); err != nil {
		t.Fatal(err)
	}
	d, _ := e.m.load("pikpak")
	if err := e.m.settings(t.Context(), e.m.conf("pikpak"), d, "s3cret"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(e.m.conf("pikpak"))
	if want := "[d]\ntype = webdav\nvendor = other\nurl = https://dav.example.com/user\nuser = me\npass = HIDDEN\n"; string(b) != want {
		t.Errorf("settings:\n%s", b)
	}
	e.m.detach(t.Context(), "pikpak")
	if _, err := os.Stat(e.m.conf("pikpak")); err == nil {
		t.Error("settings stay after detaching")
	}
}

func TestStates(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Save(t.Context(), "", pik); err != nil {
		t.Fatal(err)
	}
	e.m.up = true
	state := func() Drive { return e.m.List()[0] }
	if state().State != StateWaiting {
		t.Errorf("before the first look: %+v", state())
	}
	e.m.seen["pikpak"] = ""
	if state().State != StateConnected {
		t.Errorf("%+v", state())
	}
	e.m.seen["pikpak"] = reason("2027/01/01 ERROR : 401 Unauthorized")
	if d := state(); d.State != StateDown || !strings.Contains(d.Error, "비밀번호") {
		t.Errorf("%+v", d)
	}
	if s := e.m.Shares(); len(s) != 1 || s[0].Storage != config.StorageDrive || s[0].Access != config.AccessPrivate || len(s[0].ReadUsers) != 1 || len(s[0].Users) != 0 {
		t.Errorf("shares: %+v", s)
	}
	if err := e.m.Switch(t.Context(), "pikpak", true); err != nil || state().State != StateOff || len(e.m.Shares()) != 0 {
		t.Errorf("switched off: %v %+v", err, state())
	}
	if e.ran("systemctl stop openraid-drive-pikpak.service") == 0 {
		t.Error("still attached")
	}
	if err := e.m.Delete(t.Context(), "pikpak"); err != nil || len(e.m.List()) != 0 {
		t.Error("not deleted", err)
	}
	if l, _ := os.ReadDir(e.m.Dir); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
}

func TestRefuses(t *testing.T) {
	e := newEnv(t)
	e.m.ShareNames = func() []string { return []string{"Data"} }
	for what, change := range map[string]func(*Drive){
		"name":             func(d *Drive) { d.Name = "../x" },
		"a share's name":   func(d *Drive) { d.Name = "data" },
		"scheme":           func(d *Drive) { d.URL = "file:///etc" },
		"no host":          func(d *Drive) { d.URL = "https://" },
		"login in the URL": func(d *Drive) { d.URL = "https://a:b@example.com" },
		"a second setting": func(d *Drive) { d.User = "me\ntype = local" },
		"a variable":       func(d *Drive) { d.User = "%(pass)s" },
		"path":             func(d *Drive) { d.Path = "a/../.." },
		"path, new line":   func(d *Drive) { d.Path = "a\nb" },
		"password":         func(d *Drive) { d.Password = "a\nb" },
		"no password":      func(d *Drive) { d.Password = "" },
		"write access":     func(d *Drive) { d.Access = config.AccessPublic },
		"user":             func(d *Drive) { d.Users = []string{"a b"} },
	} {
		d := pik
		change(&d)
		if err := e.m.Save(t.Context(), "", d); err == nil {
			t.Errorf("%s: saved %+v", what, d)
		}
	}
	e.m.Writable = false
	if err := e.m.Save(t.Context(), "", pik); err == nil {
		t.Error("saved without the boot USB")
	}
}

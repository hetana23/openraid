package vms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestScreen(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Create(linux); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Screen(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such VM: %v", err)
	}
	if _, err := e.m.Screen(t.Context(), "ubuntu"); err == nil {
		t.Error("a picture of a VM that is off")
	}
	rd := e.m.run("ubuntu")
	if err := os.MkdirAll(rd, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("\x89PNG\r\n\x1a\nsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	var write func(file string) error
	e.m.QMP = func(_ context.Context, _, cmd string) (map[string]any, error) {
		var c struct {
			Execute   string
			Arguments struct{ Filename, Format string }
		}
		if err := json.Unmarshal([]byte(cmd), &c); err != nil || c.Execute != "screendump" || c.Arguments.Format != "png" {
			t.Errorf("command: %s", cmd)
		}
		return nil, write(c.Arguments.Filename)
	}
	write = func(f string) error { return os.WriteFile(f, []byte("\x89PNG\r\n\x1a\nok"), 0o600) }
	if b, err := e.m.Screen(t.Context(), "ubuntu"); err != nil || len(b) != 10 {
		t.Errorf("picture: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(rd, "screen.png")); err == nil {
		t.Error("the picture was left behind")
	}
	write = func(f string) error { return os.Symlink(secret, f) }
	if b, err := e.m.Screen(t.Context(), "ubuntu"); err == nil {
		t.Errorf("followed a link: %q", b)
	}
	write = func(f string) error { return os.WriteFile(f, []byte("root:x:0:0"), 0o600) }
	if b, err := e.m.Screen(t.Context(), "ubuntu"); err == nil {
		t.Errorf("not a picture: %q", b)
	}
}

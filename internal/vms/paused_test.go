package vms

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A guest whose disk has no room is stopped by QEMU: the list says why, and
// start lets it go on instead of doing nothing.
func TestPausedGoesOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.m.Create(linux); err != nil {
		t.Fatal(err)
	}
	status, sent := "io-error", ""
	e.m.QMP = func(_ context.Context, sock, cmd string) (map[string]any, error) {
		if filepath.Base(filepath.Dir(sock)) == linux.Name && cmd == "cont" {
			sent, status = cmd, "running"
		}
		return map[string]any{"status": status}, nil
	}
	if l := e.m.List(ctx); l[0].State != "paused" || !strings.Contains(l[0].Error, "계속") {
		t.Errorf("%+v", l[0])
	}
	if err := e.m.Start(ctx, linux.Name); err != nil || sent != "cont" {
		t.Errorf("sent %q, err %v", sent, err)
	}
	if l := e.m.List(ctx); l[0].State != "running" || l[0].Error != "" {
		t.Errorf("%+v", l[0])
	}
}

package shares

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

func TestWatchStartsSharingAgain(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	if err := m.CreateShare(ctx, config.Share{Name: "data", Access: "public"}); err != nil {
		t.Fatal(err)
	}
	smbd, wsdd, restarts, startFails := "active", "active", 0, false
	var started []string
	m.Run = func(_ context.Context, _ string, args ...string) (sysexec.Result, error) {
		switch args[0] {
		case "show":
			return sysexec.Result{Output: []byte(fmt.Sprintf("Id=smbd.service\nActiveState=%s\nNRestarts=%d\n\nId=wsdd2.service\nActiveState=%s\nNRestarts=0\n\nNRestarts=0\nId=avahi-daemon.service\nActiveState=active\n", smbd, restarts, wsdd))}, nil
		case "start":
			if startFails {
				return sysexec.Result{ExitCode: 1}, nil
			}
			started = append(started, args[1])
		}
		return sysexec.Result{}, nil
	}
	look := func(want bool, starts string) {
		t.Helper()
		started = nil
		if got := m.Watch(ctx); got != want || strings.Join(started, " ") != starts {
			t.Errorf("fell %v, started %q", got, started)
		}
	}
	restarts = 2 // from before openraidd started
	look(false, "")
	restarts, wsdd = 3, "inactive" // systemd started smbd again; wsdd2 stopped with it
	look(true, "wsdd2.service")
	wsdd = "active"
	look(false, "")
	smbd = "failed"
	look(true, "smbd.service")
	startFails = true
	look(true, "")
	if m.Trouble() == "" {
		t.Error("cannot start: not reported")
	}
	startFails, smbd = false, "active"
	look(false, "")
	if m.Trouble() != "" {
		t.Error("still reported")
	}
	m.PoolUp = func() bool { return false } // array stopped: off on purpose
	smbd = "inactive"
	look(false, "")
}

package shares

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
)

const smbdProblem = "파일 공유 서비스가 켜지지 않아 Windows·Mac 에서 공유 폴더를 열 수 없습니다 — 자동으로 계속 다시 켭니다. 그대로면 서버를 다시 시작하세요"

type unitState struct {
	active   string
	restarts int
}

// Watch starts sharing again when its services died. fell: SMB went down
// since the last look (systemd or Watch has started it again).
func (m *Manager) Watch(ctx context.Context) (fell bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.served()) == 0 || !m.PoolUp() {
		m.trouble, m.smbdSeen = "", false
		return false
	}
	units := append([]string{"smbd.service"}, discoveryUnits...)
	res, err := m.Run(ctx, "systemctl", append([]string{"show", "-p", "Id", "-p", "ActiveState", "-p", "NRestarts"}, units...)...)
	if err != nil || res.ExitCode != 0 {
		slog.Warn("look at the sharing services", "err", err)
		return false
	}
	states := parseUnits(string(res.Output))
	smbd := states["smbd.service"]
	fell = m.smbdSeen && smbd.restarts > m.smbdRestarts
	m.smbdSeen, m.smbdRestarts = true, smbd.restarts
	if down(smbd.active) {
		fell = true
		// It may have hit systemd's limit of starts in a row.
		_ = m.systemctl(ctx, "reset-failed", "smbd.service")
		if err := m.systemctl(ctx, "start", "smbd.service"); err != nil {
			slog.Error("SMB does not start", "err", err)
			m.trouble = smbdProblem
			return true
		}
		slog.Warn("SMB was down; started again")
	}
	m.trouble = ""
	for _, u := range discoveryUnits { // wsdd2 stops together with smbd
		if down(states[u].active) {
			_ = m.systemctl(ctx, "reset-failed", u)
			if err := m.systemctl(ctx, "start", u); err != nil {
				slog.Warn("network discovery for shares", "err", err)
			}
		}
	}
	return fell
}

// Trouble is what Watch could not repair ("" for nothing).
func (m *Manager) Trouble() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.trouble
}

func down(state string) bool { return state == "failed" || state == "inactive" }

// parseUnits reads `systemctl show` of several units (blank lines between).
func parseUnits(out string) map[string]unitState {
	units := map[string]unitState{}
	for _, block := range strings.Split(out, "\n\n") {
		id, s := "", unitState{}
		for line := range strings.Lines(block) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch k {
			case "Id":
				id = v
			case "ActiveState":
				s.active = v
			case "NRestarts":
				s.restarts, _ = strconv.Atoi(v)
			}
		}
		units[id] = s
	}
	return units
}

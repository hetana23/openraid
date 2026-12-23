package apps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Apps that fail by themselves (docs/ko/fault-tests.md 28–30, 34): one that
// crashes over and over looks like "stopped" or, for a second, "running",
// so nobody noticed. openraidd looks every two minutes and reports what
// two looks in a row found.

type trouble struct {
	since time.Time
	text  string // set once it lasted; kept as it is, or every look would notify again
}

const troubleAfter = 90 * time.Second

var exitCode = regexp.MustCompile(`^(?:Exited|Restarting) \((\d+)\)`)

// failing says what is wrong with a container, "" for nothing. unsure: it
// just started, which a crashing one does all the time.
func failing(c Container) (what string, unsure bool) {
	code := ""
	if g := exitCode.FindStringSubmatch(c.Status); g != nil {
		code = g[1]
	}
	memory := ""
	if code == "137" {
		memory = " 메모리 제한을 넘었을 수 있습니다."
	}
	switch {
	case c.State == "restarting":
		return "켜지자마자 꺼지기를 반복합니다." + memory, false
	case (c.State == "exited" || c.State == "dead") && code != "0" && code != "":
		return "스스로 꺼졌습니다 (종료 코드 " + code + ")." + memory, false
	case c.State != "running":
		return "", false // finished its work, paused, being made
	case strings.Contains(c.Status, "(unhealthy)"):
		return "켜져 있지만 상태 검사에 계속 실패합니다.", false
	}
	return "", strings.Contains(c.Status, "second") || strings.Contains(c.Status, "health: starting")
}

// Troubles looks at the apps and returns what is wrong with those that
// failed for a while. Call it regularly; Trouble in List is its last result.
func (m *Manager) Troubles(ctx context.Context) []string {
	names := m.Names()
	now := m.now()
	what, unsure := map[string]string{}, map[string]bool{}
	if len(names) > 0 && m.engineUp(ctx) {
		cs, err := m.Engine.Containers(ctx)
		if err != nil {
			return m.TroubleTexts()
		}
		slices.SortFunc(cs, func(a, b Container) int {
			return strings.Compare(a.Labels["com.docker.compose.service"], b.Labels["com.docker.compose.service"])
		})
		for _, c := range cs {
			n := c.Labels["com.docker.compose.project"]
			w, u := failing(c)
			unsure[n] = unsure[n] || u
			if w != "" && what[n] == "" {
				what[n] = w
			}
		}
	}
	m.mu.Lock()
	var report []string
	next := map[string]trouble{}
	for _, n := range names {
		if _, busy := m.ops[n]; busy || m.stoppedByUser(n) {
			continue
		}
		old, had := m.troubles[n]
		switch {
		case what[n] == "" && !(had && unsure[n]):
			continue
		case !had:
			old = trouble{since: now}
		case old.text == "" && what[n] != "" && now.Sub(old.since) >= troubleAfter:
			report = append(report, n)
		}
		next[n] = old
	}
	m.troubles = next
	m.mu.Unlock()
	for _, n := range report {
		text := "앱 " + n + ": " + what[n] + m.lastWords(ctx, n)
		m.mu.Lock()
		if t, ok := m.troubles[n]; ok {
			t.text = text
			m.troubles[n] = t
		}
		m.mu.Unlock()
	}
	return m.TroubleTexts()
}

// TroubleTexts is what the last look found.
func (m *Manager) TroubleTexts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, t := range m.troubles {
		if t.text != "" {
			out = append(out, t.text)
		}
	}
	slices.Sort(out)
	return out
}

// lastWords is the end of the app's log, with what to do about a missing
// permission.
func (m *Manager) lastWords(ctx context.Context, name string) string {
	log, err := m.Logs(ctx, name, 20)
	if err != nil || strings.TrimSpace(log) == "" {
		return " Docker 화면에서 이 앱의 로그를 확인하세요"
	}
	hint := ""
	if strings.Contains(strings.ToLower(log), "permission denied") {
		hint = ` 권한 문제입니다. 앱 편집에서 "공유 계정으로 실행"을 켰다면 꺼 보세요.`
	}
	last := strings.TrimSpace(lastLines(log, 1))
	if _, msg, ok := strings.Cut(last, " | "); ok { // "service-1  | message"
		last = strings.TrimSpace(msg)
	}
	if r := []rune(last); len(r) > 160 {
		last = string(r[:160]) + "…"
	}
	return hint + " 마지막 로그: " + last
}

// RootWriters are the apps that may have made root's files in the shares,
// the likeliest first: those that run as root, then those with PUID (some
// images ignore it).
func (m *Manager) RootWriters() []string {
	var root, puid []string
	for _, n := range m.Names() {
		data, err := os.ReadFile(filepath.Join(m.appDir(n), "compose.yaml"))
		var f composeFile
		if err != nil || yaml.Unmarshal(data, &f) != nil {
			continue
		}
		for _, s := range f.Services {
			if !s.writesShares() || s.User != "" && !s.asRoot() {
				continue
			}
			if s.asRoot() {
				root = append(root, n)
			} else {
				puid = append(puid, n)
			}
			break
		}
	}
	if len(root) > 0 {
		return root
	}
	return puid
}

// makeShareDirs makes the shared folders an app uses that are missing
// (deleted or renamed since), as nobody:users: Docker would make them as
// root, and Windows could not write there.
func (m *Manager) makeShareDirs(f composeFile) error {
	if m.PoolUp == nil || !m.PoolUp() {
		return nil // never make them in RAM
	}
	const pool = "/mnt/user/"
	for _, svc := range f.Services {
		for _, v := range svc.Volumes {
			src := filepath.Clean(volumeSource(v))
			rel, ok := strings.CutPrefix(src, pool)
			if !ok || filepath.Ext(src) != "" || !filepath.IsLocal(rel) {
				continue
			}
			p := m.Root + strings.TrimSuffix(pool, "/")
			for _, part := range strings.Split(rel, "/") {
				p = filepath.Join(p, part)
				if err := m.makeDir(p); err != nil {
					return fmt.Errorf("공유 폴더 %s: %w", src, err)
				}
			}
		}
	}
	return nil
}

// makeDir makes one missing folder like the shared files.
func (m *Manager) makeDir(p string) error {
	if _, err := os.Lstat(p); err == nil {
		return nil
	}
	if err := os.Mkdir(p, 0o775); err != nil {
		return err
	}
	_ = os.Chmod(p, 0o775)
	if m.Chown != nil {
		return m.Chown(p)
	}
	return nil
}

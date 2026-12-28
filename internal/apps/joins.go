package apps

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// An app can use the network of another app's container
// (network_mode: "container:gluetun"), like Unraid's "Container:" network:
// all its traffic goes through that one (a VPN), which publishes its ports.
// docs/ko/design-docker.md §4.

// containerNames are the names of an app's containers: container_name, or
// Compose's <app>-<service>-1.
func (m *Manager) containerNames(app string) []string {
	data, err := os.ReadFile(filepath.Join(m.appDir(app), "compose.yaml"))
	if err != nil {
		return nil
	}
	var f composeFile
	if yaml.Unmarshal(data, &f) != nil {
		return nil
	}
	var out []string
	for n, s := range f.Services {
		if s.ContainerName != "" {
			out = append(out, s.ContainerName)
		} else {
			out = append(out, app+"-"+n+"-1")
		}
	}
	slices.Sort(out)
	return out
}

// owner is the app whose container has this name ("" if none).
func (m *Manager) owner(container string) string {
	for _, n := range m.Names() {
		if slices.Contains(m.containerNames(n), container) {
			return n
		}
	}
	return ""
}

// joins are the apps whose containers an app uses the network of.
func (m *Manager) joins(app string) []string {
	data, _ := os.ReadFile(filepath.Join(m.appDir(app), "compose.yaml"))
	var out []string
	for _, c := range analyze(string(data)).Joins {
		if o := m.owner(c); o != "" && o != app && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// dependents are the apps that use the network of one of app's containers.
func (m *Manager) dependents(app string) []string {
	var out []string
	for _, n := range m.Names() {
		if n != app && slices.Contains(m.joins(n), app) {
			out = append(out, n)
		}
	}
	return out
}

// startOrder puts every app after the apps whose network it uses: a
// container cannot join one that is not running.
func (m *Manager) startOrder(names []string) []string {
	var out []string
	var visit func(n string, depth int)
	visit = func(n string, depth int) {
		if slices.Contains(out, n) || depth > len(names) { // a loop: give up on order
			return
		}
		for _, d := range append(m.joins(n), m.after(n)...) {
			if slices.Contains(names, d) {
				visit(d, depth+1)
			}
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range names {
		visit(n, 0)
	}
	return out
}

// checkJoins: the containers an app joins must belong to another app.
func (m *Manager) checkJoins(app string, r *Report) {
	for _, c := range r.Joins {
		switch o := m.owner(c); {
		case o == "":
			r.Errors = append(r.Errors, fmt.Sprintf("network_mode: 컨테이너 %s 가 없습니다 — 먼저 그 앱을 설치하세요", c))
		case o == app:
			r.Errors = append(r.Errors, fmt.Sprintf("같은 앱의 컨테이너(%s)를 거칠 때는 network_mode: \"service:<서비스 이름>\" 을 쓰세요", c))
		}
	}
}

// rejoin recreates the running apps that use one of app's containers'
// network: after that container was recreated or restarted they are cut
// off (their network belongs to the old one). The caller holds them (hold.go).
func (m *Manager) rejoin(ctx context.Context, p Paths, app string) {
	for _, d := range m.dependents(app) {
		if m.stoppedByUser(d) {
			continue
		}
		if err := m.compose(ctx, p, d, "up", "-d", "--force-recreate", "--remove-orphans"); err != nil {
			m.setErr(d, err)
			slog.Error("app did not reconnect", "app", d, "through", app, "err", err)
		}
	}
}

var portEntryRE = regexp.MustCompile(`^[0-9]{1,5}:[0-9]{1,5}(/(tcp|udp))?$`)

// OpenPorts publishes ports ("8080:8080") on the container of an app that
// another app joins, by adding them to its compose file, then recreates it
// (and with it the apps that go through it).
func (m *Manager) OpenPorts(ctx context.Context, container string, ports []string) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	app := m.owner(container)
	if app == "" {
		return m.refuse("컨테이너 %s 가 없습니다", container)
	}
	in, err := m.Get(app)
	if err != nil {
		return err
	}
	var add []string
	open := analyze(in.Compose).Ports
	for _, p := range ports {
		if !portEntryRE.MatchString(p) {
			return m.refuse("포트 %q 를 알 수 없습니다 (예: 8080:8080)", p)
		}
		host, _ := strconv.Atoi(strings.SplitN(p, ":", 2)[0])
		if !slices.Contains(open, host) {
			add = append(add, p)
		}
	}
	if len(add) == 0 {
		return nil
	}
	text, err := addPorts(in.Compose, m.serviceOf(app, container), add)
	if err != nil {
		return m.refuse("%s", err)
	}
	in.Compose = text
	return m.put(ctx, in, true, true)
}

// serviceOf is the service of app whose container has this name.
func (m *Manager) serviceOf(app, container string) string {
	data, _ := os.ReadFile(filepath.Join(m.appDir(app), "compose.yaml"))
	var f composeFile
	_ = yaml.Unmarshal(data, &f)
	for n, s := range f.Services {
		if s.ContainerName == container || s.ContainerName == "" && app+"-"+n+"-1" == container {
			return n
		}
	}
	return ""
}

// addPorts adds entries to a service's ports in a compose file, keeping
// the rest of the text (comments included) as it is.
func addPorts(text, svc string, ports []string) (string, error) {
	lines := strings.Split(text, "\n")
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	start, si := -1, 0
	inServices := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if indent(l) == 0 && t != "" && !strings.HasPrefix(t, "#") {
			inServices = t == "services:"
			continue
		}
		if inServices && (t == svc+":" || t == `"`+svc+`":`) && start < 0 {
			start, si = i, indent(l)
			break
		}
	}
	if start < 0 {
		return "", fmt.Errorf("compose 파일에서 서비스 %s 를 찾지 못했습니다", svc)
	}
	end, ki := len(lines), -1
	portsAt := -1
	for i := start + 1; i < len(lines); i++ {
		l, t := lines[i], strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if indent(l) <= si {
			end = i
			break
		}
		if ki < 0 {
			ki = indent(l)
		}
		if indent(l) == ki && (t == "ports:" || strings.HasPrefix(t, "ports: ")) {
			if t != "ports:" {
				return "", fmt.Errorf("%s 의 ports 가 한 줄로 적혀 있어 자동으로 고칠 수 없습니다", svc)
			}
			portsAt = i
		}
	}
	if ki < 0 {
		ki = si + 2
	}
	var add []string
	if portsAt >= 0 {
		// After the last entry of the list (comments in it stay).
		at, li := portsAt+1, -1
		for i := portsAt + 1; i < end; i++ {
			l, t := lines[i], strings.TrimSpace(lines[i])
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "#") && indent(l) > ki {
				continue
			}
			if !strings.HasPrefix(t, "- ") || indent(l) < ki {
				break
			}
			li, at = indent(l), i+1
		}
		if li < 0 {
			li = ki + 2
		}
		for _, p := range ports {
			add = append(add, strings.Repeat(" ", li)+`- "`+p+`"`)
		}
		return strings.Join(slices.Insert(lines, at, add...), "\n"), nil
	}
	// No ports yet: a new key at the end of the service.
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	add = append(add, strings.Repeat(" ", ki)+"ports:")
	for _, p := range ports {
		add = append(add, strings.Repeat(" ", ki+2)+`- "`+p+`"`)
	}
	return strings.Join(slices.Insert(lines, at, add...), "\n"), nil
}

// after: the apps an app starts after (x-openraid.after).
func (m *Manager) after(app string) []string {
	data, _ := os.ReadFile(filepath.Join(m.appDir(app), "compose.yaml"))
	return analyze(string(data)).After
}

// delay: seconds to wait after starting an app (x-openraid.delay).
func (m *Manager) delay(app string) int {
	data, _ := os.ReadFile(filepath.Join(m.appDir(app), "compose.yaml"))
	return analyze(string(data)).Delay
}

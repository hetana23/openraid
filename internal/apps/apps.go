// Package apps runs Docker apps — docs/ko/design-docker.md.
//
// Every app is one Compose project. Its compose.yaml (and an optional .env)
// lives on the boot USB under /boot/config/apps/<name>/, so the app list
// survives array changes and is part of the config backup. The project
// directory is the app's appdata folder, so relative paths in compose.yaml
// ("./config") land on the cache SSD, never on the USB.
//
// The engine (dockerd, containerd) runs only while apps exist and the array
// is up: Start after the array starts, Stop before it stops.
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"

	"gopkg.in/yaml.v3"
)

// Compose is the Compose v2 binary, run standalone (no docker CLI in the
// image: everything else goes through the Engine API).
const Compose = "docker-compose"

// Owner of appdata: nobody:users, like the shares, so files an app writes
// can be edited over SMB.
const (
	PUID = 65534
	PGID = 100
)

var (
	ErrNotFound = errors.New("no such app")
	// ErrBusy: another operation on the same app is still running.
	ErrBusy = errors.New("이 앱의 다른 작업이 아직 진행 중입니다")
)

// RefusedError is a request that cannot be done as asked; Reason is for
// the user.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// Paths is where Docker keeps its data and where apps keep theirs.
type Paths struct {
	DataRoot string // images and layers (dockerd data-root)
	AppData  string // parent of every app's own folder
}

// Engine is the part of the Docker Engine API the manager uses.
type Engine interface {
	Ping(ctx context.Context) error
	Containers(ctx context.Context) ([]Container, error)
	Image(ctx context.Context, ref string) (ImageInfo, error)
	RemoteDigest(ctx context.Context, ref string) (string, error)
	Tag(ctx context.Context, id, repo, tag string) error
	Stats(ctx context.Context, id string) (Usage, error)
	ImageUsage(ctx context.Context) (total, unused int64, err error)
	PruneImages(ctx context.Context) error
	Exec(ctx context.Context, container string) (Terminal, error)
	Networks(ctx context.Context) ([]Network, error)
	CreateNetwork(ctx context.Context, s NetworkSpec) error
	RemoveNetwork(ctx context.Context, name string) error
}

// App is one app as the API shows it.
type App struct {
	Name     string `json:"name"`
	Image    string `json:"image"`
	WebURL   string `json:"webUrl"` // always "" here: the UI builds it from webPort
	WebPort  int    `json:"webPort,omitempty"`
	Ports    []int  `json:"ports"`
	State    string `json:"state"` // running | stopped | partial | starting | error
	Services int    `json:"services"`
	Running  int    `json:"running"`
	// Op is the operation in progress (install, update, start, stop,
	// remove) and Error the last one's failure.
	Op    string `json:"op,omitempty"`
	Error string `json:"error,omitempty"`
	// Update: its part in the current or last run of updates (progress.go).
	Update *UpdateProgress `json:"update,omitempty"`
	// LastBackup of the appdata (RFC 3339), "" if never.
	LastBackup string `json:"lastBackup,omitempty"`

	CPUPercent      float64 `json:"cpuPercent"`
	MemBytes        uint64  `json:"memBytes"`
	UpdateAvailable bool    `json:"updateAvailable"`
	// UpdateChecked: its images were compared with the registry (or pulled)
	// since the service started; without it nothing is known about updates.
	UpdateChecked bool `json:"updateChecked"`

	Autostart bool `json:"autostart"`
	// AutoUpdate: updates by itself when a new version is found.
	AutoUpdate bool     `json:"autoUpdate"`
	Host       bool     `json:"host,omitempty"`      // uses the NAS's own network
	WebTLS     bool     `json:"webTls,omitempty"`    // the web page speaks HTTPS
	StartedAt  string   `json:"startedAt,omitempty"` // RFC 3339
	Links      []Link   `json:"links"`               // published ports
	Folders    []Folder `json:"folders"`
	// Containers are its containers' names; Via the apps whose container's
	// network it uses (a VPN), which publish its ports.
	Containers []string `json:"containers"`
	Via        []string `json:"via,omitempty"`
	// Address is its own address on the home network (the LAN network):
	// the web page is there, not on the NAS.
	Address string `json:"address,omitempty"`
	// WebPath follows the port in the web page's address (x-openraid.webui).
	WebPath string `json:"webPath,omitempty"`
	// Health of its containers with a health check: healthy, unhealthy or
	// starting ("" without one); Paused: all running ones are paused.
	Health string `json:"health,omitempty"`
	// Trouble: it fails by itself, and what is known about it.
	Trouble string `json:"trouble,omitempty"`
}

// Link is a published port.
type Link struct {
	Host int    `json:"host"`
	App  int    `json:"app"`
	Type string `json:"type"` // tcp | udp
}

// Folder is a NAS folder the app sees. NAS is relative to the shares;
// empty for the app's own folder.
type Folder struct {
	App string `json:"app"`
	NAS string `json:"nas"`
}

// Manager manages the apps and the engine.
type Manager struct {
	Dir        string // /boot/config/apps
	Writable   bool   // false on the built-in config: nothing is saved
	DaemonJSON string // /etc/docker/daemon.json
	EnvDir     string // generated per-app env files (RAM)
	// Locate says where Docker data and appdata go; an error means the
	// storage is not ready (array stopped, cache missing) and apps wait.
	Locate func() (Paths, error)
	TZ     func() string
	// Reserved are host ports apps may not publish (web UI, SMB, SSH).
	Reserved map[int]string

	Run    sysexec.Runner
	Stream sysexec.LineRunner // Run, with each line as it comes (pulls)
	Engine Engine
	Chown  func(path string) error // nobody:users for appdata folders
	// FixOwners gives what root owns at a path to nobody:users.
	FixOwners func(ctx context.Context, path string) (int, error)
	// PoolUp: the array's shares are mounted; Root relocates them in tests.
	PoolUp func() bool
	Root   string
	// Async runs background operations; tests make it synchronous.
	Async func(func())
	// BackupRoot is where appdata backups go (on the parity-protected
	// pool); an error means the pool is not up.
	BackupRoot func() (string, error)
	// DiskAppData is where app folders are without an SSD pool (data disk
	// 1), to find the ones left there after a pool was added. nil: none.
	DiskAppData func() string
	// Notify sends an alert (new app versions); nil: none.
	Notify     func(title, message string)
	told       map[string]bool // apps already told to have an update
	BackupKeep int             // backups kept per app (Backup with keep 0)
	now        func() time.Time

	cfg        config.AppsConfig
	configPath string
	// OnSettings runs after the app settings changed (reschedule).
	OnSettings func()

	usageC    usageCache
	updates   map[string]bool // app -> newer image in the registry
	checkedAt time.Time
	checked   map[string]bool // apps whose images were all compared, or pulled

	mu       sync.Mutex
	ops      map[string]string         // app -> operation in progress
	held     map[string]bool           // apps whose containers an operation changes now (hold.go)
	changed  chan struct{}             // closed when ops or held got smaller
	errs     map[string]string         // app -> last failure
	run      map[string]UpdateProgress // the apps of the current or last run of updates
	problem  string                    // why the engine is not running though apps exist
	troubles map[string]trouble        // app -> failing by itself (trouble.go)
}

// New returns a manager with the system defaults.
func New(dir string, writable bool, locate func() (Paths, error), engine Engine) *Manager {
	return &Manager{
		Dir: dir, Writable: writable, DaemonJSON: "/etc/docker/daemon.json",
		EnvDir: "/run/openraid/apps", Locate: locate, Engine: engine,
		TZ:       func() string { return "UTC" },
		Reserved: map[int]string{22: "SSH", 80: "관리 화면", 443: "관리 화면", 445: "SMB"},
		Run:      sysexec.Run,
		Stream:   sysexec.Stream,
		Async:    func(f func()) { go f() },
		now:      time.Now,
	}
}

// SetReserved replaces the host ports apps may not publish (the web UI's
// ports can change while running).
func (m *Manager) SetReserved(r map[int]string) {
	m.mu.Lock()
	m.Reserved = r
	m.mu.Unlock()
}

func (m *Manager) appDir(name string) string { return filepath.Join(m.Dir, name) }

// Names lists the apps: folders under Dir holding a compose.yaml.
func (m *Manager) Names() []string {
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && ValidName(e.Name()) == nil {
			if _, err := os.Stat(filepath.Join(m.Dir, e.Name(), "compose.yaml")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

func (m *Manager) exists(name string) bool {
	_, err := os.Stat(filepath.Join(m.appDir(name), "compose.yaml"))
	return err == nil
}

// stoppedByUser: the user stopped the app, so Start leaves it stopped.
func (m *Manager) stoppedByUser(name string) bool {
	_, err := os.Stat(filepath.Join(m.appDir(name), "stopped"))
	return err == nil
}

// autostart: the app starts with the array.
func (m *Manager) autostart(name string) bool {
	_, err := os.Stat(filepath.Join(m.appDir(name), "manual"))
	return err != nil
}

// SetAutostart says whether the app starts with the array.
func (m *Manager) SetAutostart(name string, on bool) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	if !m.exists(name) {
		return ErrNotFound
	}
	return m.mark(name, "manual", !on)
}

// mark creates or removes a marker file of an app.
func (m *Manager) mark(name, marker string, on bool) error {
	f := filepath.Join(m.appDir(name), marker)
	if _, err := os.Stat(f); (err == nil) == on {
		return nil // spare the USB
	}
	if on {
		return os.WriteFile(f, nil, 0o644)
	}
	return os.Remove(f)
}

// Problem says why apps are not running although some exist ("" if fine).
func (m *Manager) Problem() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.problem
}

func (m *Manager) setProblem(p string) {
	m.mu.Lock()
	m.problem = p
	m.mu.Unlock()
}

// engineUp: dockerd answers.
func (m *Manager) engineUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return m.Engine.Ping(ctx) == nil
}

// daemonConfig is /etc/docker/daemon.json. No live-restore: containers
// must really stop before the array unmounts (openraidd restarts do not
// touch dockerd anyway; dockerd itself only changes with an OS update).
func daemonConfig(dataRoot string) []byte {
	b, _ := json.MarshalIndent(map[string]any{
		"data-root":  dataRoot,
		"log-driver": "json-file",
		"log-opts":   map[string]string{"max-size": "10m", "max-file": "3"},
	}, "", "  ")
	return append(b, '\n')
}

// ensureEngine starts dockerd with its data on the array/cache, and
// makes the networks apps may use.
func (m *Manager) ensureEngine(ctx context.Context) (Paths, error) {
	p, err := m.startEngine(ctx)
	if err != nil {
		return p, err
	}
	if err := m.ensureNetworks(ctx); err != nil {
		slog.Warn("app networks", "err", err)
	}
	return p, nil
}

func (m *Manager) startEngine(ctx context.Context) (Paths, error) {
	if !m.Settings().Enabled {
		return Paths{}, &RefusedError{Reason: "Docker 가 꺼져 있습니다. Docker 설정에서 켜세요"}
	}
	p, err := m.Locate()
	if err != nil {
		return Paths{}, err
	}
	if err := os.MkdirAll(p.DataRoot, 0o710); err != nil {
		return Paths{}, err
	}
	if err := os.MkdirAll(p.AppData, 0o775); err != nil {
		return Paths{}, err
	}
	want := daemonConfig(p.DataRoot)
	old, _ := os.ReadFile(m.DaemonJSON)
	changed := string(old) != string(want)
	if changed {
		if err := os.MkdirAll(filepath.Dir(m.DaemonJSON), 0o755); err != nil {
			return Paths{}, err
		}
		if err := os.WriteFile(m.DaemonJSON, want, 0o644); err != nil {
			return Paths{}, err
		}
	}
	up := m.engineUp(ctx)
	if up && !changed {
		return p, nil
	}
	verb := "start"
	if up {
		verb = "restart" // data-root moved (cache added or removed)
	}
	if err := m.systemctl(ctx, verb, "docker.service"); err != nil {
		return Paths{}, fmt.Errorf("Docker 엔진을 시작하지 못했습니다: %w", err)
	}
	for i := 0; i < 60; i++ {
		if m.engineUp(ctx) {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return Paths{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return Paths{}, errors.New("Docker 엔진이 응답하지 않습니다")
}

func (m *Manager) systemctl(ctx context.Context, args ...string) error {
	res, err := m.Run(ctx, "systemctl", args...)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(res.Output)))
	}
	return err
}

// compose runs docker-compose for one app.
func (m *Manager) compose(ctx context.Context, p Paths, name string, args ...string) error {
	return m.composeLines(ctx, p, name, nil, args...)
}

// composeLines is compose with each line of its output as it comes.
func (m *Manager) composeLines(ctx context.Context, p Paths, name string, onLine func(string), args ...string) error {
	dir := m.appDir(name)
	gen := filepath.Join(m.EnvDir, name+".env")
	appData := filepath.Join(p.AppData, name)
	env := m.genEnv(appData)
	if err := os.MkdirAll(m.EnvDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(gen, []byte(env), 0o600); err != nil {
		return err
	}
	a := []string{"-p", name, "--project-directory", appData, "-f", filepath.Join(dir, "compose.yaml"), "--env-file", gen}
	if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
		a = append(a, "--env-file", filepath.Join(dir, ".env")) // the user's values win
	}
	a = append(a, args...)
	var res sysexec.Result
	var err error
	if onLine != nil {
		res, err = m.Stream(ctx, onLine, Compose, a...)
	} else {
		res, err = m.Run(ctx, Compose, a...)
	}
	if err == nil && res.ExitCode != 0 {
		err = errors.New(lastLines(string(res.Output), 6))
	}
	return err
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// prepareAppData makes the app's folder, owned by nobody:users.
func (m *Manager) prepareAppData(p Paths, name string) error {
	d := filepath.Join(p.AppData, name)
	if _, err := os.Stat(d); err != nil {
		if err := os.MkdirAll(d, 0o775); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o775)
		if m.Chown != nil {
			if err := m.Chown(d); err != nil {
				return err
			}
		}
	}
	return m.prepareBindDirs(d, name)
}

// prepareBindDirs makes the app's missing relative bind folders (./config,
// ./incomplete) owned like shared files. Docker would make them as root,
// and apps that run as an ordinary user (PUID) then cannot write there
// (seen on the NAS: qBittorrent's ./incomplete, "Permission denied").
// Existing folders are left as they are.
func (m *Manager) prepareBindDirs(appdata, name string) error {
	data, err := os.ReadFile(filepath.Join(m.appDir(name), "compose.yaml"))
	if err != nil {
		return nil
	}
	var f composeFile
	if yaml.Unmarshal(data, &f) != nil {
		return nil
	}
	for _, svc := range f.Services {
		for _, v := range svc.Volumes {
			src := volumeSource(v)
			if !strings.HasPrefix(src, ".") {
				continue // absolute, home or a named volume
			}
			rel := filepath.Clean(src)
			if rel == "." || !filepath.IsLocal(rel) || filepath.Ext(rel) != "" {
				continue // the folder itself, outside it, or a file (./app.conf)
			}
			// Make each missing folder on the way, and only those.
			p := appdata
			for _, part := range strings.Split(rel, string(filepath.Separator)) {
				p = filepath.Join(p, part)
				if err := m.makeDir(p); err != nil {
					return err
				}
			}
		}
	}
	return m.makeShareDirs(f)
}

// Start brings the apps up after the array started: the engine only when
// apps exist, and every app that starts by itself. When the engine runs
// already (only this daemon restarted), apps the user stopped stay stopped.
func (m *Manager) Start(ctx context.Context) error {
	names := m.Names()
	if len(names) == 0 || !m.Settings().Enabled {
		m.setProblem("")
		return nil
	}
	wasUp := m.engineUp(ctx)
	p, err := m.ensureEngine(ctx)
	if err != nil {
		m.setProblem("앱을 시작하지 않았습니다: " + err.Error())
		return err
	}
	m.setProblem("")
	for _, n := range m.startOrder(names) {
		if wasUp && m.stoppedByUser(n) {
			continue
		}
		if !wasUp && m.Writable {
			if err := m.mark(n, "stopped", !m.autostart(n)); err != nil {
				slog.Warn("app marker", "app", n, "err", err)
			}
		}
		if !wasUp && !m.autostart(n) {
			// After a power failure Docker starts it again by itself.
			_ = m.compose(ctx, p, n, "stop")
			continue
		}
		if err := m.prepareAppData(p, n); err != nil {
			slog.Error("app folder", "app", n, "err", err)
			continue
		}
		if err := m.compose(ctx, p, n, "up", "-d", "--remove-orphans"); err != nil {
			m.setErr(n, err)
			slog.Error("app did not start", "app", n, "err", err)
			continue
		}
		if d := m.delay(n); d > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(d) * time.Second):
			}
		}
	}
	return nil
}

// Stop stops every app and the engine before the array stops.
func (m *Manager) Stop(ctx context.Context) error {
	if !m.engineUp(ctx) {
		return nil
	}
	p, err := m.Locate()
	for _, n := range m.Names() {
		if err != nil {
			break
		}
		if cerr := m.compose(ctx, p, n, "stop"); cerr != nil {
			slog.Warn("app stop", "app", n, "err", cerr)
		}
	}
	return m.systemctl(ctx, "stop", "docker.socket", "docker.service", "containerd.service")
}

func (m *Manager) setErr(name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.errs == nil {
		m.errs = map[string]string{}
	}
	if err == nil {
		delete(m.errs, name)
	} else {
		m.errs[name] = explain(err.Error())
	}
}

// begin marks an operation on an app; false if one is already running.
func (m *Manager) begin(name, op string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ops == nil {
		m.ops = map[string]string{}
	}
	if _, busy := m.ops[name]; busy {
		return false
	}
	m.ops[name] = op
	if op == "update" {
		m.updateBegins(name)
	}
	return true
}

func (m *Manager) end(name string, err error) {
	m.mu.Lock()
	if m.ops[name] == "update" {
		m.updateEnds(name, err)
	}
	delete(m.ops, name)
	m.wake()
	m.mu.Unlock()
	m.setErr(name, err)
	if err != nil {
		slog.Error("app operation failed", "app", name, "err", err)
	}
}

// background runs op for an app with a generous timeout (image pulls), after
// other operations on its containers (hold.go).
func (m *Manager) background(name, op string, fn func(ctx context.Context) error) error {
	return m.backgroundFree(name, op, func(ctx context.Context) error {
		release, err := m.hold(ctx, name)
		if err != nil {
			return err
		}
		defer release()
		return fn(ctx)
	})
}

// backgroundFree is background for an op that takes hold itself.
func (m *Manager) backgroundFree(name, op string, fn func(ctx context.Context) error) error {
	if !m.begin(name, op) {
		return ErrBusy
	}
	m.Async(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		m.end(name, fn(ctx))
	})
	return nil
}

// List returns the apps with their containers' state.
func (m *Manager) List(ctx context.Context) ([]App, error) {
	names := m.Names()
	byProject := map[string][]Container{}
	if len(names) > 0 && m.engineUp(ctx) {
		cs, err := m.Engine.Containers(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			p := c.Labels["com.docker.compose.project"]
			byProject[p] = append(byProject[p], c)
		}
	}
	p, _ := m.Locate()
	var all []Container
	for _, cs := range byProject {
		all = append(all, cs...)
	}
	usage := m.usage(all)
	backupAt := map[string]time.Time{}
	for _, n := range names {
		backupAt[n] = m.lastBackup(n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]App, 0, len(names))
	for _, n := range names {
		a := App{Name: n, Ports: []int{}, Links: []Link{}, Folders: []Folder{}, Autostart: m.autostart(n), Op: m.ops[n], Error: m.errs[n], Trouble: m.troubles[n].text, UpdateAvailable: m.updates[n], UpdateChecked: m.checked[n]}
		if u, ok := m.run[n]; ok {
			a.Update = &u
		}
		if t := backupAt[n]; !t.IsZero() {
			a.LastBackup = t.Format(time.RFC3339)
		}
		cs := byProject[n]
		slices.SortFunc(cs, func(x, y Container) int {
			return strings.Compare(x.Labels["com.docker.compose.service"], y.Labels["com.docker.compose.service"])
		})
		for _, c := range cs {
			a.Services++
			if c.State == "running" {
				a.Running++
				a.CPUPercent += usage[c.ID].CPUPercent
				a.MemBytes += usage[c.ID].MemBytes
				if a.StartedAt == "" {
					a.StartedAt = usage[c.ID].StartedAt
				}
			}
			// After a pull moved the tag, Docker shows the old container's
			// image as a bare ID; the compose file's name reads better.
			if a.Image == "" && !strings.HasPrefix(c.Image, "sha256:") {
				a.Image = c.Image
			}
			for _, pt := range c.Ports {
				l := Link{Host: pt.PublicPort, App: pt.PrivatePort, Type: pt.Type}
				if l.Host > 0 && !slices.Contains(a.Links, l) { // listed for IPv4 and IPv6
					a.Links = append(a.Links, l)
				}
				if pt.PublicPort > 0 && !slices.Contains(a.Ports, pt.PublicPort) {
					a.Ports = append(a.Ports, pt.PublicPort)
				}
			}
			for _, mt := range c.Mounts {
				// several containers of one app often share a folder: list it once
				if f := (Folder{App: mt.Destination, NAS: nasFolder(p, n, mt.Source)}); mt.Type == "bind" && !slices.Contains(a.Folders, f) {
					a.Folders = append(a.Folders, f)
				}
			}
		}
		slices.SortFunc(a.Folders, func(x, y Folder) int { return strings.Compare(x.App, y.App) })
		data, _ := os.ReadFile(filepath.Join(m.appDir(n), "compose.yaml"))
		r := analyze(string(data))
		a.Containers = m.containerNames(n)
		a.Via = m.joins(n)
		// Through another container: its ports, where they lead to this app.
		for _, c := range all {
			if !slices.ContainsFunc(c.Names, func(x string) bool { return slices.Contains(r.Joins, strings.TrimPrefix(x, "/")) }) {
				continue
			}
			for _, pt := range c.Ports {
				l := Link{Host: pt.PublicPort, App: pt.PrivatePort, Type: pt.Type}
				if l.Host > 0 && slices.Contains(r.Inside, pt.PrivatePort) && !slices.Contains(a.Links, l) {
					a.Links = append(a.Links, l)
					if !slices.Contains(a.Ports, l.Host) {
						a.Ports = append(a.Ports, l.Host)
					}
				}
			}
		}
		if len(r.Inside) > 0 && r.Web == 0 {
			for _, l := range a.Links {
				if l.App == r.Inside[0] && l.Type != "udp" {
					r.Web = l.Host
				}
			}
		}
		a.Host = len(r.HostTCP) > 0
		if len(a.Ports) == 0 { // stopped, or in the host's network
			a.Ports = append(a.Ports, r.Ports...)
		}
		slices.Sort(a.Ports)
		if len(a.Ports) > 0 {
			a.WebPort = a.Ports[0]
		}
		// The first port in the file is the web page, by convention.
		if r.Web > 0 && slices.Contains(a.Ports, r.Web) {
			a.WebPort = r.Web
		}
		a.WebTLS = r.HTTPS
		inside := a.WebPort
		for _, l := range a.Links {
			if l.Host == a.WebPort && l.Type != "udp" {
				inside = l.App
			}
		}
		a.WebTLS = a.WebTLS || inside == 443
		if notWeb[inside] {
			a.WebPort = 0
		}
		for _, c := range cs {
			if n, ok := c.NetworkSettings.Networks[LANNetwork]; ok && n.IPAddress != "" && a.Address == "" {
				a.Address = n.IPAddress
			}
		}
		if a.Address == "" && len(r.LAN) > 0 {
			a.Address = r.LAN[0] // stopped
		}
		if a.Address != "" {
			a.WebPort = 0
			for _, p := range r.Inside {
				if !notWeb[p] {
					a.WebPort = p
					break
				}
			}
			a.WebTLS = r.HTTPS || a.WebPort == 443
		}
		if tls, port, path, ok := webUI(r.WebUI); ok && r.WebUI != "" {
			a.WebPath, a.WebTLS = path, tls
			if port > 0 {
				a.WebPort = 0
				if a.Address != "" || a.Host {
					a.WebPort = port
				}
				for _, l := range a.Links {
					if l.App == port && l.Type != "udp" {
						a.WebPort = l.Host
					}
				}
			}
		}
		paused := 0
		for _, c := range cs {
			if c.State == "paused" {
				paused++
			}
			switch {
			case strings.Contains(c.Status, "(unhealthy)"):
				a.Health = "unhealthy"
			case strings.Contains(c.Status, "(health: starting)") && a.Health != "unhealthy":
				a.Health = "starting"
			case strings.Contains(c.Status, "(healthy)") && a.Health == "":
				a.Health = "healthy"
			}
		}
		switch {
		case a.Op != "":
			a.State = "starting"
		case paused > 0 && a.Running == 0:
			a.State = "paused"
		case a.Services > 0 && a.Running == a.Services:
			a.State = "running"
		case a.Running > 0:
			a.State = "partial"
		case a.Error != "":
			a.State = "error"
		default:
			a.State = "stopped"
		}
		a.AutoUpdate = m.ownAutoUpdate(n, m.cfg.AutoUpdate) // mu is held
		if a.Image == "" {
			a.Image = firstImage(filepath.Join(m.appDir(n), "compose.yaml"))
		}
		out = append(out, a)
	}
	return out, nil
}

// Ports a browser cannot open: SSH, mail, DNS, MQTT and databases.
// The form has the same list (web/src/lib/compose.ts).
var notWeb = map[int]bool{21: true, 22: true, 25: true, 53: true, 1433: true, 1883: true, 2222: true, 3306: true, 5432: true, 6379: true, 27017: true}

// Input is an app as the user gives it.
type Input struct {
	Name    string `json:"name"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
	Forms   []Form `json:"forms,omitempty"` // Get only: the form, when it can show the app
}

func (m *Manager) refuse(format string, a ...any) error {
	return &RefusedError{Reason: fmt.Sprintf(format, a...)}
}

// Check validates an app without saving it: errors refuse it, warnings
// need the user's acknowledgement.
func (m *Manager) Check(ctx context.Context, in Input, update bool) (Report, error) {
	if err := ValidName(in.Name); err != nil {
		return Report{}, &RefusedError{Reason: err.Error()}
	}
	if !update && m.exists(in.Name) {
		return Report{}, m.refuse("앱 %s가 이미 있습니다", in.Name)
	}
	if update && !m.exists(in.Name) {
		return Report{}, ErrNotFound
	}
	r := analyze(in.Compose)
	m.checkJoins(in.Name, &r)
	m.checkNetworks(in.Name, &r)
	for _, n := range r.After {
		if n == in.Name || !m.exists(n) {
			r.Errors = append(r.Errors, fmt.Sprintf("x-openraid.after: 앱 %s 가 없습니다", n))
		}
	}
	// Ports the other apps already publish.
	others := map[int]string{}
	for _, n := range m.Names() {
		if n == in.Name {
			continue
		}
		data, _ := os.ReadFile(filepath.Join(m.appDir(n), "compose.yaml"))
		for _, p := range analyze(string(data)).Ports {
			others[p] = n
		}
	}
	m.mu.Lock()
	reserved := m.Reserved
	m.mu.Unlock()
	for _, p := range r.Ports {
		if what, ok := reserved[p]; ok {
			hint := fmt.Sprintf("다른 번호를 고르세요 (예: %d)", 8000+p%1000)
			if slices.Contains(r.HostTCP, p) {
				hint = "이 앱은 앱 전용 네트워크에서 쓰세요"
			}
			r.Errors = append(r.Errors, fmt.Sprintf("포트 %d번은 NAS(%s)가 이미 씁니다. %s", p, what, hint))
		} else if app, ok := others[p]; ok {
			r.Errors = append(r.Errors, fmt.Sprintf("포트 %d번은 다른 앱(%s)이 이미 씁니다", p, app))
		}
	}
	if len(r.Errors) == 0 {
		// Compose's own check (interpolation, schema) on a scratch copy.
		if err := m.composeConfigCheck(ctx, in); err != nil {
			r.Errors = append(r.Errors, "compose 파일 오류: "+err.Error())
		}
	}
	return r, nil
}

// composeConfigCheck runs `docker-compose config -q` on a scratch copy.
func (m *Manager) composeConfigCheck(ctx context.Context, in Input) error {
	tmp, err := os.MkdirTemp("", "openraid-app-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte(in.Compose), 0o600); err != nil {
		return err
	}
	args := []string{"-p", in.Name, "--project-directory", tmp, "-f", filepath.Join(tmp, "compose.yaml")}
	gen := filepath.Join(tmp, "gen.env")
	_ = os.WriteFile(gen, []byte(m.genEnv(tmp)), 0o600)
	args = append(args, "--env-file", gen)
	if strings.TrimSpace(in.Env) != "" {
		_ = os.WriteFile(filepath.Join(tmp, ".env"), []byte(in.Env), 0o600)
		args = append(args, "--env-file", filepath.Join(tmp, ".env"))
	}
	res, err := m.Run(ctx, Compose, append(args, "config", "-q")...)
	if err == nil && res.ExitCode != 0 {
		err = errors.New(lastLines(string(res.Output), 3))
	}
	return err
}

func (m *Manager) checkWritable() error {
	if !m.Writable {
		return &RefusedError{Reason: "설정이 부팅 USB에 저장되지 않는 상태라 앱을 바꿀 수 없습니다"}
	}
	return nil
}

// save writes the app's files to the USB.
func (m *Manager) save(in Input) error {
	dir := m.appDir(in.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, "compose.yaml"), []byte(in.Compose)); err != nil {
		return err
	}
	envPath := filepath.Join(dir, ".env")
	if strings.TrimSpace(in.Env) == "" {
		_ = os.Remove(envPath)
	} else if err := writeAtomic(envPath, []byte(in.Env)); err != nil {
		return err
	}
	config.SyncFS(dir)
	return nil
}

// Create saves a new app and starts it in the background (image pulls can
// take minutes). acknowledged must be true when the check had warnings.
func (m *Manager) Create(ctx context.Context, in Input, acknowledged bool) error {
	return m.put(ctx, in, acknowledged, false)
}

// Update replaces an app's compose file and recreates what changed.
func (m *Manager) Update(ctx context.Context, in Input, acknowledged bool) error {
	return m.put(ctx, in, acknowledged, true)
}

func (m *Manager) put(ctx context.Context, in Input, acknowledged, update bool) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	r, err := m.Check(ctx, in, update)
	if err != nil {
		return err
	}
	if len(r.Errors) > 0 {
		return &RefusedError{Reason: strings.Join(r.Errors, "\n")}
	}
	if len(r.Warnings) > 0 && !acknowledged {
		return &RefusedError{Reason: "경고를 확인해야 합니다: " + strings.Join(r.Warnings, "; ")}
	}
	op := "install"
	var before string
	if update {
		op = "update"
		b, _ := os.ReadFile(filepath.Join(m.appDir(in.Name), "compose.yaml"))
		before = string(b)
	}
	if !m.begin(in.Name, op) {
		return ErrBusy
	}
	if err := m.save(in); err != nil {
		m.end(in.Name, nil)
		return err
	}
	m.mu.Lock()
	delete(m.ops, in.Name) // background() takes it again
	m.mu.Unlock()
	return m.background(in.Name, op, func(ctx context.Context) error {
		p, err := m.ensureEngine(ctx)
		if err != nil {
			return err
		}
		m.setProblem("")
		if err := m.prepareAppData(p, in.Name); err != nil {
			return err
		}
		if err := m.handOver(ctx, p, in.Name, before, in.Compose); err != nil {
			return err
		}
		if err := m.compose(ctx, p, in.Name, "up", "-d", "--remove-orphans"); err != nil {
			return err
		}
		m.rejoin(ctx, p, in.Name)
		return nil
	})
}

// SetRunning starts or stops an app now. SetAutostart decides about reboots.
func (m *Manager) SetRunning(ctx context.Context, name string, running bool) error {
	if !m.exists(name) {
		return ErrNotFound
	}
	op := "stop"
	if running {
		op = "start"
	}
	return m.background(name, op, func(ctx context.Context) error {
		if running {
			_ = m.mark(name, "stopped", false)
			p, err := m.ensureEngine(ctx)
			if err != nil {
				return err
			}
			if err := m.prepareAppData(p, name); err != nil {
				return err
			}
			if err := m.compose(ctx, p, name, "up", "-d", "--remove-orphans"); err != nil {
				return err
			}
			m.rejoin(ctx, p, name)
			return nil
		}
		if m.Writable {
			_ = m.mark(name, "stopped", true)
		}
		if !m.engineUp(ctx) {
			return nil
		}
		p, err := m.Locate()
		if err != nil {
			return err
		}
		_ = m.compose(ctx, p, name, "unpause") // a paused one cannot stop
		return m.compose(ctx, p, name, "stop")
	})
}

// SetPaused pauses or resumes a running app's containers (Unraid's pause):
// they keep their memory and continue where they were.
func (m *Manager) SetPaused(_ context.Context, name string, paused bool) error {
	if !m.exists(name) {
		return ErrNotFound
	}
	op := "unpause"
	if paused {
		op = "pause"
	}
	return m.background(name, op, func(ctx context.Context) error {
		p, err := m.Locate()
		if err != nil {
			return err
		}
		return m.compose(ctx, p, name, op)
	})
}

// Restart restarts a running app.
func (m *Manager) Restart(_ context.Context, name string) error {
	if !m.exists(name) {
		return ErrNotFound
	}
	return m.background(name, "restart", func(ctx context.Context) error {
		p, err := m.ensureEngine(ctx)
		if err != nil {
			return err
		}
		_ = m.compose(ctx, p, name, "unpause")
		if err := m.compose(ctx, p, name, "restart"); err != nil {
			return err
		}
		m.rejoin(ctx, p, name)
		return nil
	})
}

// Delete removes an app: its containers, its files on the USB and, when
// asked, its appdata folder. Images stay until the engine prunes them.
func (m *Manager) Delete(ctx context.Context, name string, removeData bool) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	if !m.exists(name) {
		return ErrNotFound
	}
	return m.background(name, "remove", func(ctx context.Context) error {
		p, perr := m.Locate()
		if m.engineUp(ctx) && perr == nil {
			if err := m.compose(ctx, p, name, "down", "--remove-orphans"); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(m.appDir(name)); err != nil {
			return err
		}
		config.SyncFS(m.Dir)
		if removeData && perr == nil {
			if err := os.RemoveAll(filepath.Join(p.AppData, name)); err != nil {
				return err
			}
		}
		m.setErr(name, nil)
		if len(m.Names()) == 0 {
			// Light and fast: no apps, no engine.
			return m.systemctl(ctx, "stop", "docker.socket", "docker.service", "containerd.service")
		}
		return nil
	})
}

// Logs returns the app's recent log lines.
func (m *Manager) Logs(ctx context.Context, name string, tail int) (string, error) {
	if !m.exists(name) {
		return "", ErrNotFound
	}
	if !m.engineUp(ctx) {
		return "", &RefusedError{Reason: "Docker 엔진이 돌고 있지 않습니다"}
	}
	p, err := m.Locate()
	if err != nil {
		return "", err
	}
	if tail <= 0 || tail > 2000 {
		tail = 200
	}
	dir := m.appDir(name)
	res, err := m.Run(ctx, Compose, "-p", name, "--project-directory", filepath.Join(p.AppData, name), "-f", filepath.Join(dir, "compose.yaml"),
		"logs", "--no-color", "--tail", fmt.Sprint(tail))
	if err != nil {
		return "", err
	}
	return ansi.ReplaceAllString(string(res.Output), ""), nil
}

// ansi matches terminal escape sequences (compose writes some even
// without a terminal).
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Compose returns an app's saved compose.yaml and .env (for editing).
func (m *Manager) Get(name string) (Input, error) {
	data, err := os.ReadFile(filepath.Join(m.appDir(name), "compose.yaml"))
	if err != nil {
		return Input{}, ErrNotFound
	}
	env, _ := os.ReadFile(filepath.Join(m.appDir(name), ".env"))
	forms, _ := ReadForm(name, string(data))
	return Input{Name: name, Compose: string(data), Env: string(env), Forms: forms}, nil
}

func writeAtomic(p string, data []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

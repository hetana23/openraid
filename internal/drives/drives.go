// Package drives attaches cloud storage (WebDAV: PikPak, Nextcloud, another
// NAS) as read-only folders under /mnt/drives — docs/ko/design-drives.md.
//
// Each drive is an rclone mount in a unit of its own, so it stays while
// openraidd restarts, and one that hangs or dies harms nothing else. The
// folder exists only while it is attached: a program that looks at it must
// see "not there", never "empty" (a media server would drop its library).
//
// A drive lives on the boot USB, config/drives/<name>.yaml, its password in
// <name>.secret next to it (never sent back by the API).
package drives

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

// Drive is a cloud drive as saved and as the API shows it.
type Drive struct {
	Name string `yaml:"name" json:"name"` // also its folder and what Windows shows
	URL  string `yaml:"url" json:"url"`
	Path string `yaml:"path,omitempty" json:"path"` // only this folder of it ("" all)
	User string `yaml:"user,omitempty" json:"user"`
	// Password is accepted on save only ("" keeps the saved one).
	Password string `yaml:"-" json:"password,omitempty"`
	// Access over SMB: private (Users may read) or public-read.
	Access string   `yaml:"access" json:"access"`
	Users  []string `yaml:"users,omitempty" json:"users"`
	Off    bool     `yaml:"off,omitempty" json:"off"`

	// Status (not saved).
	HasPassword bool   `yaml:"-" json:"hasPassword"`
	Folder      string `yaml:"-" json:"folder"`
	State       string `yaml:"-" json:"state"`
	Error       string `yaml:"-" json:"error,omitempty"`
}

// States.
const (
	StateOff       = "off"       // switched off, or the array is stopped
	StateWaiting   = "waiting"   // being attached, or not asked yet
	StateConnected = "connected" // attached and answering
	StateDown      = "down"      // not attached, or not answering
)

// RefusedError is a request that cannot be done, in words for the user.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(format string, a ...any) error { return &RefusedError{Reason: fmt.Sprintf(format, a...)} }

// ErrNotFound: no drive with that name.
var ErrNotFound = errors.New("not found")

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}$`)

// Manager keeps the drives and attaches them.
type Manager struct {
	Dir      string // /boot/config/drives
	Writable bool
	RunDir   string // /run/openraid/drives: rclone's settings (RAM, 0600)
	// CacheDir gives the folder for parts of files being read, on the SSD
	// pool; "" when there is none (then nothing is kept).
	CacheDir func() string
	Run      sysexec.Runner
	RunInput func(ctx context.Context, input []byte, name string, args ...string) (sysexec.Result, error)
	Mounted  func(dir string) bool
	// ShareNames are the SMB shares' names: a drive cannot take one.
	ShareNames func() []string
	// OnChange: the list for SMB may have changed.
	OnChange func()

	op   sync.Mutex // one attach or detach at a time
	mu   sync.Mutex // the fields below
	up   bool       // the array runs
	seen map[string]string
}

// New returns a manager for the drives in dir.
func New(dir string, writable bool) *Manager {
	return &Manager{Dir: dir, Writable: writable, RunDir: "/run/openraid/drives", CacheDir: func() string { return "" },
		Run: sysexec.Run, RunInput: sysexec.RunInput, Mounted: mounted, seen: map[string]string{}}
}

func unit(name string) string              { return "openraid-drive-" + name + ".service" }
func folder(name string) string            { return filepath.Join(config.DrivesRoot, name) }
func (m *Manager) file(n, e string) string { return filepath.Join(m.Dir, n+e) }
func (m *Manager) conf(name string) string { return filepath.Join(m.RunDir, name+".conf") }

func (m *Manager) load(name string) (Drive, error) {
	if !nameRE.MatchString(name) {
		return Drive{}, ErrNotFound
	}
	b, err := os.ReadFile(m.file(name, ".yaml"))
	if err != nil {
		return Drive{}, ErrNotFound
	}
	var d Drive
	if err := yaml.Unmarshal(b, &d); err != nil {
		return Drive{}, fmt.Errorf("%s: %w", name, err)
	}
	d.Name = name
	return d, check(&d)
}

// The secret names the server it is for: after the address was changed (or
// came from a settings backup) the password must not go to another one.
type secret struct {
	Server   string `yaml:"server"`
	Password string `yaml:"password"`
}

func server(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

func (m *Manager) password(d Drive) string {
	b, err := os.ReadFile(m.file(d.Name, ".secret"))
	var s secret
	if err != nil || yaml.Unmarshal(b, &s) != nil || s.Server != server(d.URL) {
		return ""
	}
	return s.Password
}

func (m *Manager) all() []Drive {
	es, _ := os.ReadDir(m.Dir)
	out := []Drive{}
	for _, e := range es {
		n, ok := strings.CutSuffix(e.Name(), ".yaml")
		if !ok || !nameRE.MatchString(n) {
			continue
		}
		d, err := m.load(n)
		if err != nil {
			slog.Warn("cloud drive", "name", n, "err", err)
			continue
		}
		out = append(out, d)
	}
	return out
}

// List returns every drive with its state. It never touches the drives'
// folders: looking into one that does not answer would block.
func (m *Manager) List() []Drive {
	out := m.all()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range out {
		d := &out[i]
		if d.Users == nil {
			d.Users = []string{}
		}
		d.Folder, d.HasPassword = folder(d.Name), m.password(*d) != ""
		problem, asked := m.seen[d.Name]
		switch {
		case d.Off || !m.up:
			d.State = StateOff
		case !asked:
			d.State = StateWaiting
		case problem != "":
			d.State, d.Error = StateDown, problem
		default:
			d.State = StateConnected
		}
	}
	return out
}

// Shares are the drives as SMB shares.
func (m *Manager) Shares() []config.Share {
	var out []config.Share
	for _, d := range m.all() {
		if !d.Off {
			s := config.Share{Name: d.Name, Comment: "외부 드라이브 (읽기 전용)", Access: d.Access, Storage: config.StorageDrive}
			if d.Access == config.AccessPrivate {
				s.ReadUsers = d.Users
			}
			out = append(out, s)
		}
	}
	return out
}

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// plain: a value rclone's settings file keeps as it is (no quotes around it,
// no %(name)s, no line of its own).
func plain(s string) bool {
	return !control(s) && !strings.Contains(s, "%(") && !strings.HasPrefix(s, `"`) && !strings.HasPrefix(s, "`") && s == strings.TrimSpace(s)
}

func check(d *Drive) error {
	if !nameRE.MatchString(d.Name) {
		return refuse("이름은 영문 소문자·숫자·-·_ 로 31자까지입니다")
	}
	d.URL = strings.TrimSpace(d.URL)
	u, err := url.Parse(d.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || !plain(d.URL) {
		return refuse("주소를 다시 확인하세요. https:// 로 시작하는 WebDAV 주소여야 합니다")
	}
	if u.User != nil {
		return refuse("아이디와 비밀번호는 주소가 아니라 아래 칸에 넣으세요")
	}
	if !plain(d.User) {
		return refuse("아이디를 다시 확인하세요")
	}
	d.Path = strings.Trim(strings.ReplaceAll(d.Path, "\\", "/"), "/")
	if control(d.Path) || d.Path != "" && slices.ContainsFunc(strings.Split(d.Path, "/"), func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return refuse("폴더 이름을 다시 확인하세요")
	}
	if d.Access == "" {
		d.Access = config.AccessPrivate
	}
	if d.Access != config.AccessPrivate && d.Access != config.AccessPublicRead {
		return refuse("누가 볼 수 있는지 고르세요")
	}
	for _, n := range d.Users {
		if err := config.ValidUserName(n); err != nil {
			return refuse("%s", err)
		}
	}
	return nil
}

// Restored checks a drive from a settings backup.
func Restored(name string, data []byte) (Drive, error) {
	var d Drive
	if err := yaml.Unmarshal(data, &d); err != nil {
		return d, err
	}
	d.Name = name
	return d, check(&d)
}

// NeedsPassword: the saved password is missing (or is for another server).
func NeedsPassword(dir string, d Drive) bool {
	return d.User != "" && New(dir, false).password(d) == ""
}

// Save creates a drive, or changes the one named old, and attaches it.
func (m *Manager) Save(ctx context.Context, old string, d Drive) error {
	if !m.Writable {
		return refuse("설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다")
	}
	if old != "" {
		if _, err := m.load(old); errors.Is(err, ErrNotFound) {
			return err
		}
		d.Name = old // its folder: apps know it by that name
	}
	if err := check(&d); err != nil {
		return err
	}
	if old == "" {
		if _, err := os.Stat(m.file(d.Name, ".yaml")); err == nil {
			return refuse("외부 드라이브 %s 가 이미 있습니다", d.Name)
		}
		if m.ShareNames != nil && slices.ContainsFunc(m.ShareNames(), func(n string) bool { return strings.EqualFold(n, d.Name) }) {
			return refuse("같은 이름의 공유 폴더가 있습니다. 다른 이름을 쓰세요")
		}
	}
	pw := d.Password
	if pw == "" {
		pw = m.password(d)
	}
	if d.User != "" && pw == "" {
		return refuse("비밀번호를 넣으세요")
	}
	if control(pw) {
		return refuse("비밀번호를 다시 확인하세요")
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	sb, err := yaml.Marshal(secret{Server: server(d.URL), Password: pw})
	if err != nil {
		return err
	}
	b, err := yaml.Marshal(d)
	if err != nil {
		return err
	}
	if err := errors.Join(write(m.file(d.Name, ".secret"), sb), write(m.file(d.Name, ".yaml"), b)); err != nil {
		return err
	}
	m.changed(ctx, d.Name)
	return nil
}

// Switch attaches or detaches a drive without forgetting it.
func (m *Manager) Switch(ctx context.Context, name string, off bool) error {
	d, err := m.load(name)
	if err != nil {
		return err
	}
	if !m.Writable {
		return refuse("설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다")
	}
	d.Off = off
	b, err := yaml.Marshal(d)
	if err != nil {
		return err
	}
	if err := write(m.file(name, ".yaml"), b); err != nil {
		return err
	}
	m.changed(ctx, name)
	return nil
}

// Delete forgets a drive. Nothing on the drive itself is touched.
func (m *Manager) Delete(ctx context.Context, name string) error {
	if _, err := m.load(name); errors.Is(err, ErrNotFound) {
		return err
	}
	if !m.Writable {
		return refuse("설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다")
	}
	if err := os.Remove(m.file(name, ".yaml")); err != nil {
		return err
	}
	_ = os.Remove(m.file(name, ".secret"))
	m.changed(ctx, name)
	if c := m.CacheDir(); c != "" {
		_ = os.RemoveAll(filepath.Join(c, name))
	}
	return nil
}

// changed brings one drive in line with its settings. The server may be slow:
// it is asked in the background.
func (m *Manager) changed(ctx context.Context, name string) {
	ctx = context.WithoutCancel(ctx)
	m.mu.Lock()
	delete(m.seen, name)
	up := m.up
	m.mu.Unlock()
	m.op.Lock()
	m.detach(ctx, name)
	m.op.Unlock()
	if m.OnChange != nil {
		m.OnChange()
	}
	if up {
		go m.refresh(ctx, name)
	}
}

// Start attaches the drives (the array is up: the cache is on its SSD).
func (m *Manager) Start(ctx context.Context) {
	// Before the first drive and the apps, which take this folder along.
	if r, err := m.Run(ctx, "systemctl", "start", "mnt-drives.mount"); err != nil || r.ExitCode != 0 {
		slog.Error("cloud drives: folder", "err", err, "output", string(r.Output))
	}
	m.mu.Lock()
	m.up = true
	m.mu.Unlock()
	go m.Refresh(ctx) // the servers may be slow
}

// Stop detaches them, before the SSD pool goes.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	m.up = false
	m.seen = map[string]string{}
	m.mu.Unlock()
	m.op.Lock()
	defer m.op.Unlock()
	for _, d := range m.all() {
		m.detach(ctx, d.Name)
	}
}

// Watch looks after the drives until ctx ends: all of them every five
// minutes, one that is down every minute.
func (m *Manager) Watch(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n%5 == 0 {
				m.Refresh(ctx)
				continue
			}
			for _, d := range m.List() {
				if d.State == StateDown || d.State == StateWaiting {
					m.refresh(ctx, d.Name)
				}
			}
		}
	}
}

// Refresh attaches what should be attached and asks every server whether it
// answers.
func (m *Manager) Refresh(ctx context.Context) {
	var wg sync.WaitGroup
	for _, d := range m.all() {
		wg.Go(func() { m.refresh(ctx, d.Name) })
	}
	wg.Wait()
}

func (m *Manager) refresh(ctx context.Context, name string) {
	problem := ""
	m.op.Lock()
	d, err := m.load(name)
	m.mu.Lock()
	up := m.up
	m.mu.Unlock()
	if err != nil || d.Off || !up {
		m.op.Unlock()
		return
	}
	err = m.attach(ctx, d)
	m.op.Unlock()
	if err == nil {
		_, err = m.look(ctx, m.conf(name), d)
	}
	if err != nil {
		problem = err.Error()
	}
	now, lerr := m.load(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if lerr == nil && m.up && now.URL == d.URL && now.Path == d.Path && now.User == d.User && !now.Off { // else this answer is an old one
		if old, asked := m.seen[name]; !asked || old != problem {
			slog.Info("cloud drive", "name", name, "problem", problem)
		}
		m.seen[name] = problem
	}
}

// settings writes rclone's settings for d into RAM; rclone wants the
// password in its own encoding.
func (m *Manager) settings(ctx context.Context, file string, d Drive, pw string) error {
	if err := os.MkdirAll(m.RunDir, 0o700); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[d]\ntype = webdav\nvendor = other\nurl = %s\n", d.URL)
	if d.User != "" {
		r, err := m.RunInput(ctx, []byte(pw), "rclone", "obscure", "-")
		if err != nil || r.ExitCode != 0 {
			return errors.Join(errors.New("rclone obscure"), err)
		}
		fmt.Fprintf(&b, "user = %s\npass = %s\n", d.User, strings.TrimSpace(string(r.Output)))
	}
	return write(file, []byte(b.String()))
}

// attach starts the mount unless it runs already. The caller holds op.
func (m *Manager) attach(ctx context.Context, d Drive) error {
	dir := folder(d.Name)
	if m.Mounted(dir) {
		if r, err := m.Run(ctx, "systemctl", "is-active", unit(d.Name)); err == nil && r.ExitCode == 0 {
			return nil // also after a restart of openraidd
		}
	}
	m.detach(ctx, d.Name) // what is left of one that died
	pw := m.password(d)
	if d.User != "" && pw == "" {
		return refuse("비밀번호가 없습니다. 편집에서 다시 넣으세요")
	}
	if err := m.settings(ctx, m.conf(d.Name), d, pw); err != nil {
		return err
	}
	args := []string{"--quiet", "--collect", "--unit=" + unit(d.Name), "--service-type=notify", "--expand-environment=no",
		"--description=OpenRAID cloud drive " + d.Name,
		"-p", "Restart=on-failure", "-p", "RestartSec=30", "-p", "StartLimitIntervalSec=0", "-p", "TimeoutStartSec=45", "-p", "TimeoutStopSec=15",
		// It reads what a stranger's server sends: no more rights than a mount needs.
		"-p", "CapabilityBoundingSet=CAP_SYS_ADMIN", "-p", "NoNewPrivileges=yes", "-p", "MemoryMax=1G",
		// If it dies, the folder goes until it is back: never an empty one.
		"-p", "ExecStartPre=/usr/bin/mkdir -p " + dir,
		"-p", "ExecStopPost=-/usr/bin/fusermount3 -uz " + dir, "-p", "ExecStopPost=-/usr/bin/rmdir " + dir,
		"/usr/bin/rclone", "mount", "--config", m.conf(d.Name),
		"--read-only", "--allow-other", "--uid", "65534", "--gid", "100", "--umask", "022",
		"--dir-cache-time", "5m", "--poll-interval", "0", "--buffer-size", "8M",
		"--vfs-read-chunk-size", "16M", "--vfs-read-chunk-size-limit", "128M",
		// A server that takes the call and says nothing: a program waits 80 s
		// at most (measured), then gets an error.
		"--contimeout", "15s", "--timeout", "20s", "--low-level-retries", "2"}
	if c := m.CacheDir(); c != "" {
		args = append(args, "--cache-dir", filepath.Join(c, d.Name), "--vfs-cache-mode", "full", "--vfs-cache-max-size", "10G", "--vfs-cache-max-age", "24h")
	}
	r, err := m.Run(ctx, "systemd-run", append(args, "--", "d:"+d.Path, dir)...)
	if err == nil && r.ExitCode != 0 {
		err = errors.New(strings.TrimSpace(string(r.Output)))
	}
	if err != nil {
		slog.Error("attach cloud drive", "name", d.Name, "err", err)
		m.detach(ctx, d.Name)
		return errors.New("폴더로 연결하지 못했습니다. 잠시 뒤 다시 시도합니다")
	}
	return nil
}

// detach ends the mount and removes its folder. The caller holds op.
func (m *Manager) detach(ctx context.Context, name string) {
	_, _ = m.Run(ctx, "systemctl", "stop", unit(name))
	dir := folder(name)
	if m.Mounted(dir) {
		_, _ = m.Run(ctx, "umount", "-l", dir)
	}
	if !m.Mounted(dir) {
		_ = os.Remove(dir) // only when empty
	}
	_ = os.Remove(m.conf(name))
}

// look lists the top folder, asking the server itself.
func (m *Manager) look(ctx context.Context, conf string, d Drive) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	r, err := m.Run(ctx, "rclone", "lsf", "--config", conf, "--max-depth", "1", "--retries", "1", "--low-level-retries", "1",
		"--contimeout", "10s", "--timeout", "20s", "--", "d:"+d.Path)
	if err != nil {
		return nil, errors.New("서버가 대답하지 않습니다")
	}
	out := strings.TrimSpace(string(r.Output))
	if r.ExitCode != 0 {
		return nil, errors.New(reason(out))
	}
	if out == "" {
		return []string{}, nil
	}
	return strings.Split(out, "\n"), nil
}

// reason says what rclone's error means.
func reason(out string) string {
	has := func(l ...string) bool {
		return slices.ContainsFunc(l, func(s string) bool { return strings.Contains(out, s) })
	}
	switch {
	case has("401 ", "Unauthorized"):
		return "아이디 또는 비밀번호가 틀렸습니다"
	case has("403 ", "Forbidden"):
		return "서버가 접근을 막았습니다. 계정에 WebDAV 사용 권한이 있는지 확인하세요"
	case has("429 ", "Too Many Requests"):
		return "서버가 요청이 너무 많다고 합니다. 잠시 뒤 다시 시도합니다"
	case has("directory not found", "404 "):
		return "그 주소나 폴더가 없습니다"
	case has("405 ", "Method Not Allowed"):
		return "WebDAV 주소가 아닙니다"
	case has("x509", "certificate"):
		return "서버의 인증서를 믿을 수 없습니다"
	case has("no such host", "server misbehaving"):
		return "그 주소를 찾을 수 없습니다"
	case has("connection refused", "timeout", "deadline exceeded", "no route to host", "network is unreachable", "connection reset"):
		return "서버에 연결할 수 없습니다"
	}
	l := strings.Split(out, "\n")
	return "서버의 대답을 읽지 못했습니다: " + l[len(l)-1]
}

// Found is what the "연결 확인" button shows.
type Found struct {
	Names []string `json:"names"` // the first few, so the user sees it is the right place
	Count int      `json:"count"`
}

// Test asks the server with settings that are not saved yet. An empty
// password uses the saved one of drive old, if that is for the same server.
func (m *Manager) Test(ctx context.Context, old string, d Drive) (Found, error) {
	d.Name = "test"
	if err := check(&d); err != nil {
		return Found{}, err
	}
	pw := d.Password
	if pw == "" && nameRE.MatchString(old) {
		pw = m.password(Drive{Name: old, URL: d.URL})
	}
	if d.User != "" && pw == "" {
		return Found{}, refuse("비밀번호를 넣으세요")
	}
	if control(pw) {
		return Found{}, refuse("비밀번호를 다시 확인하세요")
	}
	f := filepath.Join(m.RunDir, fmt.Sprintf(".test-%d.conf", time.Now().UnixNano()))
	defer os.Remove(f)
	if err := m.settings(ctx, f, d, pw); err != nil {
		return Found{}, err
	}
	l, err := m.look(ctx, f, d)
	if err != nil {
		return Found{}, refuse("%s", err)
	}
	return Found{Names: l[:min(len(l), 8)], Count: len(l)}, nil
}

func write(file string, b []byte) error {
	t := file + ".tmp"
	if err := os.WriteFile(t, b, 0o600); err != nil {
		return err
	}
	return os.Rename(t, file)
}

// mounted reads the mount table: stat would block on a dead mount.
func mounted(dir string) bool {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	return slices.ContainsFunc(strings.Split(string(b), "\n"), func(l string) bool {
		f := strings.Fields(l)
		return len(f) > 4 && f[4] == dir
	})
}

// Package replica copies pool folders to another NAS on a schedule — the
// second copy that parity does not give (docs/ko/design-backup-jobs.md):
// like Synology's Hyper Backup / USB Copy, for one folder at a time.
//
// A job copies <pool>/<source> into a shared folder of another computer
// (SMB), mounted only while it runs — or, with Direction "pull", the other
// way: the other NAS's folder (mounted read-only) into <pool>/<source>,
// OpenRAID being the backup. Two ways:
//
//   - mirror: the target becomes the same as the source (deletions too)
//   - versions: the same, but every file that is changed or deleted on the
//     target is first moved to #versions/<time>/ and kept KeepDays — a
//     mistaken delete or a ransomware run can be undone from there
//
// Jobs live on the boot USB, config/backup-jobs/<name>.yaml, the password
// next to it in <name>.secret (never sent back by the API). The last result
// is kept there too, so it survives a restart.
package replica

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

// Directions.
const (
	Push = "push" // this NAS → the other
	Pull = "pull" // the other NAS → this one
)

// Marker marks a pool folder as a pull job's copy: a pull only replaces
// the contents of an empty folder or one with its marker, never a folder
// with other files (a wrong choice would delete them).
const Marker = ".openraid-backup"

// Modes.
const (
	Mirror   = "mirror"
	Versions = "versions"
)

// VersionsDir holds the old versions on the target, next to the copy.
const VersionsDir = "#versions"

// DefaultKeepDays is how long old versions stay.
const DefaultKeepDays = 30

const stamp = "2006-01-02_150405"

// Job is a backup job as saved and as the API shows it.
type Job struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description"`
	// Direction: Push (default) or Pull.
	Direction string `yaml:"direction,omitempty" json:"direction"`
	// Source is the folder in the pool, e.g. data/사진: what a push sends,
	// where a pull puts the copy.
	Source string `yaml:"source" json:"source"`
	// The target: \\Host\Share\Path (Path "" = the share itself).
	Host  string `yaml:"host" json:"host"`
	Share string `yaml:"share" json:"share"`
	Path  string `yaml:"path,omitempty" json:"path"`
	User  string `yaml:"user,omitempty" json:"user"`
	// Password is accepted on save only ("" keeps the saved one).
	Password string `yaml:"-" json:"password,omitempty"`
	Mode     string `yaml:"mode" json:"mode"`
	KeepDays int    `yaml:"keep_days,omitempty" json:"keepDays"`
	// Schedule: a cron expression, or "off" (by hand only).
	Schedule string `yaml:"schedule" json:"schedule"`
	// Paused: came back from a settings backup. It does not run by itself
	// until it is saved again: the folders may not be filled yet, and a
	// mirror would empty the good copy.
	Paused bool `yaml:"paused,omitempty" json:"paused,omitempty"`

	// Status (not saved here).
	HasPassword bool    `yaml:"-" json:"hasPassword"`
	Running     bool    `yaml:"-" json:"running"`
	Progress    string  `yaml:"-" json:"progress,omitempty"`
	Last        *Result `yaml:"-" json:"last,omitempty"`
}

// Result is the outcome of the last run.
type Result struct {
	Start string `json:"start"` // RFC 3339
	End   string `json:"end"`
	OK    bool   `json:"ok"`
	// Error says what went wrong ("" when OK). Partial: some files could
	// not be copied (OK is false, the rest was copied).
	Error   string `json:"error,omitempty"`
	Partial bool   `json:"partial,omitempty"`
	By      string `json:"by"`
	// Files copied and bytes sent this run; versions removed by age.
	Files  int    `json:"files"`
	Bytes  uint64 `json:"bytes"`
	Pruned int    `json:"pruned,omitempty"`
}

// RefusedError is a request that cannot be done, in words for the user.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(format string, a ...any) error { return &RefusedError{Reason: fmt.Sprintf(format, a...)} }

// ErrNotFound: no job with that name.
var ErrNotFound = errors.New("not found")

var (
	nameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	hostRE  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252}[A-Za-z0-9])?$`)
	shareRE = regexp.MustCompile(`^[^/\\:*?"<>|\x00-\x1f]{1,80}$`)
	// A path inside the pool or the target share: no "..", no leading /.
	partRE = regexp.MustCompile(`^[^/\\:*?"<>|\x00-\x1f]{1,255}$`)
)

// Housekeeping not worth a second copy.
var excludes = []string{"#recycle", "@eaDir", "#snapshot", ".DS_Store", "Thumbs.db", ".rsync-partial", "/" + Marker}

type running struct {
	cancel   context.CancelFunc
	done     chan struct{}
	progress string
}

// Manager keeps the jobs and runs them.
type Manager struct {
	Dir       string // /boot/config/backup-jobs
	Writable  bool
	Pool      string // /mnt/user
	MountRoot string // /mnt/backup-target: targets are mounted here while a job runs
	CredDir   string // /run/openraid/backup-jobs: cifs credentials while mounted
	LogDir    string // /run/openraid/backup-jobs: the last run's log
	PoolUp    func() bool
	Run       sysexec.Runner
	Stream    func(ctx context.Context, onLine func(string), name string, args ...string) (sysexec.Result, error)
	Now       func() time.Time
	// Notify tells about a failed run; nil: nobody.
	Notify func(title, message string)
	// Chown makes a folder a pull creates owned like shared files; nil: no.
	Chown func(path string) error
	// OnChange is called after a job's schedule may have changed.
	OnChange func()

	mu   sync.Mutex
	runs map[string]*running
}

// New returns a manager for the jobs in dir.
func New(dir string, writable bool, pool string) *Manager {
	return &Manager{Dir: dir, Writable: writable, Pool: pool, MountRoot: "/mnt/backup-target",
		CredDir: "/run/openraid/backup-jobs", LogDir: "/run/openraid/backup-jobs",
		PoolUp: func() bool { return true }, Run: sysexec.Run, Stream: sysexec.Stream, Now: time.Now,
		runs: map[string]*running{}}
}

func (m *Manager) file(name, ext string) string { return filepath.Join(m.Dir, name+ext) }

func (m *Manager) load(name string) (Job, error) {
	if !nameRE.MatchString(name) {
		return Job{}, ErrNotFound
	}
	b, err := os.ReadFile(m.file(name, ".yaml"))
	if err != nil {
		return Job{}, ErrNotFound
	}
	var j Job
	if err := yaml.Unmarshal(b, &j); err != nil {
		return Job{}, fmt.Errorf("%s: %w", name, err)
	}
	j.Name = name
	if j.KeepDays <= 0 {
		j.KeepDays = DefaultKeepDays
	}
	if j.Direction == "" {
		j.Direction = Push
	}
	return j, nil
}

func (m *Manager) password(name string) string {
	b, _ := os.ReadFile(m.file(name, ".secret"))
	return strings.TrimRight(string(b), "\n")
}

// Names lists the jobs.
func (m *Manager) Names() []string {
	es, _ := os.ReadDir(m.Dir)
	var out []string
	for _, e := range es {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && nameRE.MatchString(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (m *Manager) status(j Job) Job {
	j.Password = ""
	j.HasPassword = m.password(j.Name) != ""
	if b, err := os.ReadFile(m.file(j.Name, ".last")); err == nil {
		var r Result
		if yaml.Unmarshal(b, &r) == nil {
			j.Last = &r
		}
	}
	m.mu.Lock()
	if r := m.runs[j.Name]; r != nil {
		select {
		case <-r.done:
		default:
			j.Running, j.Progress = true, r.progress
		}
	}
	m.mu.Unlock()
	return j
}

// List returns every job with its status.
func (m *Manager) List() []Job {
	out := []Job{}
	for _, n := range m.Names() {
		if j, err := m.load(n); err == nil {
			out = append(out, m.status(j))
		}
	}
	return out
}

// Get returns one job.
func (m *Manager) Get(name string) (Job, error) {
	j, err := m.load(name)
	if err != nil {
		return j, err
	}
	return m.status(j), nil
}

// ValidSchedule accepts "off" and five-field cron expressions.
func ValidSchedule(s string) error {
	if s == "off" {
		return nil
	}
	if _, err := cron.ParseStandard(s); err != nil || len(strings.Fields(s)) != 5 {
		return refuse("일정 %q 를 알 수 없습니다", s)
	}
	return nil
}

func cleanPath(p string) (string, bool) {
	p = strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" {
		return "", true
	}
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." || !partRE.MatchString(part) {
			return "", false
		}
	}
	return p, true
}

// Restored checks a job from a settings backup and pauses it.
func Restored(name string, data []byte) (Job, []byte, error) {
	var j Job
	if err := yaml.Unmarshal(data, &j); err != nil {
		return j, nil, err
	}
	j.Name = name
	if err := check(&j); err != nil {
		return j, nil, err
	}
	j.Paused = j.Schedule != "off"
	out, err := yaml.Marshal(j)
	return j, out, err
}

func check(j *Job) error {
	var ok bool
	switch {
	case !nameRE.MatchString(j.Name):
		return refuse("이름은 영문 소문자·숫자·-·_ 로 63자까지입니다")
	case !hostRE.MatchString(j.Host):
		return refuse("대상 NAS 의 주소를 다시 확인하세요 (예: 192.168.0.10)")
	case !shareRE.MatchString(j.Share):
		return refuse("대상 공유 폴더 이름을 다시 확인하세요")
	case j.Mode != Mirror && j.Mode != Versions:
		return refuse("방식을 고르세요")
	case j.Direction != "" && j.Direction != Push && j.Direction != Pull:
		return refuse("방향을 고르세요")
	case j.KeepDays < 0 || j.KeepDays > 3650:
		return refuse("보관 기간은 1~3650일입니다")
	case strings.ContainsAny(j.User, "\n\r"):
		return refuse("아이디를 다시 확인하세요")
	}
	if j.Source, ok = cleanPath(j.Source); !ok || j.Source == "" {
		return refuse("백업할 폴더를 다시 확인하세요 (예: data/사진)")
	}
	if j.Path, ok = cleanPath(j.Path); !ok {
		return refuse("대상 안의 폴더 이름을 다시 확인하세요")
	}
	if j.Direction == "" {
		j.Direction = Push
	}
	if j.Schedule == "" {
		j.Schedule = "off"
	}
	return ValidSchedule(j.Schedule)
}

// Save creates (old "") or changes a job; renaming moves its files.
func (m *Manager) Save(old string, j Job) error {
	if !m.Writable {
		return refuse("설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다")
	}
	if err := check(&j); err != nil {
		return err
	}
	j.Paused = false
	if j.Mode == Mirror {
		j.KeepDays = 0
	} else if j.KeepDays == 0 {
		j.KeepDays = DefaultKeepDays
	}
	if old == "" || old != j.Name {
		if _, err := m.load(j.Name); err == nil {
			return refuse("백업 작업 %s 가 이미 있습니다", j.Name)
		}
	}
	if old != "" {
		if _, err := m.load(old); err != nil {
			return ErrNotFound
		}
		if m.running(old) {
			return refuse("실행 중에는 바꿀 수 없습니다")
		}
	}
	pw := j.Password
	if pw == "" && old != "" {
		pw = m.password(old)
	}
	if strings.ContainsAny(pw, "\n\r") {
		return refuse("비밀번호에 줄바꿈은 쓸 수 없습니다")
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	b, err := yaml.Marshal(j)
	if err != nil {
		return err
	}
	if err := writeSynced(m.file(j.Name, ".yaml"), b, 0o600); err != nil {
		return err
	}
	if pw != "" {
		if err := writeSynced(m.file(j.Name, ".secret"), []byte(pw+"\n"), 0o600); err != nil {
			return err
		}
	} else {
		_ = os.Remove(m.file(j.Name, ".secret"))
	}
	if old != "" && old != j.Name {
		_ = os.Rename(m.file(old, ".last"), m.file(j.Name, ".last"))
		_ = os.Remove(m.file(old, ".yaml"))
		_ = os.Remove(m.file(old, ".secret"))
	}
	m.changed()
	return nil
}

// Delete removes a job (not what it copied).
func (m *Manager) Delete(name string) error {
	if _, err := m.load(name); err != nil {
		return err
	}
	if m.running(name) {
		return refuse("실행 중에는 지울 수 없습니다 — 먼저 중지하세요")
	}
	for _, ext := range []string{".yaml", ".secret", ".last"} {
		_ = os.Remove(m.file(name, ext))
	}
	m.changed()
	return nil
}

func (m *Manager) changed() {
	if m.OnChange != nil {
		m.OnChange()
	}
}

// Scheduled maps job names to their cron expressions.
func (m *Manager) Scheduled() map[string]string {
	out := map[string]string{}
	for _, n := range m.Names() {
		if j, err := m.load(n); err == nil && !j.Paused && j.Schedule != "off" && ValidSchedule(j.Schedule) == nil {
			out[n] = j.Schedule
		}
	}
	return out
}

func (m *Manager) running(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[name]
	if r == nil {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// Start runs a job in the background; by says what started it.
func (m *Manager) Start(name, by string) error {
	j, err := m.load(name)
	if err != nil {
		return err
	}
	if !m.PoolUp() {
		return refuse("어레이가 멈춰 있어 백업할 수 없습니다")
	}
	m.mu.Lock()
	if r := m.runs[name]; r != nil {
		select {
		case <-r.done:
		default:
			m.mu.Unlock()
			return refuse("이미 실행 중입니다")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan struct{}), progress: "시작하는 중"}
	m.runs[name] = r
	m.mu.Unlock()
	go func() {
		defer close(r.done)
		defer cancel()
		res := m.run(ctx, j, by, func(s string) {
			m.mu.Lock()
			r.progress = s
			m.mu.Unlock()
		})
		if b, err := yaml.Marshal(res); err == nil && m.Writable {
			_ = writeSynced(m.file(name, ".last"), b, 0o600)
		}
		if !res.OK && ctx.Err() == nil && m.Notify != nil {
			arrow := fmt.Sprintf(`%s → \\%s\%s`, j.Source, j.Host, j.Share)
			if j.Direction == Pull {
				arrow = fmt.Sprintf(`\\%s\%s → %s`, j.Host, j.Share, j.Source)
			}
			m.Notify("백업 실패: "+name, arrow+": "+res.Error)
		}
	}()
	return nil
}

// Stop ends a running job (the copy so far stays; the next run goes on).
func (m *Manager) Stop(name string) error {
	m.mu.Lock()
	r := m.runs[name]
	m.mu.Unlock()
	if r == nil {
		return refuse("실행 중이 아닙니다")
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(3 * time.Minute):
		return refuse("멈추는 데 시간이 걸리고 있습니다")
	}
	return nil
}

// StopAll ends every running job — before the array stops.
func (m *Manager) StopAll() {
	m.mu.Lock()
	var all []*running
	for _, r := range m.runs {
		all = append(all, r)
	}
	m.mu.Unlock()
	for _, r := range all {
		r.cancel()
		select {
		case <-r.done:
		case <-time.After(3 * time.Minute):
			slog.Warn("backup job did not stop in time")
		}
	}
}

// Log is the last run's log (since openraidd started).
func (m *Manager) Log(name string) (string, error) {
	if _, err := m.load(name); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(m.LogDir, name+".log"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// run does one copy and returns its result.
func (m *Manager) run(ctx context.Context, j Job, by string, progress func(string)) Result {
	res := Result{Start: m.Now().Format(time.RFC3339), By: by}
	_ = os.MkdirAll(m.LogDir, 0o755)
	logf, _ := os.Create(filepath.Join(m.LogDir, j.Name+".log"))
	say := func(format string, a ...any) {
		line := fmt.Sprintf(format, a...)
		if logf != nil {
			fmt.Fprintf(logf, "%s %s\n", m.Now().Format("15:04:05"), line)
		}
	}
	fail := func(err error) Result {
		res.End, res.Error = m.Now().Format(time.RFC3339), err.Error()
		if ctx.Err() != nil {
			res.Error = "사용자가 중지했습니다 (다음 실행 때 이어서 복사합니다)"
		}
		say("실패: %s", res.Error)
		slog.Warn("backup job failed", "job", j.Name, "err", res.Error)
		if logf != nil {
			logf.Close()
		}
		return res
	}
	slog.Info("backup job started", "job", j.Name, "by", by)
	local := filepath.Join(m.Pool, j.Source)
	if j.Direction == Push {
		if fi, err := os.Stat(local); err != nil || !fi.IsDir() {
			return fail(fmt.Errorf("백업할 폴더 %s 가 없습니다", local))
		}
	} else if err := m.pullTarget(local, j.Name); err != nil {
		return fail(err)
	}
	say("다른 NAS \\\\%s\\%s 에 연결", j.Host, j.Share)
	progress("다른 NAS 에 연결하는 중")
	mnt, unmount, err := m.mount(ctx, j, m.password(j.Name))
	if err != nil {
		return fail(err)
	}
	defer unmount()
	remote := mnt
	if j.Path != "" {
		remote = filepath.Join(mnt, j.Path)
	}
	src, dst := local, remote
	if j.Direction == Pull {
		src, dst = remote, local
		if fi, err := os.Stat(remote); err != nil || !fi.IsDir() {
			return fail(fmt.Errorf("다른 NAS 에 그 폴더(%s)가 없습니다", j.Path))
		}
	} else if err := os.MkdirAll(dst, 0o755); err != nil {
		return fail(fmt.Errorf("대상에 폴더를 만들 수 없습니다 (쓰기 권한을 확인하세요): %w", err))
	}
	// A source that looks empty while the copy has files is more likely a
	// mount or disk problem than a wish to delete everything: stop.
	if isEmpty(src) && !isEmpty(dst) {
		return fail(fmt.Errorf("복사할 쪽(%s)이 비어 있습니다 — 복사본이 모두 지워지는 것을 막으려고 멈췄습니다", src))
	}
	now := m.Now()
	args := []string{"-rlt", "--modify-window=2", "--delete", "--info=progress2,stats2", "--no-inc-recursive",
		"--partial-dir=.rsync-partial", "--exclude=/" + VersionsDir}
	for _, x := range excludes {
		args = append(args, "--exclude="+x)
	}
	if j.Mode == Versions {
		args = append(args, "--backup", "--backup-dir="+filepath.Join(dst, VersionsDir, now.Format(stamp)))
	}
	if j.Direction == Pull { // files in the pool are owned like every shared file
		args = append(args, "--perms", "--chown=nobody:users", "--chmod=D775,F664") // --chmod needs --perms, or the umask wins
	}
	args = append(args, src+"/", dst+"/")
	say("rsync %s", strings.Join(args, " "))
	progress("파일 목록을 만드는 중")
	var last string
	out, err := m.Stream(ctx, func(line string) {
		if p, ok := parseProgress(line); ok {
			progress(p)
			return
		}
		if t := strings.TrimSpace(line); t != "" {
			last = t
			say("%s", t)
			if n, ok := statNumber(t, "Number of regular files transferred:"); ok {
				res.Files = int(n)
			}
			if n, ok := statNumber(t, "Total transferred file size:"); ok {
				res.Bytes = n
			}
		}
	}, "rsync", args...)
	if err != nil {
		return fail(err)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	switch out.ExitCode {
	case 0, 24: // 24: files vanished while copying — they were deleted, fine
	case 23:
		res.Partial = true
	default:
		return fail(fmt.Errorf("복사 실패 (rsync %d): %s — 다시 실행하면 이어서 복사합니다", out.ExitCode, last))
	}
	if j.Mode == Versions {
		progress("오래된 버전을 지우는 중")
		res.Pruned = m.prune(filepath.Join(dst, VersionsDir), now.AddDate(0, 0, -j.KeepDays), say)
	}
	res.End = m.Now().Format(time.RFC3339)
	if res.Partial {
		res.Error = "일부 파일을 복사하지 못했습니다 — 기록을 보세요"
		say("일부 실패")
	} else {
		res.OK = true
		say("완료: 파일 %d개, %d 바이트", res.Files, res.Bytes)
	}
	slog.Info("backup job ended", "job", j.Name, "ok", res.OK, "files", res.Files)
	if logf != nil {
		logf.Close()
	}
	return res
}

// pullTarget makes sure a pull may fill folder local: it is new (made now,
// owned like shared files), empty, or already this job's copy.
func (m *Manager) pullTarget(local, job string) error {
	marker := filepath.Join(local, Marker)
	if b, err := os.ReadFile(marker); err == nil {
		if strings.TrimSpace(string(b)) != job {
			return fmt.Errorf("%s 는 다른 백업 작업(%s)의 폴더입니다", local, strings.TrimSpace(string(b)))
		}
		return nil
	}
	if fi, err := os.Stat(local); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s 는 폴더가 아닙니다", local)
		}
		if !isEmpty(local) {
			return fmt.Errorf("받을 폴더 %s 에 이미 다른 파일이 있습니다 — 덮어쓰거나 지우지 않도록 멈췄습니다. 비어 있는 새 폴더를 지정하세요", local)
		}
	} else {
		// mkdir -p, each new folder owned like shared files
		var made []string
		for p := local; p != m.Pool && p != "/" && p != "."; p = filepath.Dir(p) {
			if _, err := os.Stat(p); err == nil {
				break
			}
			made = append([]string{p}, made...)
		}
		for _, p := range made {
			if err := os.Mkdir(p, 0o775); err != nil {
				return fmt.Errorf("받을 폴더를 만들 수 없습니다: %w", err)
			}
			_ = os.Chmod(p, 0o775)
			if m.Chown != nil {
				if err := m.Chown(p); err != nil {
					return err
				}
			}
		}
	}
	if err := os.WriteFile(marker, []byte(job+"\n"), 0o664); err != nil {
		return err
	}
	if m.Chown != nil {
		return m.Chown(marker)
	}
	return nil
}

// isEmpty: a folder with nothing in it but OpenRAID's own bookkeeping.
func isEmpty(dir string) bool {
	es, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, e := range es {
		if n := e.Name(); n != Marker && n != VersionsDir && n != ".rsync-partial" {
			return false
		}
	}
	return true
}

// prune removes version folders older than before.
func (m *Manager) prune(dir string, before time.Time, say func(string, ...any)) int {
	es, _ := os.ReadDir(dir)
	n := 0
	for _, e := range es {
		t, err := time.ParseInLocation(stamp, e.Name(), time.Local)
		if err != nil || !e.IsDir() || !t.Before(before) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			say("오래된 버전 %s 를 지우지 못함: %v", e.Name(), err)
			continue
		}
		say("오래된 버전 %s 삭제", e.Name())
		n++
	}
	return n
}

var progressRE = regexp.MustCompile(`^\s*([\d,]+)\s+(\d+)%\s+(\S+)\s+(\S+)`)

// parseProgress turns rsync's progress2 line into words for the screen.
func parseProgress(line string) (string, bool) {
	m := progressRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	n, _ := strconv.ParseUint(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	return fmt.Sprintf("%s%% · %s 복사 · %s", m[2], gb(n), m[3]), true
}

func statNumber(line, prefix string) (uint64, bool) {
	v, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return 0, false
	}
	f := strings.Fields(strings.ReplaceAll(v, ",", ""))
	if len(f) == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[0], 10, 64)
	return n, err == nil
}

func gb(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", n>>10)
}

func writeSynced(p string, data []byte, mode os.FileMode) error {
	tmp := p + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	// The boot USB is FAT32: without this the rename can reach the disk
	// before the data, and a power cut leaves an empty file.
	config.SyncFS(p)
	return nil
}

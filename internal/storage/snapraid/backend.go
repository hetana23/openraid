package snapraid

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/shr"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
	"github.com/openraid/openraid/internal/storage/discovery"
	"github.com/openraid/openraid/internal/storage/diskprep"
	"github.com/openraid/openraid/internal/sysexec"
)

// Lister is satisfied by *discovery.Discoverer.
type Lister interface {
	List(ctx context.Context) ([]storage.Disk, error)
}

// Backend implements storage.Backend for SnapRAID + mergerfs.
//
// This is step 1 of the design (§11): it starts an array that is already
// partitioned and formatted — generating snapraid.conf and systemd mount
// units from openraid.yaml on every (RAM) boot — and reports its state.
// It never partitions, formats or syncs.
type Backend struct {
	layout Layout
	cfg    config.SnapRAIDConfig // with defaults applied
	raw    config.SnapRAIDConfig // as written in openraid.yaml (saved back without filled-in defaults)

	// Replaceable for tests.
	lister      Lister
	run         sysexec.Runner
	lineRun     sysexec.LineRunner
	jbod        func(ctx context.Context, run sysexec.Runner, name string, members []string) (string, func(), error)
	openMirror  func(ctx context.Context, run sysexec.Runner, disks []storage.Disk, slot string, full bool, report func(storage.Progress)) error
	join        func(ctx context.Context, run sysexec.Runner, slot string, source, target storage.Disk, report func(storage.Progress)) (bool, error)
	mirrorState func(slot string) (storage.MirrorStatus, []string)
	neededBytes func(d storage.Disk) uint64
	readable    func(ctx context.Context, run sysexec.Runner, dev, fsType, dir, name string, report func(storage.Progress)) (string, func(), error)
	byIDDir     string
	confPath    string
	unitDir     string
	mounts      func() (map[string]mountInfo, error)
	statfs      func(path string) (size, used uint64, err error)
	inodes      func(path string) (total, free uint64, err error)
	now         func() time.Time
	discTTL     time.Duration
	statusTTL   time.Duration
	root        string             // prefix for content-file paths (tests relocate /mnt)
	layoutOpt   *arrayconf.Options // nil: layout changes (add disk) disabled
	prep        diskprep.Preparer
	// chownShare gives a new shared folder to nobody:users (nil in tests).
	chownShare func(path string) error
	cacheErr   error // why the cache pool is not mounted

	mu        sync.Mutex
	disks     []storage.Disk // last discovery result
	discAt    time.Time
	startErr  error
	stopped   bool // stopped on purpose (not a failure to report)
	status    *Status
	changes   *Changes
	changesNA string // why changes is nil although status was read
	checkedAt time.Time
	refreshMu sync.Mutex // one snapraid status/diff run at a time

	// The pool's health (pool.go).
	opMu       sync.Mutex // held while the array starts, stops or is repaired
	cancelOp   context.CancelFunc
	poolBroken bool
	poolAnswer chan error // a look at the pool that has not ended yet
	statPool   func(path string) error
	poolWait   time.Duration

	rebuild []string // slots still to be rebuilt from parity (config rebuild:)

	// Hooks for services that use the pool (SMB shares): started after the
	// array is up, stopped before it is unmounted.
	AfterStart func(ctx context.Context)
	BeforeStop func(ctx context.Context) error
	// OnSettings runs after the settings page changed the behaviour
	// (the daemon reschedules sync/scrub).
	OnSettings func()
	setxattr   func(path, name, value string) error
}

type mountInfo struct {
	Source, FSType string
	ReadOnly       bool
}

// New returns a backend for a validated config.
func New(s config.SnapRAIDConfig) *Backend {
	return &Backend{
		layout:      NewLayout(s),
		cfg:         s.WithDefaults(),
		raw:         s,
		lister:      discovery.New(),
		run:         sysexec.Run,
		lineRun:     sysexec.Stream,
		jbod:        shr.JBOD,
		readable:    shr.Readable,
		openMirror:  shr.OpenMirror,
		join:        shr.Join,
		mirrorState: shr.MirrorState,
		neededBytes: shr.NeededBytes,
		byIDDir:     "/dev/disk/by-id",
		confPath:    ConfPath,
		unitDir:     UnitDir,
		mounts:      readMountinfo,
		statfs:      statfs,
		inodes:      inodes,
		now:         time.Now,
		statPool:    statPool,
		poolWait:    5 * time.Second,
		discTTL:     30 * time.Second,
		statusTTL:   24 * time.Hour,
		rebuild:     slices.Clone(s.Rebuild),
		setxattr:    func(p, n, v string) error { return unix.Setxattr(p, n, []byte(v), 0) },
	}
}

// Name implements storage.Backend.
func (b *Backend) Name() string { return "snapraid" }

// resolve maps a by-id name to its kernel device ("" if absent).
func (b *Backend) resolve(id string) string {
	dev, err := filepath.EvalSymlinks(filepath.Join(b.byIDDir, id))
	if err != nil {
		return ""
	}
	return dev
}

func (b *Backend) members() []Disk { return append(slices.Clone(b.layout.Parity), b.layout.Data...) }

// Start mounts the array: checks every configured disk, writes
// snapraid.conf and mount units, and starts them through systemd. Missing
// disks are skipped (the array comes up degraded); a configured disk that
// turns out to be the boot/system disk aborts the start.
func (b *Backend) Start(ctx context.Context) error {
	b.lockOp()
	defer b.opMu.Unlock()
	err := b.start(ctx)
	b.mu.Lock()
	b.startErr = err
	if err == nil {
		b.stopped = false
	}
	b.mu.Unlock()
	if err != nil {
		return err
	}
	if b.AfterStart != nil {
		b.AfterStart(ctx)
	}
	go func() {
		if err := b.Refresh(context.WithoutCancel(ctx)); err != nil {
			slog.Warn("snapraid status after start", "err", err)
		}
	}()
	return nil
}

func (b *Backend) start(ctx context.Context) error {
	b.clearImports(ctx)
	found, err := b.lister.List(ctx)
	if err != nil {
		return fmt.Errorf("discover disks: %w", err)
	}
	system := map[string]bool{}
	byDev := map[string]storage.Disk{}
	for _, d := range found {
		byDev[d.Device] = d
		if d.System {
			system[d.Device] = true
		}
	}

	var present []Disk
	for _, d := range b.members() {
		dev := b.resolve(d.ID)
		if d.SHR != nil {
			ok, err := b.openSHR(ctx, d, byDev)
			if err != nil {
				return fmt.Errorf("%s (%s): %w", d.Name, d.ID, err)
			}
			if ok {
				present = append(present, d)
			} else {
				slog.Warn("array disk missing", "slot", d.Name, "id", d.ID)
			}
			continue
		}
		switch {
		case dev == "":
			slog.Warn("array disk missing", "slot", d.Name, "id", d.ID)
		case system[dev]:
			return fmt.Errorf("refusing to start: %s (%s) is the boot/system disk", d.Name, d.ID)
		case b.resolve(d.ID+"-part1") == "":
			return fmt.Errorf("refusing to start: %s (%s) has no partition 1 — is it formatted?", d.Name, d.ID)
		default:
			present = append(present, d)
		}
	}

	var presentData []Disk
	for _, d := range present {
		// A data disk being rebuilt stays out of the pool: half-restored
		// files must not be served, nor new files put next to them.
		if strings.HasPrefix(d.Name, "disk") && !b.rebuilding(d.Name) {
			presentData = append(presentData, d)
		}
	}
	if len(presentData) == 0 {
		return errors.New("no data disk is present (or every one is waiting for a rebuild)")
	}

	var files []File
	if b.Protected() {
		files = append(files, b.layout.SnapRAIDConf())
	}
	for _, d := range present {
		files = append(files, DiskUnit(d))
	}
	files = append(files, b.layout.PoolUnit(presentData))
	mounts, _ := b.mounts()
	var remount []string // mounted units whose definition changed (e.g. pool got a new disk)
	for _, f := range files {
		p := f.Path
		if strings.HasPrefix(p, UnitDir) {
			p = filepath.Join(b.unitDir, strings.TrimPrefix(p, UnitDir))
		} else if p == ConfPath {
			p = b.confPath
		}
		old, readErr := os.ReadFile(p)
		existed := readErr == nil
		changed := !existed || string(old) != f.Content
		if err := writeFileAtomic(p, []byte(f.Content)); err != nil {
			return err
		}
		if strings.HasSuffix(p, ".mount") && existed && changed {
			if _, up := mounts[unitMountPoint(f.Content)]; up {
				remount = append(remount, filepath.Base(p))
			}
		}
	}

	if err := b.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	units := []string{}
	for _, d := range present {
		units = append(units, d.Unit())
	}
	units = append(units, MountUnitName(b.layout.Pool.Mount))
	if err := b.systemctl(ctx, append([]string{"start"}, units...)...); err != nil {
		return err
	}
	// "start" leaves an already mounted unit alone, so a pool that just got
	// a new disk would keep its old branches (seen in the VM). Remount those.
	if len(remount) > 0 {
		if err := b.systemctl(ctx, append([]string{"restart"}, remount...)...); err != nil {
			return fmt.Errorf("remount after layout change (is something using the pool?): %w", err)
		}
	}
	for _, d := range presentData {
		if d.SHR != nil {
			if err := shr.OpenFolders(d.Dir); err != nil {
				slog.Warn("shared folders on the Synology disk", "err", err)
			}
		}
	}
	b.applySpindown(ctx, found)
	err = b.startCache(ctx)
	b.mu.Lock()
	b.cacheErr = err
	b.mu.Unlock()
	if err != nil {
		slog.Warn("cache pool", "err", err)
	}
	// System data (job history, logs) lives on the array, not the boot USB
	// (design-os-image.md §4).
	if err := os.MkdirAll(b.SystemDir(), 0o755); err != nil {
		slog.Warn("create system directory", "dir", b.SystemDir(), "err", err)
	}
	slog.Info("array started", "disks", len(present), "of", len(b.members()), "pool", b.layout.Pool.Mount)
	return nil
}

// poolFullProblem reports when no mounted data disk has more free space
// than pool.min_free: mergerfs then refuses every new file with "No space
// left on device" even though space remains.
func (b *Backend) poolFullProblem(disks []storage.Disk, mounts map[string]mountInfo) string {
	limit := b.layout.Pool.MinFreeBytes()
	if limit == 0 {
		return ""
	}
	mountedData := 0
	for _, d := range disks {
		if d.Role != storage.RoleData {
			continue
		}
		if _, up := mounts["/mnt/"+d.Name]; !up || d.SizeBytes == 0 {
			continue
		}
		mountedData++
		if d.SizeBytes-d.UsedBytes > limit {
			return ""
		}
	}
	if mountedData == 0 {
		return ""
	}
	return fmt.Sprintf("풀에 새 파일을 쓸 수 없습니다 — 모든 데이터 디스크의 여유 공간이 min_free(%s)보다 적습니다. 디스크를 추가하거나 min_free 를 낮추세요", b.layout.Pool.MinFree)
}

// contentMinFree is the least free space next to a content file.
const contentMinFree = 512 << 20

// contentSpaceProblems warns when a disk holding a SnapRAID content file is
// nearly full: the next sync rewrites the file (a bit larger each time) and
// fails with "No space left on device" when it does not fit (seen in the
// VM). mergerfs min_free only guards writes through the pool, not direct
// writes to a disk or SnapRAID itself.
func (b *Backend) contentSpaceProblems(mounts map[string]mountInfo) []string {
	var out []string
	for _, c := range b.layout.Content {
		dir := path.Dir(c)
		if _, up := mounts[dir]; !up {
			continue
		}
		size, used, err := b.statfs(dir)
		if err != nil || size == 0 {
			continue
		}
		var content uint64
		if fi, err := os.Stat(b.contentPath(c)); err == nil {
			content = uint64(fi.Size())
		}
		need := max(2*content, contentMinFree)
		if free := size - used; free < need {
			out = append(out, fmt.Sprintf("%s 의 여유 공간이 %s 뿐입니다 — 이 디스크에 SnapRAID 기록 파일(content)이 있어, 가득 차면 동기화가 실패합니다. 파일을 다른 디스크로 옮기거나 지우세요",
				path.Base(dir), gbs(free)))
		}
	}
	return out
}

// cacheSpaceProblems warns before the SSD is full: apps, their databases and
// VMs live there, and they stop or pause when it is.
func (b *Backend) cacheSpaceProblems(mounts map[string]mountInfo) []string {
	c := b.layout.Cache
	if c == nil {
		return nil
	}
	if _, up := mounts[c.Dir]; !up {
		return nil
	}
	const what = "가득 차면 앱과 VM 이 멈춥니다. 쓰지 않는 파일이나 Docker 이미지를 지우세요"
	var out []string
	if size, used, err := b.statfs(c.Dir); err == nil && size > 0 && used >= size/10*9 {
		out = append(out, fmt.Sprintf("SSD 풀이 %d%% 찼습니다 (남은 공간 %s) — %s", used*100/size, gbs(size-used), what))
	}
	// btrfs has no fixed number of files (total 0).
	if total, free, err := b.inodes(c.Dir); err == nil && total > 0 && free < total/20 {
		out = append(out, "SSD 풀에 만들 수 있는 파일 수가 거의 다 찼습니다 — "+what)
	}
	return out
}

// readOnlyProblems: a file system goes read-only by itself after errors on
// its disk; every write then fails with a puzzling message.
func (b *Backend) readOnlyProblems(mounts map[string]mountInfo) []string {
	dirs := map[string]string{}
	for _, d := range slices.Concat(b.layout.Data, b.layout.Parity) {
		dirs[d.Dir] = d.Name
	}
	if b.layout.Cache != nil {
		dirs[b.layout.Cache.Dir] = "SSD 풀"
	}
	var out []string
	for dir, name := range dirs {
		if m, up := mounts[dir]; up && m.ReadOnly {
			out = append(out, name+" 이(가) 읽기 전용으로 바뀌어 파일을 쓸 수 없습니다 — 디스크 오류일 수 있습니다. 중요한 파일을 먼저 복사해 두고 디스크 상태를 확인하세요")
		}
	}
	slices.Sort(out)
	return out
}

// unitMountPoint reads Where= from a generated mount unit.
func unitMountPoint(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		if v, ok := strings.CutPrefix(line, "Where="); ok {
			return v
		}
	}
	return ""
}

// editable returns the config to change and save: what the user wrote,
// with the current disk layout. Defaults are not written back, so a better
// default (e.g. the pool's create policy) reaches existing installs; saving
// WithDefaults() had frozen epmfs into every config (seen in the VM).
func (b *Backend) editable() config.SnapRAIDConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	sc := b.raw
	sc.Parity = slices.Clone(b.cfg.Parity)
	sc.Data = slices.Clone(b.cfg.Data)
	sc.Rebuild = slices.Clone(b.cfg.Rebuild)
	return sc
}

// Protected reports whether the array has parity (it may start without).
func (b *Backend) Protected() bool { return len(b.layout.Parity) > 0 }

// SystemDir is where OpenRAID keeps its own data on the array.
// With a cache pool it lives there: it changes after every job, and on the
// cache it neither wakes array disks nor touches parity.
func (b *Backend) SystemDir() string {
	if b.layout.Cache != nil {
		return filepath.Join(b.root+b.layout.Cache.Dir, "system")
	}
	return filepath.Join(b.root+b.layout.Pool.Mount, "system")
}

// AppPaths is where Docker keeps images (data-root) and apps their data
// (docs/ko/design-docker.md §3): the cache SSD when there is one, else
// disk1 directly — overlay2 does not work on the mergerfs pool — under
// system/, which SnapRAID excludes (data that keeps changing would spoil
// parity for the other disks). An error means apps must wait.
func (b *Backend) AppPaths() (dataRoot, appData string, err error) {
	mounts, _ := b.mounts()
	if c := b.layout.Cache; c != nil {
		if _, up := mounts[c.Dir]; !up {
			return "", "", errors.New("SSD 풀이 연결되지 않았습니다")
		}
		root := b.root + c.Dir
		return filepath.Join(root, "system", "docker"), filepath.Join(root, "appdata"), nil
	}
	if len(b.layout.Data) == 0 {
		return "", "", errors.New("데이터 디스크가 없습니다")
	}
	d := b.layout.Data[0]
	if _, up := mounts[d.Dir]; !up {
		return "", "", fmt.Errorf("어레이가 시작되지 않았습니다 (%s)", d.Name)
	}
	root := filepath.Join(b.root+d.Dir, "system")
	return filepath.Join(root, "docker"), filepath.Join(root, "appdata"), nil
}

// DiskAppData is where app folders are without an SSD pool (data disk 1),
// "" when that disk is not mounted.
func (b *Backend) DiskAppData() string {
	if len(b.layout.Data) == 0 {
		return ""
	}
	d := b.layout.Data[0]
	if mounts, _ := b.mounts(); mounts == nil {
		return ""
	} else if _, up := mounts[d.Dir]; !up {
		return ""
	}
	return filepath.Join(b.root+d.Dir, "system", "appdata")
}

// PoolMount is where the mergerfs pool is mounted (/mnt/user).
func (b *Backend) PoolMount() string { return b.layout.Pool.Mount }

// DataDisks are the pool's data disks (name → mount point) and whether each
// is mounted now; for shares that place new files on chosen disks.
func (b *Backend) DataDisks() (names []string, dirs map[string]string) {
	mounts, _ := b.mounts()
	dirs = map[string]string{}
	for _, d := range b.layout.Data {
		names = append(names, d.Name)
		if _, up := mounts[d.Dir]; up {
			dirs[d.Name] = b.root + d.Dir
		}
	}
	return names, dirs
}

func (b *Backend) systemctl(ctx context.Context, args ...string) error {
	r, err := b.run(ctx, "systemctl", args...)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("systemctl %s: exit %d: %s", strings.Join(args, " "), r.ExitCode, strings.TrimSpace(string(r.Output)))
	}
	return nil
}

// Refresh runs `snapraid status` and `snapraid diff` and caches the result.
// Both read every data disk, so this wakes spun-down disks: it runs after
// start, once a day, and on explicit request — never on UI polls (§5).
func (b *Backend) Refresh(ctx context.Context) error {
	if !b.Protected() {
		return nil // no parity, nothing for SnapRAID to report
	}
	b.refreshMu.Lock()
	defer b.refreshMu.Unlock()

	// status only reads the content files, so it works even while a data
	// disk is missing (verified in the VM) — and then tells how many files
	// that disk held.
	st, err := b.run(ctx, "snapraid", "-c", b.confPath, "status")
	if err != nil {
		return err
	}
	if st.ExitCode != 0 {
		return fmt.Errorf("snapraid status: exit %d: %s", st.ExitCode, lastLine(st.Output))
	}
	s := ParseStatus(string(st.Output))

	// diff walks every data disk and fails (exit 1, "Error accessing
	// 'disk' ...") when one is missing; don't run it then.
	var c *Changes
	var na string
	var diffErr error
	if missing := b.unmountedData(); len(missing) > 0 {
		na = strings.Join(missing, ", ") + " 디스크가 없어 변경 사항을 확인할 수 없음"
	} else {
		df, err := b.run(ctx, "snapraid", "-c", b.confPath, "diff")
		switch {
		case err != nil:
			diffErr = err
		case df.ExitCode != 0 && df.ExitCode != 2: // 2 = there are differences
			diffErr = fmt.Errorf("snapraid diff: exit %d: %s", df.ExitCode, lastLine(df.Output))
		default:
			parsed := ParseDiff(string(df.Output))
			c = &parsed
		}
		if diffErr != nil {
			na = "변경 사항 확인 실패: " + diffErr.Error()
		}
	}

	b.mu.Lock()
	b.status, b.changes, b.changesNA, b.checkedAt = &s, c, na, b.now()
	b.mu.Unlock()
	return diffErr
}

// unmountedData lists configured data disks that are not mounted.
func (b *Backend) unmountedData() []string {
	mounts, _ := b.mounts()
	var out []string
	for _, d := range b.layout.Data {
		if _, ok := mounts[d.Dir]; !ok {
			out = append(out, d.Name)
		}
	}
	return out
}

// RefreshLoop refreshes once per statusTTL until ctx ends.
func (b *Backend) RefreshLoop(ctx context.Context) {
	t := time.NewTicker(b.statusTTL)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := b.Refresh(ctx); err != nil {
				slog.Warn("snapraid daily status", "err", err)
			}
		}
	}
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}

func (b *Backend) discovered(ctx context.Context) ([]storage.Disk, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disks == nil || b.now().Sub(b.discAt) >= b.discTTL {
		d, err := b.lister.List(ctx)
		if err != nil {
			return nil, err
		}
		b.disks, b.discAt = d, b.now()
	}
	return slices.Clone(b.disks), nil
}

// Disks implements storage.Backend: configured slots first (missing ones
// included), then any other disk as unassigned.
func (b *Backend) Disks(ctx context.Context) ([]storage.Disk, error) {
	found, err := b.discovered(ctx)
	if err != nil {
		return nil, err
	}
	mounts, _ := b.mounts()
	byDev := map[string]storage.Disk{}
	for _, d := range found {
		byDev[d.Device] = d
	}

	var out []storage.Disk
	used := map[string]bool{}
	members := b.members()
	for i, m := range members {
		// The disk that is there stands for the slot, the other is its mirror.
		if o, ok := mirrorOf(m); ok {
			if b.resolve(m.ID) == "" && b.resolve(o.ID) != "" {
				members[i].ID, o.ID = o.ID, m.ID
			}
			members = append(members, o)
		}
	}
	for _, m := range members {
		role := storage.RoleData
		if strings.HasPrefix(m.Name, "parity") {
			role = storage.RoleParity
		} else if strings.HasSuffix(m.Name, "-mirror") {
			role = storage.RoleMirror
		}
		dev := b.resolve(m.ID)
		d, ok := byDev[dev]
		if dev == "" || !ok {
			out = append(out, storage.Disk{ID: m.ID, Name: m.Name, Role: role, State: storage.DiskMissing,
				Warnings: []string{"disk not found: " + m.ID}})
			continue
		}
		used[dev] = true
		d.ID, d.Name, d.Role = m.ID, m.Name, role
		if _, mounted := mounts[m.Dir]; mounted {
			if size, u, err := b.statfs(m.Dir); err == nil {
				d.SizeBytes, d.UsedBytes = size, u
			}
		}
		out = append(out, cloneDisk(d))
	}
	if c := b.layout.Cache; c != nil {
		_, mounted := mounts[c.Dir]
		for _, m := range c.Disks {
			dev := b.resolve(m.ID)
			d, ok := byDev[dev]
			if dev == "" || !ok {
				out = append(out, storage.Disk{ID: m.ID, Name: m.Name, Role: storage.RoleCache, State: storage.DiskMissing,
					Warnings: []string{"disk not found: " + m.ID}})
				continue
			}
			used[dev] = true
			d.ID, d.Name, d.Role = m.ID, m.Name, storage.RoleCache
			if mounted {
				if size, u, err := b.statfs(c.Dir); err == nil {
					d.SizeBytes, d.UsedBytes = size, u
				}
			}
			out = append(out, cloneDisk(d))
		}
	}
	for _, d := range found {
		if !used[d.Device] {
			d.Role = storage.RoleUnassigned
			out = append(out, cloneDisk(d))
		}
	}
	return out, nil
}

func cloneDisk(d storage.Disk) storage.Disk { return d.Clone() }

// Array implements storage.Backend.
func (b *Backend) Array(ctx context.Context) (storage.ArrayStatus, error) {
	disks, err := b.Disks(ctx)
	if err != nil {
		return storage.ArrayStatus{}, err
	}
	mounts, _ := b.mounts()

	var problems []string
	missing, unmountedData := 0, 0
	mirrors := b.mirrorStatus(ctx, disks)
	for _, d := range disks {
		// A missing cache SSD is the cache's problem (cacheErr below), not
		// the array's: the array stays "started".
		if d.State == storage.DiskMissing && d.Role != storage.RoleCache {
			missing++
			if d.Role == storage.RoleMirror {
				continue // mirrorProblems
			}
			problems = append(problems, b.missingProblem(d))
		}
	}
	for _, d := range b.layout.Data {
		if _, ok := mounts[d.Dir]; !ok {
			unmountedData++
		}
	}
	if p := b.poolFullProblem(disks, mounts); p != "" {
		problems = append(problems, p)
	}
	problems = append(problems, b.contentSpaceProblems(mounts)...)
	problems = append(problems, b.cacheSpaceProblems(mounts)...)
	problems = append(problems, b.readOnlyProblems(mounts)...)
	problems = append(problems, wearProblems(disks)...)
	b.mu.Lock()
	cacheErr, poolBroken := b.cacheErr, b.poolBroken
	b.mu.Unlock()
	if cacheErr != nil {
		problems = append(problems, cacheErr.Error())
	}
	for _, m := range mirrors {
		if m.State == storage.MirrorDegraded && m.Rejoin != "" {
			missing++
		}
	}
	rebuild := b.RebuildPending()
	for _, r := range rebuild {
		problems = append(problems, fmt.Sprintf("%s 디스크를 교체함 — 패리티로 복구가 끝나야 다시 보호됩니다 (복구 작업이 멈췄다면 '복구 다시 시작')", r))
	}
	_, poolUp := mounts[b.layout.Pool.Mount]
	poolBroken = poolBroken && poolUp
	if poolBroken {
		problems = append([]string{poolProblem}, problems...)
	}

	state := storage.ArrayStarted
	switch {
	case !poolUp:
		state = storage.ArrayStopped
	case missing > 0 || unmountedData > 0 || len(rebuild) > 0 || poolBroken:
		state = storage.ArrayDegraded
	}

	b.mu.Lock()
	startErr, st, ch, na, checked, stopped := b.startErr, b.status, b.changes, b.changesNA, b.checkedAt, b.stopped
	b.mu.Unlock()
	if startErr != nil {
		problems = append(problems, "어레이 시작 실패: "+startErr.Error())
	}

	if !b.Protected() {
		s := storage.Summarize(disks, state, storage.ParityNone)
		s.Mirrors = mirrors
		s.StoppedByUser = stopped && state == storage.ArrayStopped
		s.Cache = b.cacheStatus(mounts)
		all, healthy := b.allMirrored(mirrors)
		if state != storage.ArrayStopped {
			problems = append(problems, mirrorProblems(mirrors)...)
		}
		if all {
			s.ParityMode, s.Protected = storage.ParityMirror, healthy && state == storage.ArrayStarted
			s.Problems = problems
			return s, nil
		}
		msg := "패리티 디스크가 없어 데이터가 보호되지 않습니다 — 디스크가 고장 나면 그 디스크의 파일을 잃습니다. 패리티 디스크를 추가하세요"
		if slices.ContainsFunc(b.layout.Data, func(d Disk) bool { return d.SHR != nil }) {
			msg = "보호되지 않는 디스크가 있습니다 — 고장 나면 그 디스크의 파일을 잃습니다. 시놀로지 디스크는 디스크 화면의 '미러'에서 새 디스크를 붙이면 보호됩니다"
		}
		problems = append(problems, msg)
		s.Problems = problems
		return s, nil
	}
	s := storage.Summarize(disks, state, storage.ParitySnapshot)
	snap := &storage.SnapshotInfo{LastSync: b.lastSync()}
	if st != nil {
		t := checked
		snap.CheckedAt = &t
		snap.NeverScrubbedPct, snap.OldestScrubDays = st.NeverScrubbedPct, st.OldestScrubDays
		snap.Errors, snap.SyncInProgress = st.Errors, st.SyncInProgress
		snap.Warnings = slices.Clone(st.Warnings)
		if st.SyncInProgress {
			problems = append(problems, fmt.Sprintf("패리티 동기화가 %d%%에서 중단됨 — 동기화를 다시 실행해야 보호됩니다", st.SyncProgressPct))
		}
	}
	if ch != nil {
		snap.PendingChanges = ch.Pending()
		snap.Added, snap.Removed, snap.Updated, snap.Moved = ch.Added, ch.Removed, ch.Updated, ch.Moved
		for _, w := range ch.Warnings {
			if !slices.Contains(snap.Warnings, w) { // status and diff say the same
				snap.Warnings = append(snap.Warnings, w)
			}
		}
	} else if st != nil {
		snap.ChangesUnavailable = na
	}
	problems = append(problems, snap.Warnings...)
	problems = append(problems, b.syncAgeProblems(snap)...)
	s.Snapshot = snap
	// Snapshot parity protects only what the last sync captured, so
	// "protected" needs a successful sync, no errors, no half-done sync and
	// no SnapRAID alarm (e.g. a disk whose files all vanished — syncing then
	// would overwrite the parity needed to recover them). Files changed since
	// the last sync are reported separately (PendingChanges), not here, or
	// the array would almost never count as protected between nightly syncs.
	s.RebuildPending = rebuild
	s.Cache = b.cacheStatus(mounts)
	s.Protected = s.Protected && state == storage.ArrayStarted && snap.LastSync != nil &&
		snap.Errors == 0 && !snap.SyncInProgress && len(snap.Warnings) == 0
	s.Problems = problems
	s.StoppedByUser = stopped && state == storage.ArrayStopped
	return s, nil
}

// StaleSyncDays is when an old last sync becomes a problem.
const StaleSyncDays = 7

// syncAgeProblems warns about parity falling behind. Snapshot parity only
// protects what the last sync captured — and a file changed since then also
// spoils recovery of the files on OTHER disks that share its parity blocks
// (a rebuild in the VM lost a file that way). Pending changes alone are
// normal between nightly syncs; an old sync or no schedule is not.
func (b *Backend) syncAgeProblems(snap *storage.SnapshotInfo) []string {
	var out []string
	if snap.LastSync != nil {
		if days := int(b.now().Sub(*snap.LastSync).Hours() / 24); days >= StaleSyncDays {
			out = append(out, fmt.Sprintf("마지막 동기화가 %d일 전입니다 — 그 뒤에 바뀐 파일은 보호되지 않고, 디스크가 고장 나면 다른 디스크의 파일 일부도 복구하지 못할 수 있습니다. 동기화하세요", days))
		}
	}
	if b.cfg.Schedule.Sync == config.ScheduleOff {
		out = append(out, "자동 동기화가 꺼져 있습니다 — 파일을 바꾼 뒤에는 직접 동기화해야 보호됩니다 (매일 자동 동기화 권장)")
	}
	return out
}

// missingProblem describes a missing disk, adding what SnapRAID knows
// about its contents when status has been read.
func (b *Backend) missingProblem(d storage.Disk) string {
	msg := fmt.Sprintf("%s 디스크를 찾을 수 없음 (%s)", d.Name, d.ID)
	b.mu.Lock()
	st := b.status
	b.mu.Unlock()
	if st == nil || d.Role != storage.RoleData {
		return msg
	}
	if n, ok := st.DiskFiles[d.Name]; ok {
		msg += fmt.Sprintf(" — SnapRAID 기록상 파일 %d개", n)
		if st.Errors == 0 && !st.SyncInProgress {
			msg += ", 디스크를 교체하면 패리티로 복구할 수 있음"
		}
	}
	return msg
}

// lastSync is the newest content-file modification time: SnapRAID rewrites
// the content files at the end of every successful sync or scrub. Stat only
// touches cached metadata, so it does not spin disks up in practice.
func (b *Backend) lastSync() *time.Time {
	var newest time.Time
	for _, c := range b.layout.Content {
		if fi, err := os.Stat(b.contentPath(c)); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	if newest.IsZero() {
		return nil
	}
	return &newest
}

func (b *Backend) contentPath(p string) string { return b.root + p }

// readMountinfo returns mount points from /proc/self/mountinfo.
func readMountinfo() (map[string]mountInfo, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountinfo(string(data)), nil
}

func parseMountinfo(s string) map[string]mountInfo {
	out := map[string]mountInfo{}
	for _, line := range strings.Split(s, "\n") {
		// id parent major:minor root mountpoint options [optional...] - fstype source superopts
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		lf, rf := strings.Fields(left), strings.Fields(right)
		if len(lf) < 6 || len(rf) < 2 {
			continue
		}
		out[unescapeMount(lf[4])] = mountInfo{FSType: rf[0], Source: rf[1], ReadOnly: hasRO(lf[5:]) || len(rf) > 2 && hasRO(rf[2:3])}
	}
	return out
}

// hasRO: the first field's comma list has "ro" (a mount's own options, or
// its file system's: ext4 and btrfs turn read-only after errors).
func hasRO(f []string) bool {
	return len(f) > 0 && slices.Contains(strings.Split(f[0], ","), "ro")
}

// unescapeMount decodes the octal escapes mountinfo uses for spaces etc.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func statfs(path string) (size, used uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	return st.Blocks * bs, (st.Blocks - st.Bfree) * bs, nil
}

func inodes(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Files, st.Ffree, nil
}

// writeFileAtomic writes via a temp file + rename so a crash never leaves a
// half-written unit or config behind.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

package snapraid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
)

// SSD cache pool — docs/ko/design-cache-pool.md. Mounted at /mnt/cache with
// the array, never part of SnapRAID parity.

// Cache plan operations.
const (
	OpCacheCreate = "cache-create"
	OpCacheRemove = "cache-remove"
)

// cacheLabel names the cache filesystem.
const cacheLabel = "FR-CACHE"

// CacheFolders are made on a new cache: Unraid-style names for app data,
// VM disks, ISO images and OpenRAID's own system data.
var CacheFolders = []string{"appdata", "domains", "isos", "system"}

// CacheLayout is the configured cache pool.
type CacheLayout struct {
	Disks []Disk // cache, cache2
	FS    string // xfs | ext4 | btrfs | btrfs-raid1
	Dir   string // /mnt/cache
}

func newCacheLayout(c *config.CacheConfig) *CacheLayout {
	if c == nil {
		return nil
	}
	l := &CacheLayout{FS: c.FS(), Dir: config.CacheMount}
	for i, id := range c.Devices {
		name := "cache"
		if i > 0 {
			name = fmt.Sprintf("cache%d", i+1)
		}
		l.Disks = append(l.Disks, Disk{Name: name, ID: id, Dir: config.CacheMount})
	}
	return l
}

// Unit renders the cache's mount unit. A btrfs mirror names both devices
// so the kernel finds the second one without a separate scan.
func (c *CacheLayout) Unit() File {
	opts := []string{"noatime"}
	typ := ""
	if strings.HasPrefix(c.FS, "btrfs") {
		typ = "Type=btrfs\n"
		opts = append(opts, "compress=zstd:1") // fewer bytes written to the SSDs
		if c.FS == "btrfs-raid1" {
			for _, d := range c.Disks {
				opts = append(opts, "device="+d.Partition())
			}
		}
	}
	opts = append(opts, "x-systemd.device-timeout=20s")
	content := header + fmt.Sprintf(`[Unit]
Description=OpenRAID cache pool (%s)
DefaultDependencies=no
After=local-fs-pre.target
Before=umount.target
Conflicts=umount.target

[Mount]
What=%s
Where=%s
%sOptions=%s
`, c.FS, c.Disks[0].Partition(), c.Dir, typ, strings.Join(opts, ","))
	return File{Path: path.Join(UnitDir, MountUnitName(c.Dir)), Content: content}
}

// SetFolderOwner sets how new shared folders on the cache get their owner
// (nobody:users, like everything written through SMB).
func (b *Backend) SetFolderOwner(chown func(path string) error) { b.chownShare = chown }

// inUse lists every disk OpenRAID owns: array members and cache devices.
func (b *Backend) inUse() []Disk {
	out := append(b.members(), b.mirrors()...)
	if b.layout.Cache != nil {
		out = append(out, b.layout.Cache.Disks...)
	}
	return out
}

// startCache mounts the cache pool after the array. Its problems never stop
// the array (apps and VMs simply do not start).
func (b *Backend) startCache(ctx context.Context) error {
	c := b.layout.Cache
	if c == nil {
		return nil
	}
	var missing []string
	for _, d := range c.Disks {
		if b.resolve(d.ID+"-part1") == "" {
			missing = append(missing, d.Name)
		}
	}
	if len(missing) > 0 {
		// A mirror could mount "degraded"; that needs the user's say-so
		// (design §5), so it is not done automatically.
		return fmt.Errorf("SSD 풀의 디스크를 찾을 수 없습니다 (%s) — SSD 풀을 쓰는 앱·VM·공유는 시작하지 않습니다", strings.Join(missing, ", "))
	}
	f := c.Unit()
	p := filepath.Join(b.unitDir, strings.TrimPrefix(f.Path, UnitDir))
	old, _ := os.ReadFile(p)
	if err := writeFileAtomic(p, []byte(f.Content)); err != nil {
		return err
	}
	if err := b.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	unit := MountUnitName(c.Dir)
	if err := b.systemctl(ctx, "start", unit); err != nil {
		return fmt.Errorf("SSD 풀을 마운트하지 못했습니다: %w", err)
	}
	if mounts, _ := b.mounts(); string(old) != f.Content && len(old) > 0 {
		if _, up := mounts[c.Dir]; up {
			if err := b.systemctl(ctx, "restart", unit); err != nil {
				return fmt.Errorf("SSD 풀을 다시 마운트하지 못했습니다: %w", err)
			}
		}
	}
	b.prepareCache()
	return nil
}

// prepareCache makes the default folders and moves OpenRAID's system data
// (job and notification history) from the pool to the cache once.
func (b *Backend) prepareCache() {
	root := b.root + b.layout.Cache.Dir
	for _, f := range CacheFolders {
		dir := filepath.Join(root, f)
		if _, err := os.Stat(dir); err == nil {
			continue
		}
		mode := os.FileMode(0o775)
		if f == "system" {
			mode = 0o755
		}
		if err := os.MkdirAll(dir, mode); err != nil {
			slog.Warn("cache folder", "dir", dir, "err", err)
			continue
		}
		_ = os.Chmod(dir, mode) // the umask (022) would drop the group's write
		if f != "system" && b.chownShare != nil {
			_ = b.chownShare(dir)
		}
	}
	old := filepath.Join(b.root+b.layout.Pool.Mount, "system")
	for _, name := range []string{"jobs.json", "notifications.json"} {
		dst := filepath.Join(root, "system", name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(old, name)); err == nil {
			if err := os.WriteFile(dst, data, 0o644); err == nil {
				slog.Info("moved system data to the cache", "file", name)
			}
		}
	}
}

func (b *Backend) stopCache(ctx context.Context) error {
	if b.layout.Cache == nil {
		return nil
	}
	// Nothing to stop when it is not mounted: a missing SSD means the unit
	// was never written (seen in the VM: "Unit mnt-cache.mount not loaded"
	// failed both array stop and cache removal).
	if mounts, err := b.mounts(); err == nil {
		if _, up := mounts[b.layout.Cache.Dir]; !up {
			return nil
		}
	}
	return b.systemctl(ctx, "stop", MountUnitName(b.layout.Cache.Dir))
}

// dropCacheUnit removes the cache mount unit once the cache leaves the
// config (seen in the VM: a stale mnt-cache.mount after removing the cache).
func (b *Backend) dropCacheUnit(ctx context.Context) {
	if b.layout.Cache == nil {
		return
	}
	f := b.layout.Cache.Unit()
	if err := os.Remove(filepath.Join(b.unitDir, strings.TrimPrefix(f.Path, UnitDir))); err == nil {
		_ = b.systemctl(ctx, "daemon-reload")
	}
}

// cacheStatus is the cache part of the array status.
func (b *Backend) cacheStatus(mounts map[string]mountInfo) *storage.CacheStatus {
	c := b.layout.Cache
	if c == nil {
		return nil
	}
	st := &storage.CacheStatus{Filesystem: c.FS, Mount: c.Dir}
	for _, d := range c.Disks {
		st.Devices = append(st.Devices, d.Name)
	}
	if _, up := mounts[c.Dir]; up {
		st.Mounted = true
		if size, used, err := b.statfs(c.Dir); err == nil {
			st.SizeBytes, st.UsedBytes = size, used
		}
	}
	return st
}

// wearProblems warns about SSDs (cache or array) near the end of their
// rated life.
func wearProblems(disks []storage.Disk) []string {
	var out []string
	for _, d := range disks {
		w := d.Wear
		if w == nil || w.UsedPercent < 80 {
			continue
		}
		label := d.Name
		if d.Model != "" {
			label += "(" + d.Model + ")"
		}
		if w.UsedPercent >= 90 {
			out = append(out, fmt.Sprintf("%s SSD 수명을 %d%% 썼습니다 — 교체를 준비하세요", label, w.UsedPercent))
		} else {
			out = append(out, fmt.Sprintf("%s SSD 수명을 %d%% 썼습니다", label, w.UsedPercent))
		}
	}
	return out
}

// CacheParams selects the SSDs for a new cache pool.
type CacheParams struct {
	Devices    []string `json:"devices"`
	Filesystem string   `json:"filesystem"` // one SSD: xfs (default), ext4, btrfs
}

type cacheCreation struct {
	disks    []storage.Disk
	fs       string
	warnings []string
	sc       config.SnapRAIDConfig
}

func (b *Backend) checkCacheCreate(ctx context.Context, cp CacheParams) (cacheCreation, error) {
	refuse := func(format string, a ...any) (cacheCreation, error) {
		return cacheCreation{}, &storage.RefusedError{Reason: "SSD 풀을 만들 수 없습니다: " + fmt.Sprintf(format, a...)}
	}
	if b.layoutOpt == nil {
		return cacheCreation{}, fmt.Errorf("%w: %s", storage.ErrUnknownOp, OpCacheCreate)
	}
	if !b.layoutOpt.Writable {
		return cacheCreation{}, &storage.RefusedError{Reason: arrayconf.NotWritable}
	}
	if b.layout.Cache != nil {
		return refuse("이미 SSD 풀이 있습니다")
	}
	if n := len(cp.Devices); n < 1 || n > 2 {
		return refuse("SSD 를 1개 또는 2개 고르세요")
	}
	found, err := b.lister.List(ctx)
	if err != nil {
		return cacheCreation{}, err
	}
	var c cacheCreation
	for _, id := range cp.Devices {
		i := slices.IndexFunc(found, func(d storage.Disk) bool { return d.ID == id })
		if i < 0 {
			return refuse("디스크 %s를 찾을 수 없음", id)
		}
		d := found[i]
		if d.System {
			return refuse("%s는 부팅/시스템 디스크", d.Name)
		}
		for _, p := range d.Partitions {
			if len(p.Mountpoints) > 0 {
				return refuse("%s는 사용 중 (%s에 마운트됨)", d.Name, strings.Join(p.Mountpoints, ", "))
			}
		}
		for _, m := range b.inUse() {
			if m.ID == id || b.resolve(m.ID) == d.Device {
				return refuse("%s는 이미 어레이의 %s", d.Name, m.Name)
			}
		}
		if d.Rotational {
			c.warnings = append(c.warnings, fmt.Sprintf("%s는 HDD 입니다 — SSD 풀에는 SSD 를 권장합니다 (느리고, 앱이 HDD 를 계속 깨웁니다)", d.Name))
		}
		c.disks = append(c.disks, d)
	}
	c.fs = cp.Filesystem
	if len(c.disks) == 2 {
		c.fs = "btrfs-raid1"
		if a, b2 := c.disks[0].SizeBytes, c.disks[1].SizeBytes; a != b2 {
			c.warnings = append(c.warnings, fmt.Sprintf("두 SSD 크기가 달라 작은 쪽(%s)만큼만 쓸 수 있습니다", gbs(min(a, b2))))
		}
	} else {
		switch c.fs {
		case "":
			c.fs = "xfs"
		case "xfs", "ext4", "btrfs":
		case "btrfs-raid1":
			return refuse("미러(btrfs-raid1)는 SSD 2개가 필요합니다")
		default:
			return refuse("파일 시스템은 xfs, ext4, btrfs 중 하나입니다")
		}
	}
	sc := b.editable()
	sc.Cache = &config.CacheConfig{Devices: slices.Clone(cp.Devices), Filesystem: c.fs}
	if err := sc.Validate(); err != nil {
		return refuse("%v", err)
	}
	c.sc = sc
	return c, nil
}

func (b *Backend) planCacheCreate(ctx context.Context, params json.RawMessage) (storage.Plan, error) {
	var cp CacheParams
	if err := json.Unmarshal(params, &cp); err != nil {
		return storage.Plan{}, &storage.RefusedError{Reason: `params must be {"devices": ["..."], "filesystem": "xfs"}`}
	}
	c, err := b.checkCacheCreate(ctx, cp)
	if err != nil {
		return storage.Plan{}, err
	}
	var names []string
	p := storage.Plan{Title: "SSD 풀 만들기"}
	for i, d := range c.disks {
		slot := "cache"
		if i > 0 {
			slot = "cache2"
		}
		names = append(names, fmt.Sprintf("%s (%s, %s)", d.Name, d.Model, gbs(d.SizeBytes)))
		p.Destroys = append(p.Destroys, storage.DiskRef{Slot: slot, ID: d.ID, Device: d.Device, Model: d.Model, Serial: d.Serial, SizeBytes: d.SizeBytes})
	}
	how := c.fs + " 포맷"
	if c.fs == "btrfs-raid1" {
		how = "btrfs 미러(RAID1) — 한 SSD 가 고장 나도 데이터 유지"
	}
	p.Steps = []storage.Step{
		{Title: fmt.Sprintf("%s: 파티션 테이블 초기화 → %s (라벨 %s)", strings.Join(names, ", "), how, cacheLabel), Destructive: true},
		{Title: "부팅 USB의 openraid.yaml에 SSD 풀 저장 (이전 파일은 .bak)"},
		{Title: fmt.Sprintf("openraidd 재시작 → %s 에 마운트, 기본 폴더 %s 만들기", config.CacheMount, strings.Join(CacheFolders, "·"))},
		{Title: "OpenRAID 의 시스템 데이터(작업·알림 기록)를 SSD 풀로 옮김 — 어레이 디스크를 덜 깨움"},
	}
	p.Warnings = append([]string{fmt.Sprintf("고른 디스크의 모든 데이터가 지워집니다: %s", strings.Join(names, ", ")),
		"SSD 풀은 패리티로 보호되지 않습니다 — 앱·VM 데이터는 정기 백업(어레이로 복사)으로 지킵니다"}, c.warnings...)
	if len(c.disks) == 1 {
		p.Warnings = append(p.Warnings, "SSD 1개는 고장 나면 SSD 풀의 데이터를 잃습니다. 2개로 미러를 만들면 하나가 고장 나도 괜찮습니다")
	}
	return p, nil
}

func (b *Backend) applyCacheCreate(ctx context.Context, p storage.Plan, report func(storage.Progress)) error {
	var cp CacheParams
	if err := json.Unmarshal(p.Params, &cp); err != nil {
		return err
	}
	c, err := b.checkCacheCreate(ctx, cp)
	if err != nil {
		return errors.New("aborted before touching the disks: " + err.Error())
	}
	report(storage.Progress{Indefinite: true, Message: "SSD 풀 포맷 중", LogLine: fmt.Sprintf("format cache %v (%s)", cp.Devices, c.fs)})
	if c.fs == "btrfs-raid1" {
		err = b.prep.FormatBtrfsRAID1(ctx, [2]string{cp.Devices[0], cp.Devices[1]}, cacheLabel)
	} else {
		err = b.prep.Format(ctx, cp.Devices[0], cacheLabel, c.fs, false)
	}
	if err != nil {
		return fmt.Errorf("cache: %w", err)
	}
	return b.layoutOpt.Commit(c.sc, report)
}

// cacheShares are shares configured on the cache (from the USB config).
func (b *Backend) cacheShares() []string {
	cfg, err := config.Load(b.layoutOpt.ConfigPath, false)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range cfg.Shares {
		if s.Storage == "cache" {
			out = append(out, s.Name)
		}
	}
	return out
}

func (b *Backend) planCacheRemove() (storage.Plan, error) {
	if b.layoutOpt == nil {
		return storage.Plan{}, fmt.Errorf("%w: %s", storage.ErrUnknownOp, OpCacheRemove)
	}
	if b.layout.Cache == nil {
		return storage.Plan{}, &storage.RefusedError{Reason: "SSD 풀이 없습니다"}
	}
	if s := b.cacheShares(); len(s) > 0 {
		return storage.Plan{}, &storage.RefusedError{Reason: "SSD 풀에 있는 공유를 먼저 지우거나 옮기세요: " + strings.Join(s, ", ")}
	}
	return storage.Plan{
		Title: "SSD 풀 떼어내기",
		Steps: []storage.Step{
			{Title: "SSD 풀 마운트 해제, 설정에서 빼기 (포맷하지 않음)"},
			{Title: "openraidd 재시작"},
		},
		Warnings: []string{"SSD 의 파일은 지워지지 않고 그대로 남습니다. 다시 쓰려면 디스크 화면에서 미할당 디스크로 보입니다",
			"OpenRAID 의 작업·알림 기록은 다시 어레이에 쌓입니다"},
	}, nil
}

func (b *Backend) applyCacheRemove(ctx context.Context, report func(storage.Progress)) error {
	if _, err := b.planCacheRemove(); err != nil {
		return err
	}
	report(storage.Progress{Indefinite: true, Message: "SSD 풀 마운트 해제", LogLine: "stop cache"})
	// An open SMB session can keep a folder on the cache busy even after
	// its share was deleted. Shares come back when openraidd restarts.
	if b.BeforeStop != nil {
		if err := b.BeforeStop(ctx); err != nil {
			return err
		}
	}
	if err := b.stopCache(ctx); err != nil {
		return fmt.Errorf("SSD 풀을 마운트 해제하지 못했습니다 (쓰는 중인 앱이 있나요?): %w", err)
	}
	b.dropCacheUnit(ctx)
	sc := b.editable()
	sc.Cache = nil
	return b.layoutOpt.Commit(sc, report)
}

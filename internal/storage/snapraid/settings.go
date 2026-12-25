package snapraid

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
)

// Settings implements storage.SettingsStore.
func (b *Backend) Settings() storage.Settings {
	sc := b.editable()
	d := sc.WithDefaults()
	return storage.Settings{
		Sync: d.Schedule.Sync, Scrub: d.Schedule.Scrub,
		ScrubPercent: d.Schedule.ScrubPercent, ScrubOlderThanDays: d.Schedule.ScrubOlderThanDays,
		MaxDeleted: d.Safety.MaxDeletedBeforeSync, Autostart: d.AutostartEnabled(),
		CreatePolicy: d.Pool.CreatePolicy, MinFree: d.Pool.MinFree, Filesystem: d.Filesystem,
		SpindownMinutes: d.Spindown(),
	}
}

// SaveSettings implements storage.SettingsStore: a value equal to the
// default is stored as "unset" so a later default change applies.
func (b *Backend) SaveSettings(s storage.Settings) error {
	if b.layoutOpt == nil || !b.layoutOpt.Writable {
		return &storage.RefusedError{Reason: arrayconf.NotWritable}
	}
	def := config.SnapRAIDConfig{}.WithDefaults()
	str := func(v, d string) string {
		if v == d {
			return ""
		}
		return v
	}
	num := func(v, d int) int {
		if v == d {
			return 0
		}
		return v
	}
	sc := b.editable()
	sc.Schedule.Sync = str(s.Sync, def.Schedule.Sync)
	sc.Schedule.Scrub = str(s.Scrub, def.Schedule.Scrub)
	sc.Schedule.ScrubPercent = num(s.ScrubPercent, def.Schedule.ScrubPercent)
	sc.Schedule.ScrubOlderThanDays = num(s.ScrubOlderThanDays, def.Schedule.ScrubOlderThanDays)
	sc.Safety.MaxDeletedBeforeSync = num(s.MaxDeleted, def.Safety.MaxDeletedBeforeSync)
	sc.Pool.CreatePolicy = str(s.CreatePolicy, def.Pool.CreatePolicy)
	sc.Pool.MinFree = str(s.MinFree, def.Pool.MinFree)
	sc.Filesystem = str(s.Filesystem, def.Filesystem)
	sc.Autostart = nil
	if !s.Autostart {
		f := false
		sc.Autostart = &f
	}
	sc.SpindownMinutes = nil
	if s.SpindownMinutes != config.DefaultSpindown {
		m := s.SpindownMinutes
		sc.SpindownMinutes = &m
	}
	if s.ScrubPercent < 1 {
		return &storage.RefusedError{Reason: "검사 비율은 1~100% 입니다"}
	}
	if s.MaxDeleted < 1 {
		return &storage.RefusedError{Reason: "안전장치 한도는 1 이상이어야 합니다"}
	}
	if s.ScrubOlderThanDays < 1 {
		return &storage.RefusedError{Reason: "검사 대상 일수는 1 이상이어야 합니다"}
	}
	if err := sc.Validate(); err != nil {
		return &storage.RefusedError{Reason: err.Error()}
	}
	if err := b.layoutOpt.Save(sc, func(storage.Progress) {}); err != nil {
		return err
	}
	// Apply without restarting: everything here is read from b.cfg when
	// used, except the pool options (mergerfs runtime settings) and the
	// spin down timer (hdparm now).
	b.mu.Lock()
	old := b.cfg
	b.raw, b.cfg = sc, sc.WithDefaults()
	newCfg := b.cfg
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if old.Pool.CreatePolicy != newCfg.Pool.CreatePolicy || old.Pool.MinFree != newCfg.Pool.MinFree {
		b.layout.Pool = newCfg.WithDefaults().Pool
		b.applyPoolLive(ctx)
	}
	if old.Spindown() != newCfg.Spindown() {
		if found, err := b.lister.List(ctx); err == nil {
			b.applySpindown(ctx, found)
		}
	}
	if b.OnSettings != nil {
		b.OnSettings() // schedules
	}
	return nil
}

// applyPoolLive changes the running pool's create policy and minimum free
// space through mergerfs's runtime settings (xattrs on <pool>/.mergerfs)
// and rewrites its unit to match, so a later start does not see a changed
// unit and remount the pool.
func (b *Backend) applyPoolLive(ctx context.Context) {
	mounts, _ := b.mounts()
	var present []Disk
	for _, d := range b.layout.Data {
		if _, up := mounts[d.Dir]; up {
			present = append(present, d)
		}
	}
	f := b.layout.PoolUnit(present)
	p := filepath.Join(b.unitDir, strings.TrimPrefix(f.Path, UnitDir))
	if err := writeFileAtomic(p, []byte(f.Content)); err != nil {
		slog.Warn("pool unit", "err", err)
		return
	}
	_ = b.systemctl(ctx, "daemon-reload")
	if _, up := mounts[b.layout.Pool.Mount]; !up {
		return // applied at the next start
	}
	ctl := filepath.Join(b.root+b.layout.Pool.Mount, ".mergerfs")
	for k, v := range map[string]string{
		"user.mergerfs.category.create": b.layout.Pool.CreatePolicy,
		"user.mergerfs.minfreespace":    b.layout.Pool.MinFree,
	} {
		if err := b.setxattr(ctl, k, v); err != nil {
			slog.Warn("pool setting not applied now (next array start)", "key", k, "err", err)
		}
	}
}

// hdparmStandby converts minutes to hdparm -S's encoding: 1–240 are units
// of 5 s (up to 20 min), 241–251 units of 30 min (up to 5.5 h); 0 = off.
func hdparmStandby(minutes int) int {
	switch {
	case minutes <= 0:
		return 0
	case minutes <= 20:
		return minutes * 12
	default:
		n := 240 + (minutes+29)/30
		return min(n, 251)
	}
}

// applySpindown sets the idle timer on the array's HDDs (SSDs have no
// spindle; USB bridges may ignore it, which only means no standby).
func (b *Backend) applySpindown(ctx context.Context, found []storage.Disk) {
	val := strconv.Itoa(hdparmStandby(b.cfg.Spindown()))
	byDev := map[string]storage.Disk{}
	for _, d := range found {
		byDev[d.Device] = d
	}
	for _, m := range append(b.members(), b.mirrors()...) {
		dev := b.resolve(m.ID)
		d, ok := byDev[dev]
		if !ok || !d.Rotational || dev == "" {
			continue
		}
		r, err := b.run(ctx, "hdparm", "-S", val, dev)
		if err != nil || r.ExitCode != 0 {
			slog.Warn("spin down timer", "disk", m.Name, "err", fmt.Sprint(err, " ", string(r.Output)))
		}
	}
}

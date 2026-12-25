package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/robfig/cron/v3"
)

// SnapRAIDConfig is the storage.snapraid section — docs/ko/design-snapraid-backend.md §4.
// Disks are referenced by their /dev/disk/by-id name; slots ("disk1") stay
// fixed when a disk is replaced, only the id changes.
type SnapRAIDConfig struct {
	Parity     []string   `yaml:"parity"` // by-id names, parity1..parity6 in order
	Data       []DataSlot `yaml:"data"`
	Exclude    []string   `yaml:"exclude,omitempty"`
	Pool       PoolConfig `yaml:"pool,omitempty"`
	Autostart  *bool      `yaml:"autostart,omitempty"`  // start the array when the daemon starts (default true)
	Filesystem string     `yaml:"filesystem,omitempty"` // for newly formatted data disks: xfs | ext4 | btrfs
	Schedule   Schedule   `yaml:"schedule,omitempty"`
	Safety     Safety     `yaml:"safety,omitempty"`
	// Rebuild lists slots (disk2, parity1) whose disk was replaced and still
	// has to be rebuilt from parity. Kept on the boot USB so an interrupted
	// rebuild resumes after a restart or reboot; cleared once it succeeds.
	Rebuild []string `yaml:"rebuild,omitempty"`
	// Cache is the SSD cache pool (nil: none).
	Cache *CacheConfig `yaml:"cache,omitempty"`
	// SpindownMinutes: idle time before array HDDs spin down (0 = never,
	// unset = DefaultSpindown). Applied with hdparm -S at every start.
	SpindownMinutes *int `yaml:"spindown_minutes,omitempty"`
}

// DefaultSpindown is the HDD idle time in minutes when none is set.
const DefaultSpindown = 30

// Spindown is SpindownMinutes with its default.
func (s SnapRAIDConfig) Spindown() int {
	if s.SpindownMinutes == nil {
		return DefaultSpindown
	}
	return *s.SpindownMinutes
}

// Schedule of automatic maintenance (cron syntax, "off" disables).
type Schedule struct {
	Sync               string `yaml:"sync,omitempty"`  // default "0 3 * * *" (daily 03:00)
	Scrub              string `yaml:"scrub,omitempty"` // default "0 5 * * 0" (Sundays 05:00)
	ScrubPercent       int    `yaml:"scrub_percent,omitempty"`
	ScrubOlderThanDays int    `yaml:"scrub_older_than_days,omitempty"`
}

// Safety limits for automatic and manual syncs.
type Safety struct {
	// A sync is refused (until confirmed) when more files than this were
	// deleted since the last sync: a missing disk or an accidental mass
	// delete must not be written into parity (design §6.3).
	MaxDeletedBeforeSync int `yaml:"max_deleted_before_sync,omitempty"`
}

// ScheduleOff disables a scheduled task.
const ScheduleOff = "off"

// DataSlot binds a slot name to a disk.
type DataSlot struct {
	Slot string `yaml:"slot"` // disk1, disk2, ...
	ID   string `yaml:"id"`   // by-id name of the whole disk
	// SHR: a Synology disk used as it is (docs/ko/design-migration.md §5).
	SHR *SHRSlot `yaml:"shr,omitempty"`
}

// SHRSlot describes a Synology disk.
type SHRSlot struct {
	Owner int `yaml:"owner,omitempty"` // DSM user the files belong to (0: leave owners alone)
	// Mirror is the by-id name of the second disk of a two-disk SHR.
	Mirror string `yaml:"mirror,omitempty"`
}

// PoolConfig configures the mergerfs pool.
type PoolConfig struct {
	Mount        string `yaml:"mount,omitempty"`         // default /mnt/user
	CreatePolicy string `yaml:"create_policy,omitempty"` // mspmfs (default) | epmfs | mfs | lfs | pfrd | ...
	MinFree      string `yaml:"min_free,omitempty"`      // mergerfs minfreespace, e.g. 4G
}

// Protected reports whether the layout has parity at all.
func (s SnapRAIDConfig) Protected() bool { return len(s.Parity) > 0 }

// AutostartEnabled reports whether the array should start with the daemon.
func (s SnapRAIDConfig) AutostartEnabled() bool { return s.Autostart == nil || *s.Autostart }

// WithDefaults fills optional fields.
func (s SnapRAIDConfig) WithDefaults() SnapRAIDConfig {
	if s.Pool.Mount == "" {
		s.Pool.Mount = "/mnt/user"
	}
	if s.Pool.CreatePolicy == "" {
		// "Most shared path, most free space": a new file goes next to its
		// folder, like epmfs — but when every disk holding that folder is
		// below min_free, mergerfs walks up the path and creates the folder
		// on another disk instead of failing. With epmfs a full disk made a
		// folder unwritable while other disks were empty.
		s.Pool.CreatePolicy = "mspmfs"
	}
	if s.Pool.MinFree == "" {
		// mergerfs's own default. Larger values make the pool refuse new files
		// once every disk has less free space than this (seen in the VM with
		// 50G on 8 GB disks: "No space left on device" on an empty array).
		s.Pool.MinFree = "4G"
	}
	if s.Filesystem == "" {
		s.Filesystem = "xfs"
	}
	if s.Schedule.Sync == "" {
		s.Schedule.Sync = "0 3 * * *"
	}
	if s.Schedule.Scrub == "" {
		s.Schedule.Scrub = "0 5 * * 0"
	}
	if s.Schedule.ScrubPercent == 0 {
		s.Schedule.ScrubPercent = 8
	}
	if s.Schedule.ScrubOlderThanDays == 0 {
		s.Schedule.ScrubOlderThanDays = 10
	}
	if s.Safety.MaxDeletedBeforeSync == 0 {
		s.Safety.MaxDeletedBeforeSync = 50
	}
	if s.Exclude == nil {
		s.Exclude = []string{"*.tmp", "/lost+found/", ".Trash-*/"}
	}
	return s
}

var (
	slotRE    = regexp.MustCompile(`^disk[1-9][0-9]?$`)
	byIDRE    = regexp.MustCompile(`^[A-Za-z0-9._:+-]+$`)
	minFreeRE = regexp.MustCompile(`^[0-9]+[KMGT]?$`)
	policies  = []string{"mspmfs", "msplfs", "msppfrd", "msplus", "epmfs", "eplfs", "eppfrd", "epff", "mfs", "lfs", "pfrd", "ff"}
	fsTypes   = []string{"xfs", "ext4", "btrfs"}
)

// Validate checks the section. Every value ends up in generated files or
// command lines, so it is checked strictly.
func (s SnapRAIDConfig) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf("storage.snapraid: "+format, a...)) }

	// Zero parity disks is allowed: an array can start with a single data
	// disk and get parity later. It is then unprotected (UI warns).
	if n := len(s.Parity); n > 6 {
		add("at most 6 parity disks are supported, got %d", n)
	}
	if len(s.Data) == 0 {
		add("at least one data disk is required")
	}

	seenID := map[string]string{}
	checkID := func(id, where string) {
		switch {
		case id == "":
			add("%s: empty disk id", where)
		case !byIDRE.MatchString(id) || strings.Contains(id, "-part"):
			add("%s: %q is not a whole-disk /dev/disk/by-id name", where, id)
		case seenID[id] != "":
			add("%s: disk %s is already used by %s", where, id, seenID[id])
		default:
			seenID[id] = where
		}
	}
	for i, id := range s.Parity {
		checkID(id, fmt.Sprintf("parity%d", i+1))
	}
	seenSlot := map[string]bool{}
	for _, d := range s.Data {
		if !slotRE.MatchString(d.Slot) {
			add("data slot %q must be disk1..disk99", d.Slot)
		} else if seenSlot[d.Slot] {
			add("data slot %s is listed twice", d.Slot)
		}
		seenSlot[d.Slot] = true
		checkID(d.ID, d.Slot)
		if d.SHR != nil {
			if d.SHR.Mirror != "" {
				checkID(d.SHR.Mirror, d.Slot+" mirror")
			}
			if len(s.Parity) > 0 {
				add("%s 은 시놀로지 디스크라 패리티로 보호할 수 없습니다. 디스크 화면의 '미러'로 새 디스크를 붙이면 보호됩니다", d.Slot)
			}
			if o := d.SHR.Owner; o != 0 && (o < 1000 || o >= 65534) {
				add("%s: shr.owner %d is not a DSM user", d.Slot, o)
			}
		}
	}

	if s.Cache != nil {
		ids := slices.Clone(s.Parity)
		for _, d := range s.Data {
			ids = append(ids, d.ID)
			if d.SHR != nil && d.SHR.Mirror != "" {
				ids = append(ids, d.SHR.Mirror)
			}
		}
		if err := s.Cache.Validate(ids); err != nil {
			errs = append(errs, err)
		}
	}
	seenRebuild := map[string]bool{}
	for _, r := range s.Rebuild {
		isParity := false
		for i := range s.Parity {
			isParity = isParity || r == fmt.Sprintf("parity%d", i+1)
		}
		switch {
		case !seenSlot[r] && !isParity:
			add("rebuild: %q is not a slot of this array", r)
		case seenRebuild[r]:
			add("rebuild: %s is listed twice", r)
		}
		seenRebuild[r] = true
	}
	if len(s.Rebuild) > 0 && len(s.Parity) == 0 {
		add("rebuild needs a parity disk")
	}

	p := s.WithDefaults().Pool
	if !strings.HasPrefix(p.Mount, "/mnt/") || strings.ContainsAny(p.Mount, " ,:") {
		add("pool.mount %q must be a plain path under /mnt/", p.Mount)
	}
	if !slices.Contains(policies, p.CreatePolicy) {
		add("pool.create_policy %q is not one of %s", p.CreatePolicy, strings.Join(policies, ", "))
	}
	if !minFreeRE.MatchString(p.MinFree) {
		add("pool.min_free %q must look like 4G", p.MinFree)
	}
	if fs := s.WithDefaults().Filesystem; !slices.Contains(fsTypes, fs) {
		add("filesystem %q is not one of %s", fs, strings.Join(fsTypes, ", "))
	}
	sch := s.WithDefaults().Schedule
	for name, spec := range map[string]string{"schedule.sync": sch.Sync, "schedule.scrub": sch.Scrub} {
		if spec == ScheduleOff {
			continue
		}
		if _, err := cron.ParseStandard(spec); err != nil {
			add("%s %q is not a cron expression (or \"off\"): %v", name, spec, err)
		}
	}
	if sch.ScrubPercent < 1 || sch.ScrubPercent > 100 {
		add("schedule.scrub_percent must be 1–100, got %d", sch.ScrubPercent)
	}
	if sch.ScrubOlderThanDays < 0 {
		add("schedule.scrub_older_than_days must not be negative")
	}
	if m := s.Spindown(); m < 0 || m > 330 {
		add("spindown_minutes must be 0 (never) to 330, got %d", m)
	}
	if s.Safety.MaxDeletedBeforeSync < 0 {
		add("safety.max_deleted_before_sync must not be negative")
	}
	for _, e := range s.Exclude {
		if e == "" || strings.ContainsAny(e, "\n\r") {
			add("exclude pattern %q is invalid", e)
		}
	}
	return errors.Join(errs...)
}

// MinFreeBytes converts pool.min_free ("4G", "500M", "1T", "1048576") to bytes.
func (p PoolConfig) MinFreeBytes() uint64 {
	v := p.MinFree
	if v == "" {
		return 0
	}
	mult := uint64(1)
	switch v[len(v)-1] {
	case 'K':
		mult = 1 << 10
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	case 'T':
		mult = 1 << 40
	}
	if mult > 1 {
		v = v[:len(v)-1]
	}
	var n uint64
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + uint64(c-'0')
	}
	return n * mult
}

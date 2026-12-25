// Package storage defines the storage backend abstraction.
//
// Every array implementation (mock, SnapRAID+mergerfs, NonRAID, ...) satisfies
// Backend, so the API and UI never depend on a specific parity technology.
package storage

import (
	"context"
	"slices"
	"time"
)

// DiskRole is what a disk is used for.
type DiskRole string

const (
	RoleParity     DiskRole = "parity"
	RoleData       DiskRole = "data"
	RoleCache      DiskRole = "cache"
	RoleMirror     DiskRole = "mirror" // second disk of a two-disk SHR
	RoleUnassigned DiskRole = "unassigned"
)

// DiskState is the runtime state of a disk.
type DiskState string

const (
	DiskActive  DiskState = "active"  // spinning / in use
	DiskStandby DiskState = "standby" // spun down
	DiskMissing DiskState = "missing" // assigned but not present
	DiskFailed  DiskState = "failed"  // disabled due to errors
)

// Disk describes one physical device.
type Disk struct {
	ID        string    `json:"id"`     // stable identifier (e.g. by-id path)
	Name      string    `json:"name"`   // slot name: parity, disk1, cache ...
	Device    string    `json:"device"` // kernel device, e.g. /dev/sdb
	Model     string    `json:"model"`
	Serial    string    `json:"serial"`
	SizeBytes uint64    `json:"sizeBytes"`
	UsedBytes uint64    `json:"usedBytes"`
	Role      DiskRole  `json:"role"`
	State     DiskState `json:"state"`
	TempC     *int      `json:"tempC"` // nil when unknown or spun down
	// SMARTKnown is false when SMART could not be read (no smartctl, no
	// permission, unsupported device); SMARTOK is meaningless then.
	SMARTKnown bool     `json:"smartKnown"`
	SMARTOK    bool     `json:"smartOk"`
	Warnings   []string `json:"warnings"`
	Rotational bool     `json:"rotational"` // HDD (true) or SSD/NVMe (false)
	Transport  string   `json:"transport"`  // sata, nvme, usb, ... (empty if unknown)
	// System marks the disk holding the running OS; it must never be
	// assigned to the array.
	System bool `json:"system"`
	// Partitions on the disk (only filled by discovery).
	Partitions []Partition `json:"partitions"`
	// Contents is what the disk holds now, in plain words (see Contents; filled by the API).
	Contents string `json:"contents,omitempty"`
	// Wear is SSD/NVMe wear from SMART (nil for HDDs or when unknown).
	Wear *SSDWear `json:"wear,omitempty"`
}

// SSDWear is how much of an SSD's rated life is used — docs/ko/design-cache-pool.md §6.
type SSDWear struct {
	UsedPercent  int    `json:"usedPercent"`  // 0..100 (NVMe Percentage Used, SATA vendor attribute); -1 unknown
	WrittenBytes uint64 `json:"writtenBytes"` // total host writes (approximate for some SATA vendors)
	PowerOnHours int    `json:"powerOnHours"`
}

// PerDay is the lifetime average of bytes written per day (0 if unknown).
func (w SSDWear) PerDay() uint64 {
	if w.PowerOnHours < 24 || w.WrittenBytes == 0 {
		return 0
	}
	return w.WrittenBytes / uint64(w.PowerOnHours/24)
}

// YearsLeft extrapolates the wear so far (0 if it cannot be estimated).
func (w SSDWear) YearsLeft() float64 {
	if w.UsedPercent <= 0 || w.PowerOnHours < 24*7 {
		return 0
	}
	days := float64(w.PowerOnHours) / 24
	perDay := float64(w.UsedPercent) / days
	return (100 - float64(w.UsedPercent)) / perDay / 365
}

// Partition is a partition (or a whole-disk filesystem) found on a disk.
type Partition struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	SizeBytes   uint64   `json:"sizeBytes"`
	FSType      string   `json:"fstype"` // xfs, ext4, btrfs, ntfs, ... ("" if none)
	Label       string   `json:"label"`
	Mountpoints []string `json:"mountpoints"`
}

// ArrayState is the overall state of the protected array.
type ArrayState string

const (
	ArrayStopped  ArrayState = "stopped"
	ArrayStarted  ArrayState = "started"
	ArrayDegraded ArrayState = "degraded"
	ArraySyncing  ArrayState = "syncing"
)

// ParityMode tells how parity is maintained.
type ParityMode string

const (
	ParityRealtime ParityMode = "realtime" // e.g. NonRAID
	ParitySnapshot ParityMode = "snapshot" // e.g. SnapRAID (scheduled sync)
	ParityNone     ParityMode = "none"
	ParityMirror   ParityMode = "mirror" // no parity: every data disk is a mirror
)

// ArrayStatus summarizes the array.
type ArrayStatus struct {
	State       ArrayState `json:"state"`
	ParityMode  ParityMode `json:"parityMode"`
	Protected   bool       `json:"protected"`
	SizeBytes   uint64     `json:"sizeBytes"` // usable capacity (data disks)
	UsedBytes   uint64     `json:"usedBytes"`
	ParityDisks int        `json:"parityDisks"`
	DataDisks   int        `json:"dataDisks"`
	// Snapshot describes snapshot parity (SnapRAID): what is protected as of
	// the last sync. Nil for realtime parity or when unknown.
	Snapshot *SnapshotInfo `json:"snapshot"`
	// StoppedByUser: the array is stopped on purpose, not by a failure.
	StoppedByUser bool `json:"stoppedByUser"`
	// Problems are human-readable reasons the array is not fully healthy
	// (missing disks, refusal to start, SnapRAID warnings).
	Problems []string `json:"problems"`
	// RebuildPending lists replaced slots still to be rebuilt from parity.
	RebuildPending []string `json:"rebuildPending,omitempty"`
	// Cache is the SSD cache pool (nil: none configured).
	Cache *CacheStatus `json:"cache,omitempty"`
	// Mirrors are the Synology disks (one per data slot): mirrored or not.
	Mirrors []MirrorStatus `json:"mirrors,omitempty"`
}

// States of a mirror.
const (
	MirrorNone     = "none"     // a single disk, a second one can be added
	MirrorOK       = "ok"       // both disks hold everything
	MirrorChecking = "checking" // both do, being compared (after a power cut)
	MirrorCopying  = "copying"  // the second disk is still being filled
	MirrorDegraded = "degraded" // one disk is missing or left out
	MirrorStopped  = "stopped"
)

// MirrorStatus is a Synology disk used as it is and its second disk —
// docs/ko/design-migration.md §5.1.
type MirrorStatus struct {
	Slot        string `json:"slot"`
	State       string `json:"state"`
	Percent     int    `json:"percent"`     // copying, checking
	SecondsLeft int64  `json:"secondsLeft"` // 0: unknown
	// Rejoin is the id of a connected disk that was left out of the mirror.
	Rejoin string `json:"rejoin,omitempty"`
	// SizeBytes: a new second disk must be at least this big.
	SizeBytes uint64 `json:"sizeBytes"`
}

// CacheStatus describes the SSD cache pool.
type CacheStatus struct {
	Mounted    bool     `json:"mounted"`
	Mount      string   `json:"mount"`
	Filesystem string   `json:"filesystem"`
	Devices    []string `json:"devices"`
	SizeBytes  uint64   `json:"sizeBytes"`
	UsedBytes  uint64   `json:"usedBytes"`
}

// SnapshotInfo is the state of snapshot parity — design-snapraid-backend.md §5.
type SnapshotInfo struct {
	LastSync       *time.Time `json:"lastSync"`       // last successful sync or scrub that saved state
	CheckedAt      *time.Time `json:"checkedAt"`      // when status/diff below were read
	PendingChanges int        `json:"pendingChanges"` // files changed since the last sync
	// ChangesUnavailable explains why PendingChanges could not be determined
	// (e.g. a data disk is missing, so `snapraid diff` cannot run).
	ChangesUnavailable string   `json:"changesUnavailable,omitempty"`
	Added              int      `json:"added"`
	Removed            int      `json:"removed"`
	Updated            int      `json:"updated"`
	Moved              int      `json:"moved"`
	NeverScrubbedPct   int      `json:"neverScrubbedPct"` // share of the array never scrubbed
	OldestScrubDays    int      `json:"oldestScrubDays"`
	Errors             int      `json:"errors"`         // blocks needing `fix`
	SyncInProgress     bool     `json:"syncInProgress"` // interrupted sync to resume
	Warnings           []string `json:"warnings"`       // SnapRAID's own alarms
}

// Backend is implemented by every storage technology.
type Backend interface {
	// Name identifies the backend, e.g. "mock" or "snapraid".
	Name() string
	Disks(ctx context.Context) ([]Disk, error)
	Array(ctx context.Context) (ArrayStatus, error)
}

// Summarize derives capacity and protection numbers from a disk list.
// Backends can use it so the math lives in one place.
func Summarize(disks []Disk, state ArrayState, mode ParityMode) ArrayStatus {
	s := ArrayStatus{State: state, ParityMode: mode}
	for _, d := range disks {
		switch d.Role {
		case RoleData:
			s.DataDisks++
			s.SizeBytes += d.SizeBytes
			s.UsedBytes += d.UsedBytes
		case RoleParity:
			s.ParityDisks++
		}
	}
	s.Protected = s.ParityDisks > 0 && mode != ParityNone &&
		(state == ArrayStarted || state == ArraySyncing)
	return s
}

// Clone returns a deep copy, so callers cannot change a backend's cached
// state through pointers or slices.
func (d Disk) Clone() Disk {
	if d.TempC != nil {
		t := *d.TempC
		d.TempC = &t
	}
	d.Warnings = slices.Clone(d.Warnings)
	if d.Partitions != nil {
		parts := make([]Partition, len(d.Partitions))
		for i, p := range d.Partitions {
			p.Mountpoints = slices.Clone(p.Mountpoints)
			parts[i] = p
		}
		d.Partitions = parts
	}
	return d
}

// Settings is how the array behaves, as the settings page edits it
// (docs/ko/design-settings.md §7). Values are effective ones (defaults
// filled in); saving a default value stores nothing, so the default can
// change later.
type Settings struct {
	Sync               string `json:"sync"`  // cron or "off"
	Scrub              string `json:"scrub"` // cron or "off"
	ScrubPercent       int    `json:"scrubPercent"`
	ScrubOlderThanDays int    `json:"scrubOlderThanDays"`
	MaxDeleted         int    `json:"maxDeleted"` // sync guard
	Autostart          bool   `json:"autostart"`
	CreatePolicy       string `json:"createPolicy"`
	MinFree            string `json:"minFree"`
	Filesystem         string `json:"filesystem"` // for newly formatted data disks
	SpindownMinutes    int    `json:"spindownMinutes"`
}

// SettingsStore is a backend whose behaviour can be edited.
type SettingsStore interface {
	Settings() Settings
	// SaveSettings validates, saves to the boot USB and restarts the daemon.
	SaveSettings(s Settings) error
}

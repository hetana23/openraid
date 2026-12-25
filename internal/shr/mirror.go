package shr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

// Two-disk SHR (a mirror) — docs/ko/design-migration.md §5.1.
//
// Writing past the RAID to one side only, as with one disk, would leave two
// different halves that both look fine to DSM. So the RAID is assembled here,
// and the volume is mapped on top of it.

const byID = "/dev/disk/by-id/"

// member is the RAID data on one disk's partition.
type member struct {
	path          string
	uuid, level   string
	devices       int
	events, state string
	start         int64 // where the volume begins, in sectors (0: old format)
	copying       bool  // not yet a full copy
	copied        int64 // sectors, while copying
}

var (
	mdField = regexp.MustCompile(`(?m)^\s*(Array UUID|Raid Level|Raid Devices|Events|Array State|Data Offset|Recovery Offset) : (\S+)`)
)

func parseMember(examine string) member {
	var m member
	for _, f := range mdField.FindAllStringSubmatch(examine, -1) {
		switch f[1] {
		case "Array UUID":
			m.uuid = f[2]
		case "Raid Level":
			m.level = f[2]
		case "Raid Devices":
			m.devices, _ = strconv.Atoi(f[2])
		case "Events":
			m.events = f[2]
		case "Array State":
			m.state = f[2]
		case "Data Offset":
			m.start, _ = strconv.ParseInt(f[2], 10, 64)
		case "Recovery Offset":
			m.copying = true
			m.copied, _ = strconv.ParseInt(f[2], 10, 64)
		}
	}
	return m
}

func (t *trial) member(ctx context.Context, path string) (member, error) {
	ex, err := t.cmd(ctx, "mdadm", "--examine", path)
	if err != nil {
		return member{}, fmt.Errorf("RAID 정보를 읽지 못했습니다: %w", err)
	}
	m := parseMember(ex)
	m.path = path
	return m, nil
}

// Members returns d, and the other disk when d is one of a two-disk mirror.
// Anything that is not a healthy one- or two-disk SHR is an error.
func Members(ctx context.Context, run sysexec.Runner, d storage.Disk, all []storage.Disk) ([]storage.Disk, error) {
	t := &trial{run: run}
	part, err := DataPartition(d)
	if err != nil {
		return nil, err
	}
	m, err := t.member(ctx, part.Path)
	if err != nil {
		return nil, err
	}
	if m.level != "raid1" || m.devices < 1 || m.devices > 2 {
		return nil, errManyDisks
	}
	if m.devices == 1 {
		return []storage.Disk{d}, nil
	}
	if m.start == 0 || m.uuid == "" {
		return nil, errors.New("오래된 방식의 디스크 2개 묶음은 이어 쓸 수 없습니다. 파일 가져오기로 복사하세요")
	}
	for _, o := range all {
		p, err := DataPartition(o)
		if o.ID == d.ID || err != nil {
			continue
		}
		n, err := t.member(ctx, p.Path)
		if err != nil || n.uuid != m.uuid {
			continue
		}
		if m.copying || n.copying || m.events != n.events || m.state != "AA" || n.state != "AA" {
			return nil, fmt.Errorf("%s 와 %s 의 내용이 서로 다릅니다. 시놀로지에서 복구를 끝내고 정상적으로 종료한 뒤 다시 하세요", d.Name, o.Name)
		}
		return []storage.Disk{d, o}, nil
	}
	return nil, errors.New("디스크 2개를 묶은 볼륨인데 하나만 보입니다. 다른 디스크도 연결하세요")
}

var errManyDisks = errors.New("디스크 여러 개를 묶은 볼륨입니다. 이 디스크를 그대로 둔 채 파일 가져오기로 복사하세요")

// RAIDDevice is the mirror below Device(slot). Fixed numbers, away from the
// ones mdadm picks itself, so that its state is easy to find.
func RAIDDevice(slot string) string {
	n, _ := strconv.Atoi(strings.TrimPrefix(slot, "disk"))
	return fmt.Sprintf("/dev/md%d", 200+n)
}

// copySpeed is what copying to the second disk gets at least, in KB/s. The
// kernel's own 1000 would take months for a big disk that something uses all
// the time, such as a recording; until it is done nothing is protected.
const copySpeed = "50000"

func setCopySpeed(slot string) {
	p := "/sys/block/" + filepath.Base(RAIDDevice(slot)) + "/md/sync_speed_min"
	if err := os.WriteFile(p, []byte(copySpeed), 0o644); err != nil {
		slog.Warn("mirror copy speed", "slot", slot, "err", err)
	}
}

// raidState is the kernel's word for the mirror ("": there is none).
func raidState(slot string) string {
	b, _ := os.ReadFile("/sys/block/" + filepath.Base(RAIDDevice(slot)) + "/md/array_state")
	return strings.TrimSpace(string(b))
}

func raidUp(slot string) bool {
	s := raidState(slot)
	return s != "" && s != "clear"
}

// OpenMirror is Open for a mirror. disks are the ones that are there: one is
// enough. A disk that missed writes is left out by the kernel, never copied
// over without the user asking (Join).
func OpenMirror(ctx context.Context, run sysexec.Runner, disks []storage.Disk, slot string, full bool, report func(storage.Progress)) error {
	if _, err := os.Stat(Device(slot)); err == nil {
		return nil // the daemon restarted
	}
	t := &trial{run: run, report: report}
	md, err := t.assemble(ctx, slot, disks)
	if err != nil {
		return err
	}
	setCopySpeed(slot)
	// Or an unfinished copy waits until somebody writes a file.
	if raidState(slot) == "read-auto" {
		if _, err := t.cmd(ctx, "mdadm", "--readwrite", md); err != nil {
			slog.Warn("mirror", "slot", slot, "err", err)
		}
	}
	if err := t.open(ctx, slot, full, func(quiet context.Context) (string, string, error) {
		v, err := t.volumeAt(ctx, quiet, md, filepath.Base(md), 0)
		if err != nil {
			return "", "", err
		}
		return t.table(ctx, md, v)
	}); err != nil {
		return errors.Join(err, Close(context.WithoutCancel(ctx), run, slot))
	}
	return nil
}

func (t *trial) assemble(ctx context.Context, slot string, disks []storage.Disk) (string, error) {
	md := RAIDDevice(slot)
	if raidUp(slot) { // Join has just made it, or a start failed after this
		return md, nil
	}
	var parts []string
	var uuid string
	for _, d := range disks {
		m, ok := t.half(ctx, d, uuid)
		if !ok {
			continue // a new disk that was not joined yet
		}
		if m.level != "raid1" || m.devices > 2 {
			return "", errManyDisks
		}
		if m.copying {
			slog.Info("mirror copy goes on", "slot", slot, "disk", d.Name, "copiedMB", m.copied/2048)
		}
		uuid = m.uuid
		parts = append(parts, m.path)
	}
	if len(parts) == 0 {
		return "", errors.New("이어 쓸 수 있는 디스크가 없습니다")
	}
	if _, err := t.cmd(ctx, "mdadm", append([]string{"--assemble", "--run", md}, parts...)...); err != nil {
		return "", err
	}
	_, _ = t.cmd(ctx, "udevadm", "settle")
	return md, nil
}

// half finds the RAID data on a disk, of the given array or ("") any. It asks
// the disk itself: what udev knows is old right after a disk was joined.
func (t *trial) half(ctx context.Context, d storage.Disk, uuid string) (member, bool) {
	for _, p := range d.Partitions {
		if n, _ := strconv.Atoi(partNum.FindString(p.Name)); n < 3 || p.Name == d.Name {
			continue
		}
		if m, err := t.member(ctx, p.Path); err == nil && m.uuid != "" && (uuid == "" || m.uuid == uuid) {
			return m, true
		}
	}
	return member{}, false
}

// Join makes target the second half of the mirror: of a one-disk SHR, or in
// place of a lost disk. source has the files. target is erased unless it is
// the same mirror's old half. The files are then copied in the background by
// the kernel. grown tells whether the RAID on source counts two disks now.
func Join(ctx context.Context, run sysexec.Runner, slot string, source, target storage.Disk, report func(storage.Progress)) (grown bool, err error) {
	t := &trial{run: run, report: report}
	m, ok := t.half(ctx, source, "")
	if !ok {
		return false, fmt.Errorf("%s 의 RAID 정보를 읽지 못했습니다", source.Name)
	}
	grown = m.devices == 2
	if m.level != "raid1" || m.devices > 2 || m.start == 0 {
		return grown, errManyDisks
	}
	n := partNum.FindString(m.path)
	to := byID + target.ID + "-part" + n

	// The same mirror's old half keeps its partitions.
	if o, ok := t.half(ctx, target, m.uuid); !ok || partNum.FindString(o.path) != n {
		if a, b := sectorSize(source), sectorSize(target); a != b {
			return grown, fmt.Errorf("디스크의 섹터 크기가 다릅니다 (%d, %d)", a, b)
		}
		if err := t.copyPartitions(ctx, source, target, to); err != nil {
			return grown, err
		}
	}
	md := RAIDDevice(slot)
	if !raidUp(slot) {
		if md, err = t.assemble(ctx, slot, []storage.Disk{source}); err != nil {
			return grown, err
		}
	}
	// A broken or unplugged half still holds its place.
	_, _ = t.cmd(ctx, "mdadm", md, "--fail", "detached")
	_, _ = t.cmd(ctx, "mdadm", md, "--remove", "failed")
	_, _ = t.cmd(ctx, "mdadm", md, "--remove", "detached")
	args := []string{md, "--add", to}
	if !grown {
		args = []string{"--grow", md, "--raid-devices=2", "--add", to}
	}
	if _, err = t.cmd(ctx, "mdadm", args...); err != nil {
		if now, e := t.member(context.WithoutCancel(ctx), m.path); e == nil {
			grown = now.devices == 2
		}
		return grown, fmt.Errorf("디스크를 묶지 못했습니다: %w", err)
	}
	setCopySpeed(slot)
	t.say("%s 로 복사를 시작했습니다. 복사하는 동안에도 쓸 수 있습니다", target.Name)
	return true, nil
}

// sysBlock is where the kernel describes disks.
var sysBlock = "/sys/block/"

func sysNumber(parts ...string) uint64 {
	b, _ := os.ReadFile(sysBlock + filepath.Join(parts...))
	n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func sectorSize(d storage.Disk) uint64 {
	return sysNumber(filepath.Base(d.Device), "queue/logical_block_size")
}

// extent is where a partition lies, in 512-byte units.
type extent struct {
	num         string
	start, size uint64
}

func extents(d storage.Disk) []extent {
	var out []extent
	for _, p := range d.Partitions {
		e := extent{num: partNum.FindString(p.Name)}
		e.start, e.size = sysNumber(filepath.Base(d.Device), p.Name, "start"), sysNumber(filepath.Base(d.Device), p.Name, "size")
		if e.num != "" && p.Name != d.Name && e.size > 2 { // 2: an extended partition
			out = append(out, e)
		}
	}
	return out
}

// NeededBytes is how big a second disk for d must be: DSM uses only part of
// the bigger one of two disks.
func NeededBytes(d storage.Disk) uint64 {
	var end uint64
	for _, e := range extents(d) {
		end = max(end, e.start+e.size)
	}
	if end == 0 {
		return d.SizeBytes
	}
	return min((end+2048)*512, d.SizeBytes) // the partition table's copy at the end
}

// copyPartitions erases target and gives it the partitions of source, DSM's
// own (empty) ones included, so that DSM can use them later.
func (t *trial) copyPartitions(ctx context.Context, source, target storage.Disk, wait string) error {
	dst, unit := byID+target.ID, sectorSize(source)/512
	parts := extents(source)
	if unit == 0 || len(parts) == 0 {
		return fmt.Errorf("%s 의 파티션을 읽지 못했습니다", source.Name)
	}
	for _, p := range target.Partitions { // or old RAID data shows up again
		if n := partNum.FindString(p.Name); n != "" && p.Name != target.Name {
			if _, err := t.cmd(ctx, "wipefs", "--all", dst+"-part"+n); err != nil {
				return err
			}
		}
	}
	table := []string{"--set-alignment=1"}
	for _, e := range parts {
		table = append(table, fmt.Sprintf("--new=%s:%d:%d", e.num, e.start/unit, (e.start+e.size)/unit-1), "--typecode="+e.num+":fd00")
	}
	for _, c := range [][]string{
		{"wipefs", "--all", dst},
		{"sgdisk", "--zap-all", dst},
		append(append([]string{"sgdisk"}, table...), dst),
		{"udevadm", "settle"},
		{"udevadm", "wait", "--timeout=20", wait},
	} {
		if _, err := t.cmd(ctx, c[0], c[1:]...); err != nil {
			return err
		}
	}
	for _, e := range parts {
		if _, err := t.cmd(ctx, "wipefs", "--all", dst+"-part"+e.num); err != nil {
			return err
		}
	}
	return nil
}

// MirrorState reads the state of a slot's mirror from the kernel; it does not
// touch the disks. active are the disks (sdb) in it, copying ones included.
func MirrorState(slot string) (s storage.MirrorStatus, active []string) {
	return mirrorState("/sys/block/"+filepath.Base(RAIDDevice(slot))+"/md", slot)
}

func mirrorState(dir, slot string) (s storage.MirrorStatus, active []string) {
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}
	s = storage.MirrorStatus{Slot: slot, State: storage.MirrorStopped}
	if a := read("array_state"); a == "" || a == "clear" || a == "inactive" {
		return s, nil
	}
	full := 0
	devs, _ := filepath.Glob(filepath.Join(dir, "dev-*"))
	for _, d := range devs {
		b, err := os.ReadFile(filepath.Join(d, "state"))
		st := string(b)
		if err != nil || strings.Contains(st, "faulty") {
			continue
		}
		// The kernel notices an unplugged disk only when it uses it.
		if _, err := os.Stat(filepath.Join(d, "block")); err != nil {
			continue
		}
		if strings.Contains(st, "in_sync") {
			full++
		}
		part := strings.TrimPrefix(filepath.Base(d), "dev-")
		active = append(active, parentDisk(part))
	}
	switch {
	case full >= 2:
		s.State = storage.MirrorOK
		if a := read("sync_action"); a == "resync" || a == "check" || a == "repair" {
			s.State = storage.MirrorChecking
		}
	case len(active) >= 2:
		s.State = storage.MirrorCopying
	default:
		s.State = storage.MirrorDegraded
	}
	if s.State == storage.MirrorCopying || s.State == storage.MirrorChecking {
		var done, total, speed int64
		if n, _ := fmt.Sscanf(read("sync_completed"), "%d / %d", &done, &total); n == 2 && total > 0 {
			s.Percent = int(done * 100 / total)
			if fmt.Sscanf(read("sync_speed"), "%d", &speed); speed > 0 { //nolint:errcheck
				s.SecondsLeft = (total - done) / 2 / speed
			}
		}
	}
	return s, active
}

// parentDisk: sdb5 → sdb, nvme0n1p5 → nvme0n1.
func parentDisk(part string) string {
	base := strings.TrimRight(part, "0123456789")
	if b, ok := strings.CutSuffix(base, "p"); ok && b != "" && b[len(b)-1] >= '0' && b[len(b)-1] <= '9' {
		return b
	}
	return base
}

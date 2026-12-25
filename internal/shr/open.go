package shr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

// Device is the volume of the Synology disk in an array slot, once open.
func Device(slot string) string { return "/dev/mapper/openraid-" + slot }

// Open makes the disk's volume available for reading and writing at
// Device(slot). It maps just the filesystem: the RAID and LVM data around it
// and the DSM system stay as they are, so DSM can still start from the disk.
// On btrfs, flags that Linux refuses are cleared on the disk; full also looks
// at every file (the first time).
func Open(ctx context.Context, run sysexec.Runner, d storage.Disk, slot string, full bool, report func(storage.Progress)) (err error) {
	if _, err := os.Stat(Device(slot)); err == nil {
		return nil // the daemon restarted
	}
	part, err := DataPartition(d)
	if err != nil {
		return err
	}
	t := &trial{run: run, report: report}
	return t.open(ctx, slot, full, func(quiet context.Context) (string, string, error) {
		v, err := t.volume(ctx, quiet, part)
		if err != nil {
			return "", "", err
		}
		if v.members > 1 {
			return "", "", errManyDisks
		}
		return t.table(ctx, part.Path, v)
	})
}

// open maps the volume that find sees.
func (t *trial) open(ctx context.Context, slot string, full bool, find func(quiet context.Context) (table, fsType string, err error)) (err error) {
	quiet := context.WithoutCancel(ctx)
	table, fsType, err := find(quiet)
	for i := len(t.undo) - 1; i >= 0; i-- { // the read-only view is not needed any more
		t.undo[i]()
	}
	t.undo = nil
	if err != nil {
		return err
	}
	if _, err := t.cmd(ctx, "dmsetup", "create", "--concise", "openraid-"+slot+",,,rw,"+table); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = Close(quiet, t.run, slot)
		}
	}()
	_, _ = t.cmd(ctx, "udevadm", "settle")
	if fsType != "btrfs" {
		return nil
	}
	f, err := os.OpenFile(Device(slot), os.O_RDWR|unix.O_EXCL, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	found, err := CheckFlags(f)
	if err != nil {
		return fmt.Errorf("btrfs 를 읽지 못했습니다: %w", err)
	}
	if found.Roots == 0 && !full {
		return nil
	}
	if found.Dirty {
		return errors.New("디스크가 정상적으로 꺼지지 않았습니다. 헤놀로지로 켜서 정상적으로 종료한 뒤 다시 하세요")
	}
	fixed, err := ClearFlags(f)
	if err != nil {
		return fmt.Errorf("btrfs 를 읽지 못했습니다: %w", err)
	}
	t.say("시놀로지 전용 표시를 지웠습니다: 볼륨·공유 폴더 %d개, 파일·폴더 %d개", fixed.Roots, fixed.Inodes)
	return f.Sync()
}

// Close removes the device (and the mirror below it) again (after unmounting).
func Close(ctx context.Context, run sysexec.Runner, slot string) error {
	t := &trial{run: run}
	if _, err := os.Stat(Device(slot)); err == nil {
		if _, err := t.cmd(ctx, "dmsetup", "remove", "--retry", "openraid-"+slot); err != nil {
			return err
		}
	}
	if raidUp(slot) {
		_, _ = t.cmd(ctx, "udevadm", "settle") // it looks at the device once more
		_, err := t.cmd(ctx, "mdadm", "--stop", RAIDDevice(slot))
		return err
	}
	return nil
}

// table is the device-mapper table of the volume, directly on dev.
func (t *trial) table(ctx context.Context, dev string, v synoVolume) (table, fsType string, err error) {
	if v.dev == v.loop {
		n, err := deviceSize(v.loop)
		return fmt.Sprintf("0 %d linear %s %d", n/512, dev, v.start), v.fsType, err
	}
	var st unix.Stat_t
	if err := unix.Stat(v.loop, &st); err != nil {
		return "", "", err
	}
	out, err := t.cmd(ctx, "dmsetup", "table", v.dev)
	if err != nil {
		return "", "", err
	}
	table, err = rebase(out, fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)), dev, v.start)
	return table, v.fsType, err
}

// rebase moves an LVM volume's table from the loop device to the partition.
func rebase(table, from, to string, start int64) (string, error) {
	var out []string
	for l := range strings.Lines(strings.TrimSpace(table)) {
		var at, n, off int64
		var dev string
		if c, err := fmt.Sscanf(l, "%d %d linear %s %d", &at, &n, &dev, &off); c != 4 || err != nil || dev != from {
			return "", fmt.Errorf("이 볼륨 구성은 아직 지원하지 않습니다 (%s)", strings.TrimSpace(l))
		}
		out = append(out, fmt.Sprintf("%d %d linear %s %d", at, n, to, off+start))
	}
	if len(out) == 0 {
		return "", errors.New("볼륨을 찾지 못했습니다")
	}
	return strings.Join(out, ","), nil
}

// MountOptions shows the DSM user's files as the share user's (nobody), and
// stores new files as the DSM user's. Nothing on the disk is changed for it.
func MountOptions(owner int) string {
	if owner == 0 {
		return ""
	}
	const nobody = 65534
	return fmt.Sprintf(",X-mount.idmap=u:0:0:%d u:%d:%d:1 u:%d:%d:%d u:%d:%d:1 u:65535:65535:4294901760 g:0:0:4294967295",
		owner, owner, nobody, owner+1, owner+1, nobody-owner-1, nobody, owner)
}

// OpenFolders lets the share user create files in the DSM shared folders at
// the top of the volume (root's, and only DSM's own permissions allow it).
func OpenFolders(dir string) error {
	top, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range top {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "@") || strings.HasPrefix(e.Name(), "#") {
			continue
		}
		p := dir + "/" + e.Name()
		var st unix.Stat_t
		if err := unix.Stat(p, &st); err != nil {
			return err
		}
		if st.Ino != 256 || st.Uid != 0 || st.Mode&0o020 != 0 { // 256: a subvolume
			continue
		}
		if err := errors.Join(os.Chown(p, -1, 100), os.Chmod(p, 0o775)); err != nil {
			return err
		}
	}
	return nil
}

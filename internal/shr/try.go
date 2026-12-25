package shr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

const (
	workDir = "/run/openraid/shr"
	dmName  = "frshrtry"
	// Everything written during the trial lands here, in RAM.
	overlayBytes = 1 << 30
)

var (
	partNum = regexp.MustCompile(`(\d+)$`)
	vgName  = regexp.MustCompile(`^[A-Za-z0-9+_.-]+$`)
)

// DataPartition returns the partition with the files of a Synology disk
// (1 and 2 are the DSM system and its swap).
func DataPartition(d storage.Disk) (storage.Partition, error) {
	var found []storage.Partition
	for _, p := range d.Partitions {
		n, _ := strconv.Atoi(partNum.FindString(p.Name))
		if p.FSType == "linux_raid_member" && n >= 3 && p.Name != d.Name {
			found = append(found, p)
		}
		if len(p.Mountpoints) > 0 {
			return storage.Partition{}, fmt.Errorf("%s: 사용 중인 디스크입니다", d.Name)
		}
	}
	switch {
	case d.System || d.Role != storage.RoleUnassigned:
		return storage.Partition{}, fmt.Errorf("%s: 사용 중인 디스크입니다", d.Name)
	case len(found) == 0:
		return storage.Partition{}, fmt.Errorf("%s: 시놀로지 데이터가 없습니다", d.Name)
	case len(found) > 1:
		return storage.Partition{}, errors.New("데이터가 여러 부분으로 나뉜 SHR 은 아직 지원하지 않습니다")
	}
	return found[0], nil
}

type trial struct {
	run    sysexec.Runner
	report func(storage.Progress)
	undo   []func()
}

func (t *trial) say(format string, a ...any) {
	m := fmt.Sprintf(format, a...)
	t.report(storage.Progress{Indefinite: true, Message: m, LogLine: m})
}

func (t *trial) cmd(ctx context.Context, name string, args ...string) (string, error) {
	r, err := t.run(ctx, name, args...)
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("%s: %s", name, strings.TrimSpace(string(r.Output)))
	}
	return r.Text(), nil
}

// Try opens the disk's volume, reads some files, then tries writing. The disk
// itself is attached read-only: all writes go to an overlay in RAM that is
// thrown away at the end. It returns the DSM user most files belong to
// (0: none).
func Try(ctx context.Context, run sysexec.Runner, d storage.Disk, report func(storage.Progress)) (owner int, err error) {
	t := &trial{run: run, report: report}
	began := time.Now()
	quiet := context.WithoutCancel(ctx)
	defer func() {
		if err != nil {
			t.kernelLog(quiet, began)
		}
		for i := len(t.undo) - 1; i >= 0; i-- {
			t.undo[i]()
		}
	}()
	part, err := DataPartition(d)
	if err != nil {
		return 0, err
	}

	// 1. and 2. Find the volume, read-only.
	v, err := t.volume(ctx, quiet, part)
	if err != nil {
		return 0, err
	}
	dev, fsType := v.dev, v.fsType

	// 3. The overlay.
	over, err := t.overlay(ctx, quiet, dev, workDir, dmName, overlayBytes)
	if err != nil {
		return 0, err
	}
	canWrite := true
	if fsType == "btrfs" {
		f, err := os.OpenFile(over, os.O_RDWR, 0)
		if err != nil {
			return 0, err
		}
		fixed, err := ClearFlags(noSync{f, f})
		if e := errors.Join(f.Sync(), f.Close()); err == nil {
			err = e
		}
		t.say("메모리에서 지운 시놀로지 전용 표시: 볼륨·공유 폴더 %d개, 파일·폴더 %d개 (%s)", fixed.Roots, fixed.Inodes, fixed.Compat)
		if err != nil {
			return 0, fmt.Errorf("btrfs 를 읽지 못했습니다: %w", err)
		}
		canWrite = !fixed.Dirty
	}

	// 4. Read.
	mnt := filepath.Join(workDir, "mnt")
	if err := os.MkdirAll(mnt, 0o700); err != nil {
		return 0, err
	}
	opts := map[string]string{"btrfs": "rescue=nologreplay", "ext4": "noload"}[fsType]
	if err := t.mount(over, mnt, fsType, syscall.MS_RDONLY, opts); err != nil {
		return 0, fmt.Errorf("볼륨을 열지 못했습니다: %w", err)
	}
	folders, files, owner, bad := sample(ctx, mnt)
	var st syscall.Statfs_t
	_ = syscall.Statfs(mnt, &st)
	t.say("읽기 성공: 폴더 %d개 (%s), 사용량 %.1f TB", len(folders), strings.Join(folders[:min(len(folders), 8)], ", "),
		float64((st.Blocks-st.Bfree)*uint64(st.Bsize))/1e12)
	if err := unmount(mnt); err != nil {
		return 0, err
	}
	if bad != nil {
		return 0, fmt.Errorf("파일을 읽다가 오류가 났습니다: %w", bad)
	}
	t.say("파일 %d개를 읽어 봤고 오류가 없습니다", files)

	// 5. Write, into the overlay only.
	if !canWrite {
		return 0, errors.New("읽기는 됩니다. 쓰기 시험은 헤놀로지에서 정상적으로 종료한 뒤에 할 수 있습니다")
	}
	if err := t.mount(over, mnt, fsType, syscall.MS_NOATIME, ""); err != nil {
		return 0, fmt.Errorf("읽기는 되지만 쓰기용으로 열리지 않습니다: %w", err)
	}
	werr := writeTest(mnt, folders)
	if err := unmount(mnt); err != nil {
		return 0, err
	}
	if werr != nil {
		return 0, fmt.Errorf("읽기는 되지만 쓰기가 되지 않습니다: %w", werr)
	}
	// The overlay must not have overflowed: it would hide write errors.
	if s, err := t.cmd(ctx, "dmsetup", "status", dmName); err != nil || strings.Contains(s, "Invalid") || strings.Contains(s, "Overflow") {
		return 0, fmt.Errorf("쓰기 시험에 쓴 메모리가 부족했습니다 (%s)", s)
	}
	m := "읽기와 쓰기 시험에 성공했습니다. 원본 디스크는 바뀌지 않았습니다"
	report(storage.Progress{Percent: 100, Message: m, LogLine: m})
	return owner, nil
}

// synoVolume is the filesystem on a Synology disk, opened read-only.
type synoVolume struct {
	dev, fsType string
	loop        string // the RAID's data, below dev
	start       int64  // where that begins on the partition, in sectors
	members     int    // disks in the mirror
}

// volume skips the RAID layer: on a mirror (a one-disk SHR is one) the data
// starts at a fixed offset. A read-only loop device cannot write at all.
func (t *trial) volume(ctx, quiet context.Context, part storage.Partition) (synoVolume, error) {
	m, err := t.member(ctx, part.Path)
	if err != nil {
		return synoVolume{}, err
	}
	if m.level != "raid1" || m.devices < 1 || m.devices > 2 || m.copying {
		return synoVolume{}, errManyDisks
	}
	if m.devices == 2 {
		t.say("디스크 2개를 묶은 볼륨입니다. 두 디스크의 내용이 같으므로 %s 로 시험합니다", part.Name)
	}
	v, err := t.volumeAt(ctx, quiet, part.Path, part.Name, m.start)
	v.members = m.devices
	return v, err
}

// volumeAt finds the volume whose data begins at start on dev.
func (t *trial) volumeAt(ctx, quiet context.Context, dev, name string, start int64) (v synoVolume, err error) {
	v.start = start
	if v.loop, err = t.loop(ctx, quiet, "-r", "-o", strconv.FormatInt(start*512, 10), dev); err != nil {
		return synoVolume{}, err
	}
	t.say("%s 을 읽기 전용으로 연결했습니다", name)
	v.dev = v.loop
	v.fsType, _ = t.cmd(ctx, "blkid", "-p", "-o", "value", "-s", "TYPE", v.loop)
	if v.fsType == "LVM2_member" {
		if v.dev, v.fsType, err = t.lvm(ctx, quiet, v.loop); err != nil {
			return synoVolume{}, err
		}
	}
	if v.fsType == "crypto_LUKS" {
		return synoVolume{}, errors.New("암호화된 볼륨입니다. 시놀로지에서 암호화하지 않은 볼륨으로 옮긴 뒤 하세요")
	}
	if v.fsType != "btrfs" && v.fsType != "ext4" {
		return synoVolume{}, fmt.Errorf("볼륨의 파일시스템(%q)을 알 수 없습니다", v.fsType)
	}
	t.say("볼륨을 찾았습니다 (%s)", v.fsType)
	return v, nil
}

func (t *trial) loop(ctx, quiet context.Context, args ...string) (string, error) {
	dev, err := t.cmd(ctx, "losetup", append([]string{"-f", "--show"}, args...)...)
	if err != nil {
		return "", err
	}
	t.cleanup(quiet, "losetup", "-d", dev)
	return dev, nil
}

func (t *trial) cleanup(ctx context.Context, name string, args ...string) {
	t.undo = append(t.undo, func() {
		if _, err := t.cmd(ctx, name, args...); err != nil {
			slog.Warn("shr trial cleanup", "cmd", name, "err", err)
		}
	})
}

// lvm activates the volume group on the loop device, read-only, and finds
// the volume with a filesystem.
func (t *trial) lvm(ctx, quiet context.Context, loop string) (dev, fsType string, err error) {
	cfg := fmt.Sprintf(`devices { use_devicesfile = 0 filter = [ "a|^%s$|", "r|.*|" ] } global { metadata_read_only = 1 }`, loop)
	vg, err := t.cmd(ctx, "pvs", "--noheadings", "-o", "vg_name", "--config", cfg, loop)
	if err != nil {
		return "", "", err
	}
	if vg = strings.TrimSpace(vg); !vgName.MatchString(vg) {
		return "", "", fmt.Errorf("볼륨 그룹을 찾지 못했습니다 (%q)", vg)
	}
	cfg += fmt.Sprintf(` activation { read_only_volume_list = [ "%s" ] }`, vg)
	t.cleanup(quiet, "vgchange", "-an", "--config", cfg, vg)
	if _, err := t.cmd(ctx, "vgchange", "-ay", "--config", cfg, vg); err != nil {
		return "", "", err
	}
	_, _ = t.cmd(ctx, "udevadm", "settle")
	out, err := t.cmd(ctx, "lvs", "--noheadings", "-o", "lv_path", "--config", cfg, vg)
	if err != nil {
		return "", "", err
	}
	found := 0
	for _, p := range strings.Fields(out) {
		if !strings.HasPrefix(p, "/dev/") || strings.HasSuffix(p, "/syno_vg_reserved_area") {
			continue
		}
		found++
		dev = p
	}
	// One would be left out and look lost.
	if found > 1 {
		return "", "", fmt.Errorf("볼륨이 %d개 있는 디스크는 이어 쓸 수 없습니다. 파일 가져오기로 복사하세요", found)
	}
	if fsType, _ = t.cmd(ctx, "blkid", "-p", "-o", "value", "-s", "TYPE", dev); dev == "" || fsType == "" {
		return "", "", errors.New("읽을 수 있는 볼륨(btrfs/ext4)을 찾지 못했습니다")
	}
	return dev, fsType, nil
}

func deviceSize(dev string) (int64, error) {
	f, err := os.Open(dev)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Seek(0, io.SeekEnd)
}

// overlay makes a device that reads like origin and keeps all writes in dir.
func (t *trial) overlay(ctx, quiet context.Context, origin, dir, name string, bytes int64) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cow := filepath.Join(dir, name)
	f, err := os.Create(cow)
	if err != nil {
		return "", err
	}
	defer os.Remove(cow) // the loop device keeps it until the layer is gone
	if err := errors.Join(f.Truncate(bytes), f.Close()); err != nil {
		return "", err
	}
	cowDev, err := t.cmd(ctx, "losetup", "-f", "--show", cow)
	if err != nil {
		return "", err
	}
	// Takes effect when the layer lets go of it, even if we crash before.
	defer t.cmd(quiet, "losetup", "-d", cowDev) //nolint:errcheck
	size, err := deviceSize(origin)
	if err != nil {
		return "", err
	}
	if _, err := t.cmd(ctx, "modprobe", "dm_snapshot"); err != nil {
		return "", err
	}
	if _, err := t.cmd(ctx, "dmsetup", "create", name, "--table", fmt.Sprintf("0 %d snapshot %s %s N 8", size/512, origin, cowDev)); err != nil {
		return "", err
	}
	t.cleanup(quiet, "dmsetup", "remove", "--retry", name)
	_, _ = t.cmd(ctx, "udevadm", "settle")
	return "/dev/mapper/" + name, nil
}

// noSync leaves out the waiting that only matters on the real disk.
type noSync struct {
	io.ReaderAt
	io.WriterAt
}

// Readable returns a device Linux can mount for a DSM volume: a layer over it
// takes what has to change (Synology's btrfs flags, the journal after a power
// cut). The layer lives in dir and needs room only for that; dev is never
// written to. done removes it.
func Readable(ctx context.Context, run sysexec.Runner, dev, fsType, dir, name string, report func(storage.Progress)) (out string, done func(), err error) {
	t := &trial{run: run, report: report}
	done = func() {
		for i := len(t.undo) - 1; i >= 0; i-- {
			t.undo[i]()
		}
	}
	defer func() {
		if err != nil {
			done()
		}
	}()
	out, err = t.overlay(ctx, context.WithoutCancel(ctx), dev, dir, name, 256<<30)
	if err != nil || fsType != "btrfs" {
		return out, done, err
	}
	f, err := os.OpenFile(out, os.O_RDWR, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	t.say("시놀로지 전용 표시를 확인하는 중입니다 (원본은 바꾸지 않음)")
	fixed, err := ClearFlags(noSync{f, f})
	if err != nil {
		return "", nil, fmt.Errorf("btrfs 를 읽지 못했습니다: %w", err)
	}
	if fixed.Dirty {
		t.say("정상적으로 꺼지지 않은 디스크입니다. 꺼지기 직전 30초 안에 저장한 파일은 빠질 수 있습니다")
	}
	return out, done, f.Sync()
}

func (t *trial) mount(dev, dir, fsType string, flags uintptr, opts string) error {
	if err := syscall.Mount(dev, dir, fsType, flags|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, opts); err != nil {
		return err
	}
	t.undo = append(t.undo, func() { _ = syscall.Unmount(dir, 0) }) // a second time is harmless
	return nil
}

func unmount(dir string) error {
	var err error
	for range 10 {
		if err = syscall.Unmount(dir, 0); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("unmount: %w", err)
}

// sample lists the shared folders and reads the start of a few files in each:
// btrfs checks their checksums. owner is the DSM user most entries belong to.
func sample(ctx context.Context, mnt string) (folders []string, files, owner int, bad error) {
	top, err := os.ReadDir(mnt)
	if err != nil {
		return nil, 0, 0, err
	}
	owners := map[int]int{}
	for _, e := range top {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "@") || strings.HasPrefix(e.Name(), "#") {
			continue
		}
		folders = append(folders, e.Name())
		n, seen := 0, 0
		err := filepath.WalkDir(filepath.Join(mnt, e.Name()), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if seen++; seen > 2000 || ctx.Err() != nil {
				return filepath.SkipAll
			}
			if i, err := d.Info(); err == nil {
				if uid := int(i.Sys().(*syscall.Stat_t).Uid); uid >= 1000 && uid < 65534 {
					owners[uid]++
				}
			}
			if n >= 5 || !d.Type().IsRegular() {
				return nil
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			n++
			_, err = io.Copy(io.Discard, io.LimitReader(f, 8<<20))
			return err
		})
		files += n
		if err != nil && bad == nil {
			bad = err
		}
	}
	if bad == nil {
		bad = ctx.Err()
	}
	for uid, n := range owners {
		if n > owners[owner] || n == owners[owner] && uid < owner {
			owner = uid
		}
	}
	return folders, files, owner, bad
}

// writeTest creates and removes a file at the top and in the first folder
// (a subvolume on DSM).
func writeTest(mnt string, folders []string) error {
	dirs := []string{mnt}
	if len(folders) > 0 {
		dirs = append(dirs, filepath.Join(mnt, folders[0]))
	}
	for _, d := range dirs {
		f, err := os.CreateTemp(d, ".openraid-test-")
		if err != nil {
			return err
		}
		_, err = f.Write(make([]byte, 1<<20))
		if err := errors.Join(err, f.Sync(), f.Close(), os.Remove(f.Name())); err != nil {
			return err
		}
	}
	return nil
}

// kernelLog adds the kernel's reason to the job log.
func (t *trial) kernelLog(ctx context.Context, since time.Time) {
	out, err := t.cmd(ctx, "journalctl", "-k", "-o", "cat", "--no-pager", "--since", since.Format("2006-01-02 15:04:05"), "-g", "BTRFS|EXT4|device-mapper", "-n", "12")
	if err != nil {
		return
	}
	for _, l := range strings.Split(out, "\n") {
		t.report(storage.Progress{Indefinite: true, LogLine: "커널: " + l})
	}
}

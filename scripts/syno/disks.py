"""Builds disks the way DSM lays them out, for every RAID type.

A small VM with the WSL kernel does the RAID and LVM work (it still has the
JBOD driver, which Debian's kernel has dropped) with the tools of our image:
  python3 scripts/syno/disks.py [layout...]
"""
import random, re, shutil, struct, tarfile
from common import *

KERNEL = '/mnt/c/Program Files/WSL/tools/kernel'
MOD = Path('/lib/modules') / os.uname().release

# name: (disk sizes in MB, kind of files, commands). $1.. are the disks, $V the
# finished volume, $P its filesystem image. mk <level> <n> <md> <parts...>
LAYOUTS = {
    'basic-ext4': ([1100], 'ext4', 'parts 3; mk raid1 1 2 ${1}3; put /dev/md2'),
    'basic-btrfs': ([1200], 'btrfs', 'parts 3; mk raid1 1 2 ${1}3; lvm1 vg1 /dev/md2; put /dev/vg1/volume_1'),
    'shr-1disk': ([1200], 'btrfs', 'parts 5; mk raid1 1 2 ${1}5; lvm0 vg1000 /dev/md2; put /dev/vg1000/lv'),
    'shr-2disk': ([1200, 1500], 'btrfs', 'parts 5 1100; mk raid1 2 2 ${1}5 ${2}5; lvm0 vg1000 /dev/md2; put /dev/vg1000/lv; waitall'),
    'jbod': ([500, 350, 700], 'btrfs', 'parts 3; mk linear 3 2 ${1}3 ${2}3 ${3}3; put /dev/md2'),
    'jbod-lvm-ext4': ([700, 350, 500], 'ext4', 'parts 3; mk linear 3 2 ${1}3 ${2}3 ${3}3; lvm1 vg1 /dev/md2; put /dev/vg1/volume_1'),
    'raid0': ([700, 700], 'btrfs', 'parts 3; mk raid0 2 2 ${1}3 ${2}3; put /dev/md2'),
    'raid0-uneven-old': ([400, 900], 'btrfs', 'parts 3; echo 1 > /sys/module/raid0/parameters/default_layout; mk "raid0 --layout=dangerous" 2 2 ${1}3 ${2}3; put /dev/md2'),
    'raid0-uneven-new': ([400, 900], 'ext4', 'parts 3; echo 2 > /sys/module/raid0/parameters/default_layout; mk "raid0 --layout=dangerous" 2 2 ${1}3 ${2}3; put /dev/md2'),
    # Sectors past the smallest disk are in one of two orders.
    'raid0-three-sizes': ([300, 500, 900], 'btrfs', 'parts 3; echo 2 > /sys/module/raid0/parameters/default_layout; mk "raid0 --layout=dangerous" 3 2 ${1}3 ${2}3 ${3}3; put /dev/md2'),
    'raid1': ([1200, 1200], 'btrfs', 'parts 3; mk raid1 2 2 ${1}3 ${2}3; put /dev/md2'),
    'raid5': ([700, 700, 700], 'btrfs', 'parts 3; mk raid5 3 2 ${1}3 ${2}3 ${3}3; lvm1 vg1 /dev/md2; put /dev/vg1/volume_1'),
    'raid6': ([700, 700, 700, 700], 'ext4', 'parts 3; mk raid6 4 2 ${1}3 ${2}3 ${3}3 ${4}3; put /dev/md2; waitall'),
    'raid10': ([700, 700, 700, 700], 'btrfs', 'parts 3; mk raid10 4 2 ${1}3 ${2}3 ${3}3 ${4}3; put /dev/md2'),
    'shr1-mixed': ([500, 900, 900], 'btrfs', 'parts 5 350; more 6 $2 $3; mk raid5 3 2 ${1}5 ${2}5 ${3}5; mk raid1 2 3 ${2}6 ${3}6; lvm0 vg1000 /dev/md2 /dev/md3; put /dev/vg1000/lv'),
    'shr2': ([600, 600, 1000, 1000, 1000], 'btrfs', 'parts 5 400; more 6 $3 $4 $5; mk raid6 5 2 ${1}5 ${2}5 ${3}5 ${4}5 ${5}5; mk raid1 3 3 ${3}6 ${4}6 ${5}6; lvm0 vg1000 /dev/md2 /dev/md3; put /dev/vg1000/lv; waitall'),
    'shr1-three-sizes': ([400, 700, 1000, 1000], 'ext4', 'parts 5 250; tier 6 300 $2 $3 $4; more 7 $3 $4; mk raid5 4 2 ${1}5 ${2}5 ${3}5 ${4}5; mk raid5 3 3 ${2}6 ${3}6 ${4}6; mk raid1 2 4 ${3}7 ${4}7; lvm0 vg1000 /dev/md2 /dev/md3 /dev/md4; put /dev/vg1000/lv'),
    # The RAID format of the oldest DSM versions, which has no name in it.
    'old-format': ([1100, 1100], 'ext4', 'parts 3; META=0.90; mk raid1 2 2 ${1}3 ${2}3; put /dev/md2'),
    # One damaged file: everything else must still arrive.
    'damaged-file': ([1200], 'btrfs', 'parts 3; mk raid1 1 2 ${1}3; put /dev/md2'),
    # One pool with two volumes, and one of them encrypted (DSM 7.2).
    'two-volumes': ([2100], 'btrfs', 'parts 3; mk raid1 1 2 ${1}3; pvcreate -q /dev/md2; vgcreate -q vg1 /dev/md2; lvcreate -q -y -L 900M -n volume_1 vg1; lvcreate -q -y -L 900M -n volume_2 vg1; put /dev/vg1/volume_1; put /dev/vg1/volume_2'),
    'encrypted-volume': ([1200], 'btrfs', r'parts 3; mk raid1 1 2 ${1}3; pvcreate -q /dev/md2; vgcreate -q vg1 /dev/md2; lvcreate -q -y -L 900M -n volume_1 vg1; lvcreate -q -y -L 64M -n volume_2 vg1; put /dev/vg1/volume_1; printf "LUKS\xba\xbe\x00\x01" > /dev/vg1/volume_2; dd if=/dev/zero bs=1 seek=168 count=1 of=/dev/vg1/volume_2 status=none'),
    # A second NAS with the same factory name and the same file names.
    'same-name': ([1100], 'other', 'parts 3; mk raid1 1 2 ${1}3; put /dev/md2'),
    # Switched off without shutting down: the last file is only in the journal.
    'power-cut': ([1100], 'ext4', 'parts 3; mk raid1 1 2 ${1}3; put /dev/md2; mount -t ext4 -o commit=300 /dev/md2 /mnt; mkdir /mnt/photo/last; echo "written just before the power cut" > /mnt/photo/last/note.txt; sync -f /mnt/photo/last/note.txt; echo b > /proc/sysrq-trigger'),
    # The second disk dropped out long ago and has old files.
    'stale-mirror': ([1100, 1100], 'ext4', 'parts 3; mk raid1 2 2 ${1}3 ${2}3; put /dev/md2; mdadm /dev/md2 --fail ${2}3 --remove ${2}3; mount -t ext4 /dev/md2 /mnt; echo new > /mnt/photo/changed-later.txt; umount /mnt'),
    # Switched off while DSM was adding a disk to a RAID 5.
    'expanding': ([700, 700, 700, 700], 'ext4', 'parts 3; mk raid5 3 2 ${1}3 ${2}3 ${3}3; put /dev/md2; mdadm --wait /dev/md2; echo 2000 > /proc/sys/dev/raid/speed_limit_max; echo 1000 > /proc/sys/dev/raid/speed_limit_min; mdadm /dev/md2 --add ${4}3; mdadm --grow /dev/md2 --raid-devices=4; sleep 6; cat /proc/mdstat; sync'),
}

# Every RAID type with both filesystems, with LVM (DSM 7) and without.
for _l, (_n, _mb) in {'raid1': (1, 1200), 'linear': (3, 500), 'raid0': (3, 450), 'mirror': (2, 1200), 'raid5': (4, 450), 'raid6': (5, 450), 'raid10': (4, 700)}.items():
    for _fs in ('btrfs', 'ext4'):
        for _lvm in (True, False):
            _parts = ' '.join('${%d}3' % (i + 1) for i in range(_n))
            _name = {'raid1': 'basic', 'linear': 'jbod'}.get(_l, _l)
            LAYOUTS[f"x-{_name}-{_fs}{'-lvm' if _lvm else ''}"] = ([_mb + 37 * i * (_l == 'linear') for i in range(_n)], _fs,
                f"parts 3; mk {'raid1' if _l == 'mirror' else _l} {_n} 2 {_parts}; " + ('lvm1 vg1 /dev/md2; put /dev/vg1/volume_1' if _lvm else 'put /dev/md2'))

INIT = r'''#!/bin/bash
export PATH=/usr/sbin:/usr/bin:/sbin:/bin MDADM_NO_UDEV=1 DM_DISABLE_UDEV=1 LC_ALL=C.UTF-8
mount -t proc p /proc; mount -t sysfs s /sys; mount -t devtmpfs d /dev; mkdir -p /run /tmp; mount -t tmpfs t /run
exec >/dev/ttyS0 2>&1
for m in raid1 raid0 raid10 raid456 linear; do modprobe $m; done
for i in $(seq 100); do [ $(ls -d /sys/block/sd* 2>/dev/null | wc -l) = DISKS ] && break; sleep .1; done
dev() { for b in /sys/block/sd*; do [ "$(tail -c +5 $b/device/vpd_pg80)" = "$1" ] && echo /dev/${b##*/}; done; }
P=$(dev image)
set -- SERIALS
A=(); for s; do A+=($(dev $s)); done; set -- "${A[@]}"
ALL=("$@")
# DSM's system and swap partitions, then the data partition.
parts() { local d; for d in "${ALL[@]}"; do sgdisk -Z $d >/dev/null; sgdisk -n1:8192:+32M -n2:0:+16M -n$1:0:${2:+"+${2}M"} -t1:fd00 -t2:fd00 -t$1:fd00 $d >/dev/null || echo FAILED; done; settle; }
# The system array comes last: a disk in use does not show new partitions.
system() { [ -e /dev/md0 ] || mdadm --create /dev/md0 --run --force --metadata=0.90 --level=1 --raid-devices=${#ALL[@]} "${ALL[@]/%/1}" 2>&1 | grep -i error; }
tier() { local n=$1 s=$2 d; shift 2; for d; do sgdisk -n$n:0:+${s}M -t$n:fd00 $d >/dev/null || echo FAILED; done; settle; }
more() { local n=$1 d; shift; for d; do sgdisk -n$n:0:0 -t$n:fd00 $d >/dev/null || echo FAILED; done; settle; }
settle() { for d in "${ALL[@]}"; do blockdev --rereadpt $d; done; sleep .3; }
mk() { system; local l=$1 n=$2 m=$3 c= id="--metadata=1.2 --homehost=SynologyNAS --name=$3"; shift 3; [ "$l" = raid1 ] || c=--chunk=64; [ -n "$META" ] && id=--metadata=$META
  mdadm --create /dev/md$m --run --force $id --level=$l $c --raid-devices=$n "$@" || echo FAILED; }
lvm1() { local v=$1; shift; pvcreate -q "$@" && vgcreate -q $v "$@" && lvcreate -q -y -Zn -L 12M -n syno_vg_reserved_area $v && lvcreate -q -y -Zn -l 100%FREE -n volume_1 $v || echo FAILED; }
lvm0() { local v=$1; shift; pvcreate -q "$@" && vgcreate -q $v "$@" && lvcreate -q -y -Zn -l 100%FREE -n lv $v || echo FAILED; }
# Parity must be finished before a test may take disks away.
waitall() { sync; echo 9999999 > /proc/sys/dev/raid/speed_limit_min; for m in /dev/md[1-9]*; do mdadm --wait $m; done; }
put() { dd if=$P of=$1 bs=4M conv=fsync status=none || echo FAILED; }
LAYOUT
sync; umount -a 2>/dev/null; vgchange -an >/dev/null 2>&1
[ -z "$KEEP" ] && for m in /dev/md[0-9]*; do mdadm --wait-clean $m 2>/dev/null; mdadm --stop $m; done
echo BUILT; sync; echo o > /proc/sysrq-trigger; sleep 9
'''


def files(kind):
    """The users' files, with everything that tends to go wrong in copies."""
    root = WORK / 'files' / kind
    if root.exists():
        return root
    r = random.Random(kind)
    tmp = root.with_name(kind + '.tmp')
    shutil.rmtree(tmp, ignore_errors=True)
    for share in ('photo', 'video', 'homes'):
        (tmp / share).mkdir(parents=True)

    def w(p, data):
        (tmp / p).parent.mkdir(parents=True, exist_ok=True)
        (tmp / p).write_bytes(data)
    w('photo/2024 여름/가족 사진.jpg', r.randbytes(3_000_001))
    w('photo/빈 파일.txt', b'')
    w('photo/same.txt', kind.encode())
    w('photo/SAME.TXT', b'upper case')
    w('photo/' + '긴' * 80 + '.txt', b'long name')
    w('photo/-rf --delete.txt', b'looks like an option')
    w('photo/new\nline and "quotes".txt', b'x')
    w('photo/[1] 100% #1 @home.txt', b'x')
    w('photo/@eaDir/thumb.jpg', b'thumb')
    w('photo/#recycle/deleted.txt', b'deleted')
    w('photo/lost+found/mine.txt', b'a folder the user named so')
    w('homes/@user/mail.txt', b'a user folder that starts with @')
    w('homes/hong/' + '/'.join(['deep'] * 40) + '/file.txt', b'deep')
    for i in range(3000):
        w(f'homes/hong/many/{i // 500}/파일 {i}.dat', r.randbytes(r.randrange(0, 6000)))
    for i in range(5):
        w(f'video/movie {i}.mkv', r.randbytes(60_000_000 + i * 4097))
    w('@database/db', b'system')
    w('@appstore/x/y', b'system')
    w('@secret@/ECRYPTFS_FNEK_ENCRYPTED.abc', r.randbytes(12288))  # an encrypted shared folder
    os.symlink('2024 여름/가족 사진.jpg', tmp / 'photo/link.jpg')
    os.link(tmp / 'video/movie 0.mkv', tmp / 'video/hard link.mkv')
    os.utime(tmp / 'photo/same.txt', (1e9, 1e9))
    if kind != 'ext4':
        os.truncate(tmp / 'photo/빈 파일.txt', 0)
    tmp.rename(root)
    return root


def crc_table():
    t = []
    for i in range(256):
        for _ in range(8):
            i = (i >> 1) ^ 0x82F63B78 if i & 1 else i >> 1
        t.append(i)
    return t


def synology_flags(img):
    """Marks every subvolume and file the way DSM's btrfs does."""
    T = crc_table()

    def crc(b):
        c = 0xffffffff
        for x in b:
            c = (c >> 8) ^ T[(c ^ x) & 255]
        return c ^ 0xffffffff
    n = 0
    with open(img, 'r+b') as f:
        f.seek(65536)
        sb = f.read(4096)
        ns, fsid = struct.unpack_from('<I', sb, 148)[0], sb[32:48]
        size = os.path.getsize(img)
        for p in range(0, size - ns, 4096):
            f.seek(p)
            h = f.read(101)
            if p == 65536 or h[32:48] != fsid or h[100]:
                continue
            own = struct.unpack_from('<Q', h, 88)[0]
            if not (own in (1, 5) or 256 <= own < 1 << 63):
                continue
            f.seek(p)
            d = bytearray(f.read(ns))
            if crc(d[32:]) != struct.unpack_from('<I', d)[0]:
                continue
            for i in range(struct.unpack_from('<I', d, 96)[0]):
                o, t, _, off, _ = struct.unpack_from('<QBQII', d, 101 + 25 * i)
                at, bit = 101 + off, 0
                if own == 1 and t == 132 and (o == 5 or 256 <= o < 1 << 63):
                    at, bit = at + 208, 0x400000000
                elif own != 1 and t == 1:
                    at, bit = at + 64, 0x40000000
                if bit:
                    struct.pack_into('<Q', d, at, struct.unpack_from('<Q', d, at)[0] | bit)
                    n += 1
            struct.pack_into('<I', d, 0, crc(d[32:]))
            f.seek(p)
            f.write(d)
    assert n > 100, n


def image(kind):
    img = WORK / f'{kind}.img'
    if not img.exists():
        root, tmp = files(kind), img.with_suffix('.tmp')
        tmp.unlink(missing_ok=True)
        with open(tmp, 'wb') as f:
            f.truncate(850 << 20)
        if kind == 'btrfs':
            run('mkfs.btrfs', '-q', '--rootdir', root, '--subvol', 'photo', '--subvol', 'video', '--subvol', 'homes', tmp)
            synology_flags(tmp)
        else:
            run('mkfs.ext4', '-q', '-F', '-O', '^metadata_csum,^orphan_file', '-d', root, tmp)
        tmp.rename(img)
    return img


def initrd_base():
    """The tools of our own image, and the modules of the WSL kernel."""
    base = WORK / 'tools'
    if not (base / 'done').exists():
        shutil.rmtree(base, ignore_errors=True)
        base.mkdir(parents=True)
        skip = re.compile(r'^(\./)?(boot|var|usr/(share|include|src)|usr/lib/(modules|firmware|python3|debug|grub)|usr/lib/x86_64-linux-gnu/(perl|dri|gconv))/')
        with tarfile.open(REPO / 'image/mkosi.output/openraid-rootfs.tar') as t:
            keep = [m for m in t if not skip.match(m.name) and (m.isdir() or m.isreg() and m.size < 20 << 20 or m.issym() or m.islnk())]
            for m in keep:
                m.mode |= 0o700 if m.isdir() else 0o400
            t.extractall(base, members=keep, filter='fully_trusted')
        dst = base / 'usr/lib/modules' / MOD.name
        for sub in ('kernel/drivers/md', 'kernel/fs/btrfs', 'kernel/lib', 'kernel/crypto', 'kernel/arch/x86'):
            if (MOD / sub).exists():
                shutil.copytree(MOD / sub, dst / sub)
        for f in MOD.glob('modules.*'):
            shutil.copy(f, dst)
        (base / 'done').touch()
    return base


def boot(out, disks, script):
    """Runs script in a small VM with these disks; returns the console."""
    serials = [x for x, _ in disks]
    init = INIT.replace('DISKS', str(len(disks))).replace('SERIALS', ' '.join(x for x in serials if x != 'image')).replace('LAYOUT', script)
    over = out / 'init.d'
    over.mkdir()
    (over / 'init').write_text(init)
    (over / 'init').chmod(0o755)
    if not (WORK / 'tools.cpio').exists():
        run('sh', '-c', f'cd {initrd_base()} && find . | cpio -o -H newc --quiet -R 0:0 > {WORK}/tools.cpio')
    run('sh', '-c', f'(cat {WORK}/tools.cpio; cd {over} && echo init | cpio -o -H newc --quiet -R 0:0) > {out}/initrd')
    args = ['qemu-system-x86_64', '-accel', 'tcg,thread=multi', '-cpu', 'max', '-smp', '4', '-m', '3G', '-nodefaults', '-display', 'none', '-no-reboot',
            '-kernel', KERNEL, '-initrd', out / 'initrd', '-append', 'console=ttyS0 panic=-1 quiet', '-serial', f'file:{out}/log', '-device', 'virtio-scsi-pci']
    for s, p in disks:
        ro = ',readonly=on' if s == 'image' else ''
        args += ['-drive', f'file={p},format=raw,if=none,id={s},cache=unsafe{ro}', '-device', f'scsi-hd,drive={s},serial={s}']
    run(*args, timeout=900)
    (out / 'initrd').unlink()
    return (out / 'log').read_text(errors='replace')


def damage(raw, block):
    with open(raw, 'r+b') as f:
        pos = 0
        while b := f.read(4 << 20):
            if (i := b.find(block[:64])) >= 0:
                f.seek(pos + i + 100)
                f.write(b'damaged')
                return
            pos += len(b)
    raise SystemExit('the file is not on the disk')


def build(name):
    out = WORK / 'disks' / name
    if (out / 'done').exists():
        return
    sizes, kind, script = LAYOUTS[name]
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    img = image('ext4' if kind == 'ext4' else kind)
    disks = []
    for i, mb in enumerate(sizes):
        p = out / f'{i}.raw'
        with open(p, 'wb') as f:
            f.truncate(mb << 20)
        disks.append((f's{i}', p))
    log = boot(out, [('image', img)] + disks, ('KEEP=1\n' if name == 'expanding' else '') + script.replace('; ', '\n'))
    if 'FAILED' in log or 'BUILT' not in log and name != 'power-cut':
        print(log[-3000:])
        raise SystemExit(f'{name}: not built')
    if name == 'damaged-file':
        damage(disks[0][1], (files(kind) / 'video/movie 2.mkv').read_bytes()[8 << 20:][:4096])
    (out / 'done').touch()


if __name__ == '__main__':
    for n in sys.argv[1:] or LAYOUTS:
        t = time.time()
        try:
            build(n)
        except (SystemExit, subprocess.SubprocessError) as e:
            print('FAIL', n, str(e)[-300:])
        print(f'{n}: {time.time() - t:.0f} s', flush=True)

package shr

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

func examine(uuid, devices, events, state, more string) string {
	return `/dev/sda5:
          Magic : a92b4efc
        Version : 1.2
     Array UUID : ` + uuid + `
           Name : SynologyNAS:2
     Raid Level : raid1
   Raid Devices : ` + devices + `
    Data Offset : 2048 sectors
   Super Offset : 8 sectors
` + more + `         Events : ` + events + `
   Array State : ` + state + ` ('A' == active, '.' == missing, 'R' == replacing)
`
}

func synoDisk(name string) storage.Disk {
	md := func(n string) storage.Partition {
		return storage.Partition{Name: name + n, Path: "/dev/" + name + n, FSType: "linux_raid_member"}
	}
	return storage.Disk{Name: name, ID: "ata-" + name, Role: storage.RoleUnassigned, Partitions: []storage.Partition{md("1"), md("2"), md("5")}}
}

func TestMembers(t *testing.T) {
	a, b, c := synoDisk("sda"), synoDisk("sdb"), synoDisk("sdc")
	for name, x := range map[string]struct {
		a, b string
		want []string
	}{
		"one disk":        {examine("u1", "1", "5", "A", ""), examine("u2", "1", "5", "A", ""), []string{"sda"}},
		"mirror":          {examine("u1", "2", "5", "AA", ""), examine("u1", "2", "5", "AA", ""), []string{"sda", "sdb"}},
		"other is absent": {examine("u1", "2", "5", "AA", ""), examine("u2", "2", "5", "AA", ""), nil},
		"old half":        {examine("u1", "2", "9", "A.", ""), examine("u1", "2", "5", "AA", ""), nil},
		"half copied":     {examine("u1", "2", "9", "AA", ""), examine("u1", "2", "9", "AA", "Recovery Offset : 1000 sectors\n"), nil},
		"three disks":     {examine("u1", "3", "5", "AAA", ""), examine("u1", "3", "5", "AAA", ""), nil},
		"RAID 5":          {strings.Replace(examine("u1", "2", "5", "AA", ""), "raid1", "raid5", 1), examine("u1", "2", "5", "AA", ""), nil},
	} {
		run := func(_ context.Context, _ string, args ...string) (sysexec.Result, error) {
			out := map[string]string{"/dev/sda5": x.a, "/dev/sdb5": x.b, "/dev/sdc5": examine("u9", "2", "5", "AA", "")}[args[1]]
			return sysexec.Result{Output: []byte(out)}, nil
		}
		got, err := Members(context.Background(), run, a, []storage.Disk{c, a, b})
		var names []string
		for _, d := range got {
			names = append(names, d.Name)
		}
		if !slices.Equal(names, x.want) || (err == nil) != (x.want != nil) {
			t.Errorf("%s: got %v %v", name, names, err)
		}
	}
}

func TestMirrorState(t *testing.T) {
	for name, x := range map[string]struct {
		files  map[string]string
		state  string
		active int
		pct    int
	}{
		"both":      {map[string]string{"dev-sda5/state": "in_sync", "dev-sdb5/state": "in_sync", "sync_action": "idle"}, storage.MirrorOK, 2, 0},
		"power cut": {map[string]string{"dev-sda5/state": "in_sync", "dev-sdb5/state": "in_sync", "sync_action": "resync", "sync_completed": "500 / 1000"}, storage.MirrorChecking, 2, 50},
		"copying":   {map[string]string{"dev-sda5/state": "in_sync", "dev-nvme0n1p5/state": "spare", "sync_action": "recover", "sync_completed": "250 / 1000", "sync_speed": "10"}, storage.MirrorCopying, 2, 25},
		"broken":    {map[string]string{"dev-sda5/state": "in_sync", "dev-sdb5/state": "faulty"}, storage.MirrorDegraded, 1, 0},
		"unplugged": {map[string]string{"dev-sda5/state": "in_sync", "dev-sdb5/state": "in_sync", "dev-sdb5/gone": ""}, storage.MirrorDegraded, 1, 0},
		"one":       {map[string]string{"dev-sda5/state": "in_sync,write_error"}, storage.MirrorDegraded, 1, 0},
	} {
		dir := t.TempDir()
		x.files["array_state"] = "clean"
		for f, s := range x.files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
			if err := os.WriteFile(filepath.Join(dir, f), []byte(s+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for f := range x.files {
			if d, ok := strings.CutSuffix(f, "/state"); ok {
				if _, gone := x.files[d+"/gone"]; !gone {
					_ = os.Mkdir(filepath.Join(dir, d, "block"), 0o755)
				}
			}
		}
		s, active := mirrorState(dir, "disk1")
		if s.State != x.state || len(active) != x.active || s.Percent != x.pct || !slices.Contains(active, "sda") {
			t.Errorf("%s: %+v %v", name, s, active)
		}
	}
	if s, _ := mirrorState(t.TempDir(), "disk1"); s.State != storage.MirrorStopped {
		t.Error(s)
	}
	for in, want := range map[string]string{"sda5": "sda", "nvme0n1p5": "nvme0n1", "sdp5": "sdp", "sdaa12": "sdaa"} {
		if got := parentDisk(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// The new disk is erased only through its by-id name, and the old half of the
// same mirror is not repartitioned.
func TestJoinCommands(t *testing.T) {
	var calls []string
	src, dst := synoDisk("sda"), synoDisk("sdb")
	src.Device, dst.Device = "/dev/sda", "/dev/sdb"
	old := sysBlock
	sysBlock = t.TempDir() + "/"
	defer func() { sysBlock = old }()
	for f, s := range map[string]string{"sda/queue/logical_block_size": "512", "sdb/queue/logical_block_size": "512",
		"sda/sda1/start": "2048", "sda/sda1/size": "1000", "sda/sda2/start": "4096", "sda/sda2/size": "1000", "sda/sda5/start": "8192", "sda/sda5/size": "100000"} {
		_ = os.MkdirAll(filepath.Dir(sysBlock+f), 0o755)
		if err := os.WriteFile(sysBlock+f, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src.SizeBytes = 1 << 40
	if n := NeededBytes(src); n != (8192+100000+2048)*512 {
		t.Errorf("needed %d", n)
	}
	devices, uuid := "1", "other"
	run := func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
		c := name + " " + strings.Join(args, " ")
		if name == "mdadm" && args[0] == "--examine" {
			if args[1] == "/dev/sda5" {
				return sysexec.Result{Output: []byte(examine("u1", devices, "5", "A", ""))}, nil
			}
			return sysexec.Result{Output: []byte(examine(uuid, "2", "5", "AA", ""))}, nil
		}
		calls = append(calls, c)
		return sysexec.Result{}, nil
	}
	join := func() string {
		calls = nil
		if grown, err := Join(context.Background(), run, "disk1", src, dst, func(storage.Progress) {}); err != nil || !grown {
			t.Fatal(grown, err)
		}
		return strings.Join(calls, "\n")
	}
	got := join()
	for _, want := range []string{"--new=5:8192:108191 --typecode=5:fd00 /dev/disk/by-id/ata-sdb", "wipefs --all /dev/disk/by-id/ata-sdb-part5",
		"mdadm --assemble --run /dev/md201 /dev/sda5", "mdadm --grow /dev/md201 --raid-devices=2 --add /dev/disk/by-id/ata-sdb-part5"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, c := range strings.Split(got, "\n") {
		if (strings.HasPrefix(c, "wipefs") || strings.Contains(c, "--zap-all")) && !strings.Contains(c, "ata-sdb") {
			t.Errorf("wrong disk: %s", c)
		}
	}
	devices, uuid = "2", "u1"
	if got = join(); strings.Contains(got, "sgdisk") || strings.Contains(got, "wipefs") || !strings.Contains(got, "mdadm /dev/md201 --add /dev/disk/by-id/ata-sdb-part5") {
		t.Errorf("old half:\n%s", got)
	}
}

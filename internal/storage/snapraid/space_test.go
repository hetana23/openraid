package snapraid

import (
	"context"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

func TestCacheSpaceAndReadOnly(t *testing.T) {
	b := New(config.SnapRAIDConfig{})
	b.layout.Cache = &CacheLayout{Dir: "/mnt/cache"}
	b.layout.Data = []Disk{{Name: "disk1", Dir: "/mnt/disk1"}, {Name: "disk2", Dir: "/mnt/disk2"}}
	used, free := uint64(80), uint64(50)
	b.statfs = func(string) (uint64, uint64, error) { return 100 << 30, used << 30, nil }
	b.inodes = func(string) (uint64, uint64, error) { return 100, free, nil }
	m := parseMountinfo("1 0 8:1 / /mnt/cache rw,noatime - xfs /dev/a rw\n2 0 8:2 / /mnt/disk1 rw - btrfs /dev/b ro,space_cache\n3 0 8:3 / /mnt/disk2 rw - xfs /dev/c rw\n")
	if p := b.cacheSpaceProblems(m); len(p) != 0 {
		t.Errorf("at 80 %%: %v", p)
	}
	used = 92
	if p := b.cacheSpaceProblems(m); len(p) != 1 || !strings.Contains(p[0], "92%") {
		t.Errorf("at 92 %%: %v", p)
	}
	used, free = 10, 2
	if p := b.cacheSpaceProblems(m); len(p) != 1 || !strings.Contains(p[0], "파일 수") {
		t.Errorf("inodes: %v", p)
	}
	if p := b.readOnlyProblems(m); len(p) != 1 || !strings.HasPrefix(p[0], "disk1 ") {
		t.Errorf("read-only: %v", p)
	}
}

// Captured in the VM with a full parity disk: the last line alone does not
// say what is wrong.
func TestSyncParityFull(t *testing.T) {
	b := New(config.SnapRAIDConfig{})
	b.lineRun = func(_ context.Context, line func(string), _ string, _ ...string) (sysexec.Result, error) {
		for _, l := range []string{"Failed to allocate all the required parity space. You miss 6290931712 bytes.", "Insufficient parity space. Data requires more parity than available.", "WARNING! Without a usable Parity file, it isn't possible to sync."} {
			line(l)
		}
		return sysexec.Result{ExitCode: 1}, nil
	}
	err := b.stream(context.Background(), "sync", nil, func(storage.Progress) {})
	if err == nil || !strings.Contains(err.Error(), "남은 공간이 없어") {
		t.Errorf("%v", err)
	}
}

func TestScrubNamesDamagedFiles(t *testing.T) {
	b := New(config.SnapRAIDConfig{})
	b.lineRun = func(_ context.Context, line func(string), _ string, _ ...string) (sysexec.Result, error) {
		for _, l := range []string{"Error reading file '/mnt/disk3/movie/it's a.mkv' at offset 0 for size 262144. Input/output error.", "Input/Output error in file '/mnt/disk3/movie/it's a.mkv' at position '0'", "0%, 0 MB          Data error in file '/mnt/disk2/b' at position '0', diff bits 61/128", "Verified /mnt/disk2/.snapraid.content in 0 seconds"} {
			line(l)
		}
		return sysexec.Result{ExitCode: 1}, nil
	}
	err := b.stream(context.Background(), "scrub", nil, func(storage.Progress) {})
	if err == nil || strings.Count(err.Error(), "it's a.mkv") != 1 || !strings.Contains(err.Error(), "/mnt/disk2/b.") {
		t.Errorf("%v", err)
	}
}

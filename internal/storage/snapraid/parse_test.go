package snapraid

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func eqStatus(t *testing.T, got, want Status) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

var (
	syncedFiles = map[string]int{"disk1": 3, "disk2": 2, "disk3": 1}
	syncedUsed  = map[string]uint64{"disk1": 0, "disk2": 0, "disk3": 0}
)

func TestParseStatusAfterFirstSync(t *testing.T) {
	eqStatus(t, ParseStatus(sample(t, "status-synced.txt")), Status{Files: 6, NeverScrubbedPct: 100, DiskFiles: syncedFiles, DiskUsedGB: syncedUsed})
}

func TestParseStatusAfterScrub(t *testing.T) {
	eqStatus(t, ParseStatus(sample(t, "status-scrubbed.txt")), Status{Files: 6, NeverScrubbedPct: 0, DiskFiles: syncedFiles, DiskUsedGB: syncedUsed})
}

// Real output with disk3 removed: status still works and still knows disk3.
func TestParseStatusMissingDisk(t *testing.T) {
	s := ParseStatus(sample(t, "status-missing-disk.txt"))
	if s.Files != 11 || s.DiskFiles["disk3"] != 1 || s.DiskFiles["disk1"] != 6 {
		t.Errorf("got %+v", s)
	}
}

// Real output after cancelling a sync with SIGINT.
func TestParseStatusInterruptedSync(t *testing.T) {
	eqStatus(t, ParseStatus(sample(t, "status-interrupted.txt")),
		Status{Files: 11, SyncInProgress: true, SyncProgressPct: 79, NeverScrubbedPct: 72,
			DiskFiles:  map[string]int{"disk1": 6, "disk2": 4, "disk3": 1},
			DiskUsedGB: map[string]uint64{"disk1": 4, "disk2": 6, "disk3": 0}})
}

// Real warning after a hard reset right after a sync.
func TestParseStatusContentMismatch(t *testing.T) {
	s := ParseStatus(sample(t, "status-content-mismatch.txt"))
	if len(s.Warnings) != 1 || s.Warnings[0] != contentDiffers {
		t.Errorf("warnings = %q", s.Warnings)
	}
	if s.Files != 6 || s.SyncInProgress {
		t.Errorf("rest of the report must still parse: %+v", s)
	}
}

// Synthetic lines for situations not yet reproduced in the VM. Wording follows
// SnapRAID's status messages; replace with captured output when available.
func TestParseStatusTrouble(t *testing.T) {
	out := sample(t, "status-synced.txt")
	out = strings.Replace(out, "No sync is in progress.", "You have a sync in progress at 41%.", 1)
	out = strings.Replace(out, "No error detected.", "DANGER! In the array there are 3 errors!", 1)
	out = strings.Replace(out, "No rehash is in progress or needed.", "A rehash is needed.", 1)
	out = strings.Replace(out, "The oldest block was scrubbed 0 days ago, the median 0, the newest 0.",
		"The oldest block was scrubbed 41 days ago, the median 12, the newest 2.", 1)
	out = strings.Replace(out, "100% of the array is not scrubbed.", "37% of the array is not scrubbed.", 1)
	s := ParseStatus(out)
	eqStatus(t, s, Status{Files: 6, SyncInProgress: true, SyncProgressPct: 41, NeverScrubbedPct: 37,
		OldestScrubDays: 41, NewestScrubDays: 2, Errors: 3, RehashNeeded: true, DiskFiles: syncedFiles, DiskUsedGB: syncedUsed})
}

func TestParseDiffClean(t *testing.T) {
	c := ParseDiff(sample(t, "diff-clean.txt"))
	if c.Equal != 6 || c.Pending() != 0 || len(c.Warnings) != 0 {
		t.Errorf("got %+v", c)
	}
}

func TestParseDiffChanges(t *testing.T) {
	c := ParseDiff(sample(t, "diff-changes.txt"))
	if c.Equal != 3 || c.Added != 1 || c.Removed != 1 || c.Updated != 1 || c.Moved != 1 || c.Pending() != 4 {
		t.Errorf("counts: %+v", c)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "disk 'disk3'") ||
		!strings.Contains(c.Warnings[0], "timestamps.") {
		t.Errorf("warning not captured whole: %q", c.Warnings)
	}
}

func TestParseProgressRealLines(t *testing.T) {
	var got []float64
	for _, l := range strings.Split(sample(t, "progress-sync.txt"), "\n") {
		if p, ok := ParseProgress(l); ok {
			got = append(got, p.Percent)
		}
	}
	want := []float64{0, 11, 37, 58, 81, 100}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	// The per-disk wait histogram ("disk1  0% | ...") must not count as progress.
	if _, ok := ParseProgress(" parity 78% | ************"); ok {
		t.Error("histogram line parsed as progress")
	}
}

// Synthetic: the speed/ETA suffix only appears on slower (real) disks.
func TestParseProgressWithSpeed(t *testing.T) {
	p, ok := ParseProgress("37%, 1671 MB, 120 MB/s, 3 stripe/s, CPU 5%, 1:12 ETA")
	if !ok || p.Percent != 37 || p.MB != 1671 || p.MBPerSec != 120 || !p.HasETA || p.ETASecond != 72*60 {
		t.Errorf("got %+v ok=%v", p, ok)
	}
	if p, ok := ParseProgress("100% completed, 3545 MB accessed in 0:00"); !ok || p.Percent != 100 || p.MB != 3545 {
		t.Errorf("completion line: %+v %v", p, ok)
	}
}

// Real output on a freshly created array: the warnings are expected and
// must not block the first sync.
func TestFreshArrayWarningsAreNotAlarms(t *testing.T) {
	st := ParseStatus(sample(t, "status-fresh.txt"))
	if !st.Fresh || len(st.Warnings) != 0 || st.Files != 0 {
		t.Errorf("status = %+v", st)
	}
	df := ParseDiff(sample(t, "diff-fresh.txt"))
	if !df.Fresh || len(df.Warnings) != 0 {
		t.Errorf("diff = %+v", df)
	}
}

// One content copy missing while another still loads is a real problem.
func TestMissingContentCopyStaysAWarning(t *testing.T) {
	out := strings.Replace(sample(t, "status-fresh.txt"), "No content file found. Assuming empty.\n", "", 1)
	st := ParseStatus(out)
	if st.Fresh || len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "not found") {
		t.Errorf("status = %+v", st)
	}
}

// Real diff warning after replacing disk2 (VM): informational, must not
// block the sync that follows a rebuild.
func TestUUIDChangeIsNotAWarning(t *testing.T) {
	out := "WARNING! UUID is changed for disks: 'disk2'. Inodes are not used to detect move operations.\n" + sample(t, "diff-clean.txt")
	if c := ParseDiff(out); len(c.Warnings) != 0 {
		t.Errorf("warnings = %q", c.Warnings)
	}
}

// Captured in the VM: the power went out during a sync, then files were
// deleted. The list of files ran into the warning.
func TestParseDiffContentMismatch(t *testing.T) {
	c := ParseDiff("Loading state from /mnt/disk1/.snapraid.content...\nWARNING! Content files '/mnt/disk1/.snapraid.content' and\n'/mnt/disk2/.snapraid.content' have a different size!\nLikely one of the two is broken!\nComparing...\nremove flt/keep/1\nremove flt/keep/2\n\n       9 equal\n       0 added\n       2 removed\n")
	if len(c.Warnings) != 1 || c.Warnings[0] != contentDiffers || c.Removed != 2 || c.Equal != 9 {
		t.Errorf("%+v", c)
	}
}

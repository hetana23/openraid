package snapraid

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysexec"
)

// streamFake replays the captured progress output for any snapraid command.
func (e *env) streamFake(t *testing.T, exit int) *[]string {
	t.Helper()
	var calls []string
	lines := strings.Split(sample(t, "progress-sync.txt"), "\n")
	lines = append([]string{"Self test...", "Syncing..."}, lines...)
	e.b.lineRun = func(_ context.Context, onLine func(string), name string, args ...string) (sysexec.Result, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		for _, l := range lines {
			onLine(l)
		}
		return sysexec.Result{ExitCode: exit}, nil
	}
	return &calls
}

func collect() (*[]storage.Progress, func(storage.Progress)) {
	var got []storage.Progress
	return &got, func(p storage.Progress) { got = append(got, p) }
}

func TestSyncRefusedByGuard(t *testing.T) {
	e := newEnv(t) // diff sample: 1 removed + "all files of disk3 missing" warning
	e.mountAll()
	calls := e.streamFake(t, 0)
	_, report := collect()
	err := e.b.Sync(context.Background(), storage.SyncOptions{}, report)
	g, ok := storage.IsGuard(err)
	if !ok || len(g.Reasons) != 1 || !strings.Contains(g.Reasons[0], "disk3") {
		t.Fatalf("want guard refusal with SnapRAID's warning, got %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("sync must not run after refusal: %v", *calls)
	}
}

func TestSyncForcedPassesForceEmptyAndReportsProgress(t *testing.T) {
	e := newEnv(t)
	e.mountAll()
	calls := e.streamFake(t, 0)
	got, report := collect()
	if err := e.b.Sync(context.Background(), storage.SyncOptions{Force: true}, report); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !strings.Contains((*calls)[0], "--force-empty sync") {
		t.Fatalf("calls = %v", *calls)
	}
	var pcts []float64
	logged := 0
	for _, p := range *got {
		if p.LogLine != "" {
			logged++
		} else if !p.Indefinite {
			pcts = append(pcts, p.Percent)
		}
	}
	if len(pcts) < 3 || pcts[len(pcts)-1] != 100 {
		t.Errorf("progress = %v", pcts)
	}
	if logged == 0 {
		t.Error("status lines should be offered to the job log")
	}
	// Histogram lines never become messages.
	for _, p := range *got {
		if strings.Contains(p.Message, "|") {
			t.Errorf("histogram leaked: %q", p.Message)
		}
	}
	// Status was refreshed afterwards.
	if !strings.Contains(strings.Join(e.run.calls, "\n"), "status") {
		t.Error("expected a status refresh after sync")
	}
}

func TestSyncCleanArrayNeedsNoForce(t *testing.T) {
	e := newEnv(t)
	e.run.out["diff"] = sysexec.Result{Output: []byte(sample(t, "diff-clean.txt"))}
	e.mountAll()
	calls := e.streamFake(t, 0)
	_, report := collect()
	if err := e.b.Sync(context.Background(), storage.SyncOptions{}, report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains((*calls)[0], "--force-empty") {
		t.Errorf("no warning, no --force-empty: %v", *calls)
	}
}

func TestSyncRefusedOnMassDeletion(t *testing.T) {
	e := newEnv(t)
	diff := strings.Replace(sample(t, "diff-clean.txt"), "       0 removed", "     120 removed", 1)
	e.run.out["diff"] = sysexec.Result{Output: []byte(diff), ExitCode: 2}
	e.mountAll()
	e.streamFake(t, 0)
	_, report := collect()
	err := e.b.Sync(context.Background(), storage.SyncOptions{}, report)
	if g, ok := storage.IsGuard(err); !ok || !strings.Contains(g.Reasons[0], "120개") {
		t.Fatalf("err = %v", err)
	}
}

func TestMaintenanceNeedsFullyMountedArray(t *testing.T) {
	e := newEnv(t)
	e.mountAll()
	delete(e.mounts, "/mnt/disk2")
	_, report := collect()
	if err := e.b.Sync(context.Background(), storage.SyncOptions{Force: true}, report); err == nil || !strings.Contains(err.Error(), "disk2") {
		t.Errorf("sync: %v", err)
	}
	if err := e.b.Scrub(context.Background(), storage.ScrubOptions{Percent: 8}, report); err == nil {
		t.Error("scrub should refuse too")
	}
}

func TestScrubArgsAndFailure(t *testing.T) {
	e := newEnv(t)
	e.mountAll()
	calls := e.streamFake(t, 1)
	_, report := collect()
	err := e.b.Scrub(context.Background(), storage.ScrubOptions{Percent: 8, OlderThanDays: 10}, report)
	if !strings.HasSuffix((*calls)[0], "-p 8 -o 10 scrub") {
		t.Errorf("args: %v", *calls)
	}
	if err == nil || !strings.Contains(err.Error(), "exit 1") {
		t.Errorf("non-zero exit must fail the job: %v", err)
	}
	if err := e.b.Scrub(context.Background(), storage.ScrubOptions{Percent: 0}, report); err == nil {
		t.Error("percent 0 must be rejected")
	}
}

// After a power cut the records differ: the next sync goes on by itself,
// unless too many files are gone.
func TestSyncAfterPowerCut(t *testing.T) {
	const cut = "WARNING! Content files '/a' and '/b' have a different size!\nLikely one of the two is broken!\nComparing...\n\n       9 equal\n       0 added\n       %d removed\n"
	for removed, want := range map[int]bool{2: true, 51: false} {
		e := newEnv(t)
		e.mountAll()
		out := strings.Repeat("remove x\n", removed)
		e.run.out["diff"] = sysexec.Result{Output: []byte(strings.Replace(strings.Replace(cut, "%d", strconv.Itoa(removed), 1), "Comparing...\n", "Comparing...\n"+out, 1)), ExitCode: 2}
		e.b.cfg.Safety.MaxDeletedBeforeSync = 50
		calls := e.streamFake(t, 0)
		_, report := collect()
		err := e.b.Sync(context.Background(), storage.SyncOptions{}, report)
		g, refused := storage.IsGuard(err)
		if want && (err != nil || len(*calls) != 1 || strings.Contains((*calls)[0], "--force")) {
			t.Errorf("%d removed: %v %v", removed, err, *calls)
		}
		if !want && (!refused || len(g.Reasons) != 1 || !strings.Contains(g.Reasons[0], "51") || len(*calls) != 0) {
			t.Errorf("%d removed: %v %v", removed, err, *calls)
		}
	}
}

package snapraid

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
	"github.com/openraid/openraid/internal/sysexec"
)

// newSHREnv: disk1 (sdc) is a Synology disk, sdf a spare. mirror may be "".
func newSHREnv(t *testing.T, mirror string) (*env, *storage.MirrorStatus, *[]string) {
	t.Helper()
	e := newEnv(t)
	id := e.b.cfg.Data[0].ID
	sc := config.SnapRAIDConfig{Data: []config.DataSlot{{Slot: "disk1", ID: id, SHR: &config.SHRSlot{Owner: 1026, Mirror: mirror}}}}
	if err := sc.Validate(); err != nil {
		t.Fatal(err)
	}
	e.b.cfg, e.b.raw, e.b.layout = sc.WithDefaults(), sc, NewLayout(sc)
	l := e.b.lister.(*fakeLister)
	for i := range l.disks {
		l.disks[i].SizeBytes = 8 << 30
	}
	mustLink(t, e.dev("sdf"), filepath.Join(e.root, "by-id", "scsi-spare"))
	st, active := &storage.MirrorStatus{Slot: "disk1", State: storage.MirrorStopped}, &[]string{}
	e.b.mirrorState = func(string) (storage.MirrorStatus, []string) { return *st, *active }
	e.b.layoutOpt = &arrayconf.Options{Writable: true, ConfigPath: filepath.Join(e.root, "openraid.yaml")}
	e.b.neededBytes = func(d storage.Disk) uint64 { return d.SizeBytes }
	e.mountAll()
	return e, st, active
}

func TestMirrorStatusAndProblems(t *testing.T) {
	e, st, active := newSHREnv(t, "scsi-spare")
	for _, x := range []struct {
		state     string
		active    []string
		protected bool
		array     storage.ArrayState
		problem   string
	}{
		{storage.MirrorOK, []string{"sdc", "sdf"}, true, storage.ArrayStarted, ""},
		{storage.MirrorChecking, []string{"sdc", "sdf"}, true, storage.ArrayStarted, ""},
		{storage.MirrorCopying, []string{"sdc", "sdf"}, false, storage.ArrayStarted, "만드는 중"},
		{storage.MirrorDegraded, []string{"sdc"}, false, storage.ArrayDegraded, "다시 묶으세요"},
	} {
		st.State, *active = x.state, x.active
		a, err := e.b.Array(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		p := strings.Join(a.Problems, "|")
		if a.Protected != x.protected || a.State != x.array || a.ParityMode != storage.ParityMirror || (x.problem == "") != (p == "") || !strings.Contains(p, x.problem) {
			t.Errorf("%s: %+v", x.state, a)
		}
		if a.DataDisks != 1 || a.SizeBytes != 100<<30 {
			t.Errorf("the mirror was counted as space: %+v", a)
		}
	}
	for _, d := range e.b.inUse() {
		if d.ID == "scsi-spare" {
			return
		}
	}
	t.Error("the second disk could be formatted")
}

func TestMirrorDiskGone(t *testing.T) {
	e, st, active := newSHREnv(t, "scsi-gone")
	st.State, *active = storage.MirrorDegraded, []string{"sdc"}
	a, _ := e.b.Array(context.Background())
	if a.State != storage.ArrayDegraded || a.Protected || !strings.Contains(strings.Join(a.Problems, "|"), "새 디스크를 연결하고") {
		t.Errorf("%+v", a)
	}
	// The slot's own disk is the one that is gone.
	e.b.layout.Data[0].ID, e.b.layout.Data[0].SHR.Mirror = "scsi-gone", "scsi-spare"
	disks, _ := e.b.Disks(context.Background())
	if disks[0].Name != "disk1" || disks[0].ID != "scsi-spare" || disks[0].State == storage.DiskMissing || disks[1].Role != storage.RoleMirror || disks[1].State != storage.DiskMissing {
		t.Errorf("%+v", disks[:2])
	}
	var opened []string
	e.b.openMirror = func(_ context.Context, _ sysexec.Runner, d []storage.Disk, _ string, _ bool, _ func(storage.Progress)) error {
		for _, x := range d {
			opened = append(opened, x.ID)
		}
		return nil
	}
	if err := e.b.start(context.Background()); err != nil || strings.Join(opened, " ") != "scsi-spare" {
		t.Error(err, opened)
	}
}

func TestPlanMirror(t *testing.T) {
	plan := func(e *env, id string) (storage.Plan, error) {
		p, _ := json.Marshal(MirrorParams{Slot: "disk1", ID: id})
		return e.b.PlanOp(context.Background(), OpSHRMirror, p)
	}
	e, _, _ := newSHREnv(t, "")
	p, err := plan(e, "scsi-spare")
	if err != nil || len(p.Destroys) != 1 || p.Destroys[0].ID != "scsi-spare" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{e.b.cfg.Data[0].ID, "usb-boot", "nothing"} {
		if _, err := plan(e, bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	l := e.b.lister.(*fakeLister)
	for i := range l.disks {
		if l.disks[i].ID == "scsi-spare" {
			l.disks[i].SizeBytes = 7 << 30
		}
	}
	if _, err := plan(e, "scsi-spare"); err == nil {
		t.Error("a smaller disk was accepted")
	}

	e, st, active := newSHREnv(t, "scsi-spare")
	for _, s := range []string{storage.MirrorOK, storage.MirrorCopying, storage.MirrorStopped} {
		st.State, *active = s, []string{"sdc", "sdf"}
		if _, err := plan(e, "scsi-spare"); err == nil {
			t.Errorf("accepted while %s", s)
		}
	}
	// The slot's first disk was left out: the other one has the files.
	st.State, *active = storage.MirrorDegraded, []string{"sdf"}
	j, err := e.b.checkMirror(context.Background(), MirrorParams{Slot: "disk1", ID: e.b.cfg.Data[0].ID})
	if err != nil || !j.rejoin || j.source.ID != "scsi-spare" || j.sc.Data[0].ID != "scsi-spare" || j.sc.Data[0].SHR.Mirror != e.b.cfg.Data[0].ID {
		t.Errorf("%+v %v", j, err)
	}
	if _, err := plan(e, "scsi-spare"); err == nil {
		t.Error("the only good copy may be erased")
	}
}

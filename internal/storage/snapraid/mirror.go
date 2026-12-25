package snapraid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/shr"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
)

// OpSHRMirror gives a Synology disk used as it is a second disk with the same
// contents: the first time, in place of a lost one, or the old one again —
// docs/ko/design-migration.md §5.1.
const OpSHRMirror = "shr-mirror"

// MirrorParams selects the data slot and the disk to join.
type MirrorParams struct {
	Slot string `json:"slot"`
	ID   string `json:"id"`
}

// mirrorOf is the second disk of a slot's mirror ("" ID: none).
func mirrorOf(d Disk) (Disk, bool) {
	if d.SHR == nil || d.SHR.Mirror == "" {
		return Disk{}, false
	}
	return Disk{Name: d.Name + "-mirror", ID: d.SHR.Mirror, Dir: d.Dir}, true
}

// mirrors lists the second disks. They have no mount of their own, so they
// are not members().
func (b *Backend) mirrors() []Disk {
	var out []Disk
	for _, d := range b.layout.Data {
		if m, ok := mirrorOf(d); ok {
			out = append(out, m)
		}
	}
	return out
}

// openSHR opens a Synology disk or mirror; false: no disk of it is there.
func (b *Backend) openSHR(ctx context.Context, d Disk, byDev map[string]storage.Disk) (bool, error) {
	var disks []storage.Disk
	ids := []string{d.ID}
	m, mirrored := mirrorOf(d)
	if mirrored {
		ids = append(ids, m.ID)
	}
	for _, id := range ids {
		if x, ok := byDev[b.resolve(id)]; ok {
			if x.System {
				return false, fmt.Errorf("refusing to start: %s (%s) is the boot/system disk", d.Name, id)
			}
			x.ID = id
			disks = append(disks, x)
		}
	}
	quiet := func(storage.Progress) {}
	switch {
	case len(disks) == 0:
		return false, nil
	case mirrored:
		return true, b.openMirror(ctx, b.run, disks, d.Name, false, quiet)
	default:
		return true, shr.Open(ctx, b.run, disks[0], d.Name, false, quiet)
	}
}

// mirrorStatus is the state of every Synology slot, for the UI.
func (b *Backend) mirrorStatus(ctx context.Context, disks []storage.Disk) []storage.MirrorStatus {
	found, _ := b.discovered(ctx) // whole disks; in disks the size is the volume's
	var out []storage.MirrorStatus
	for _, d := range b.layout.Data {
		if d.SHR == nil {
			continue
		}
		s := storage.MirrorStatus{Slot: d.Name, State: storage.MirrorNone}
		if m, ok := mirrorOf(d); ok {
			var active []string
			s, active = b.mirrorState(d.Name)
			for _, x := range disks {
				if (x.ID == d.ID || x.ID == m.ID) && x.State != storage.DiskMissing &&
					s.State == storage.MirrorDegraded && !slices.Contains(active, filepath.Base(x.Device)) {
					s.Rejoin = x.ID
				}
			}
		}
		for _, x := range found {
			m, _ := mirrorOf(d)
			if (x.Device == b.resolve(d.ID) || x.Device == b.resolve(m.ID)) && x.ID != s.Rejoin {
				s.SizeBytes = b.neededBytes(x)
			}
		}
		out = append(out, s)
	}
	return out
}

// mirrorProblems are the messages for mirrors without their second copy.
func mirrorProblems(mirrors []storage.MirrorStatus) []string {
	var out []string
	for _, m := range mirrors {
		switch {
		case m.State == storage.MirrorCopying:
			out = append(out, m.Slot+" 미러를 만드는 중입니다. 복사가 끝나야 디스크 고장에 보호됩니다")
		case m.State == storage.MirrorDegraded && m.Rejoin != "":
			out = append(out, m.Slot+" 미러에서 디스크 하나가 빠져 있어 보호되지 않습니다. 디스크 화면의 '미러'에서 다시 묶으세요")
		case m.State == storage.MirrorDegraded:
			out = append(out, m.Slot+" 미러의 디스크 하나가 없어 보호되지 않습니다. 파일은 계속 쓸 수 있습니다. 새 디스크를 연결하고 디스크 화면의 '미러'에서 붙이세요")
		}
	}
	return out
}

// allMirrored: every data disk has a complete second copy.
func (b *Backend) allMirrored(mirrors []storage.MirrorStatus) (all, healthy bool) {
	n := 0
	healthy = true
	for _, m := range mirrors {
		if m.State != storage.MirrorNone {
			n++
		}
		healthy = healthy && (m.State == storage.MirrorOK || m.State == storage.MirrorChecking)
	}
	all = n > 0 && n == len(b.layout.Data)
	return all, all && healthy
}

// joining is a checked request.
type joining struct {
	slot           Disk
	source, target storage.Disk
	first, rejoin  bool
	sc             config.SnapRAIDConfig
}

func (b *Backend) checkMirror(ctx context.Context, mp MirrorParams) (joining, error) {
	refuse := func(format string, a ...any) (joining, error) {
		return joining{}, &storage.RefusedError{Reason: "미러로 묶을 수 없습니다: " + fmt.Sprintf(format, a...)}
	}
	if b.layoutOpt == nil {
		return joining{}, fmt.Errorf("%w: %s", storage.ErrUnknownOp, OpSHRMirror)
	}
	if !b.layoutOpt.Writable {
		return joining{}, &storage.RefusedError{Reason: arrayconf.NotWritable}
	}
	slot, ok := b.slot(mp.Slot)
	if !ok || slot.SHR == nil {
		return refuse("%q 은 이어 쓰는 시놀로지 디스크가 아닙니다", mp.Slot)
	}
	mounts, _ := b.mounts()
	if _, up := mounts[slot.Dir]; !up {
		return refuse("어레이를 먼저 시작하세요")
	}
	found, err := b.lister.List(ctx)
	if err != nil {
		return joining{}, err
	}
	byDev := map[string]storage.Disk{}
	j := joining{slot: slot}
	for _, x := range found {
		byDev[x.Device] = x
		if x.ID == mp.ID {
			j.target = x
		}
	}
	old, mirrored := mirrorOf(slot)
	if !mirrored {
		j.first = true
		j.source = byDev[b.resolve(slot.ID)]
		j.source.ID = slot.ID
	} else {
		st, active := b.mirrorState(slot.Name)
		if st.State != storage.MirrorDegraded || len(active) != 1 {
			return refuse("%s 미러는 이미 디스크 2개로 동작하거나 복사 중입니다", slot.Name)
		}
		for _, id := range []string{slot.ID, old.ID} {
			if x, ok := byDev[b.resolve(id)]; ok && filepath.Base(x.Device) == active[0] {
				j.source, j.source.ID = x, id
			}
		}
	}
	t := j.target
	switch {
	case j.source.Device == "":
		return refuse("%s 의 디스크를 찾을 수 없습니다", slot.Name)
	case t.Device == "":
		return refuse("디스크 %s를 찾을 수 없음", mp.ID)
	case t.System:
		return refuse("%s는 부팅/시스템 디스크", t.Name)
	case t.Device == j.source.Device:
		return refuse("%s는 이미 %s 이 쓰고 있습니다", t.Name, slot.Name)
	}
	for _, p := range t.Partitions {
		if len(p.Mountpoints) > 0 {
			return refuse("%s는 사용 중 (%s에 마운트됨)", t.Name, p.Mountpoints[0])
		}
	}
	for _, m := range b.inUse() {
		if m.ID != t.ID && b.resolve(m.ID) != t.Device {
			continue
		}
		if !mirrored || m.ID != slot.ID && m.ID != old.ID {
			return refuse("%s는 이미 어레이의 %s", t.Name, m.Name)
		}
		j.rejoin = true
	}
	// The old half fits, or the kernel says so.
	if need := b.neededBytes(j.source); !j.rejoin && t.SizeBytes < need {
		return refuse("새 디스크(%s)는 %s 이상이어야 합니다", gbs(t.SizeBytes), gbs(need))
	}
	j.sc = b.editable()
	for i, d := range j.sc.Data {
		if d.Slot == slot.Name {
			j.sc.Data[i].ID = j.source.ID
			j.sc.Data[i].SHR = &config.SHRSlot{Owner: d.SHR.Owner, Mirror: t.ID}
		}
	}
	if err := j.sc.Validate(); err != nil {
		return refuse("%v", err)
	}
	return j, nil
}

func (b *Backend) planMirror(ctx context.Context, params json.RawMessage) (storage.Plan, error) {
	var mp MirrorParams
	if err := json.Unmarshal(params, &mp); err != nil {
		return storage.Plan{}, &storage.RefusedError{Reason: `params must be {"slot": "disk1", "id": "..."}`}
	}
	j, err := b.checkMirror(ctx, mp)
	if err != nil {
		return storage.Plan{}, err
	}
	t := j.target
	p := storage.Plan{
		Title: fmt.Sprintf("%s 을 미러로 만들기", j.slot.Name),
		Steps: []storage.Step{
			{Title: fmt.Sprintf("%s (%s, %s)를 지우고 %s(%s)의 짝으로 묶습니다", t.Name, t.Model, gbs(t.SizeBytes), j.slot.Name, j.source.Model), Destructive: true},
			{Title: fmt.Sprintf("%s 의 내용을 모두 %s 로 복사합니다. 복사하는 동안에도 파일과 앱을 쓸 수 있습니다", j.slot.Name, t.Name)},
		},
		Warnings: []string{
			fmt.Sprintf("%s(%s)에 있던 데이터는 지워집니다. %s 의 파일은 바뀌지 않습니다", t.Name, t.Model, j.slot.Name),
			"복사는 큰 디스크에서 반나절 이상 걸릴 수 있고, 끝나야 보호됩니다. 중간에 껐다 켜면 이어서 합니다",
			"미러는 디스크 고장만 막아 줍니다. 실수로 지운 파일은 되살리지 못합니다",
		},
		Destroys: []storage.DiskRef{{Slot: j.slot.Name + "-mirror", ID: t.ID, Device: t.Device, Model: t.Model, Serial: t.Serial, SizeBytes: t.SizeBytes}},
	}
	if j.rejoin {
		p.Title = fmt.Sprintf("%s 미러 다시 묶기", j.slot.Name)
		p.Steps[0].Title = fmt.Sprintf("빠져 있던 %s (%s)를 %s 미러에 다시 묶습니다", t.Name, t.Model, j.slot.Name)
		p.Warnings[0] = fmt.Sprintf("%s 의 예전 내용은 지금 쓰고 있는 %s 의 내용으로 바뀝니다", t.Name, j.source.Name)
	}
	if j.first {
		p.Steps = append([]storage.Step{{Title: "앱과 공유 폴더를 잠깐 멈추고 어레이를 다시 연결합니다 (몇 분)"}}, p.Steps...)
		p.Warnings = append(p.Warnings, "이 뒤에 이 기능이 없는 예전 OpenRAID 로 되돌리면 어레이가 시작되지 않습니다")
	}
	return p, nil
}

func (b *Backend) applyMirror(ctx context.Context, p storage.Plan, report func(storage.Progress)) error {
	var mp MirrorParams
	if err := json.Unmarshal(p.Params, &mp); err != nil {
		return err
	}
	j, err := b.checkMirror(ctx, mp)
	if err != nil {
		return errors.New("aborted before touching the disk: " + err.Error())
	}
	quiet := context.WithoutCancel(ctx)
	if !j.first {
		if _, err := b.join(ctx, b.run, j.slot.Name, j.source, j.target, report); err != nil {
			return err
		}
		return b.layoutOpt.Commit(j.sc, report)
	}
	// So far the volume is used past the RAID. From here on it must go
	// through it, or the two disks would differ.
	before := b.editable()
	if err := b.Stop(ctx, report); err != nil {
		return errors.Join(err, b.Start(quiet))
	}
	// Saved first: with the mirror in the config the array starts whether or
	// not the RAID has its second disk already.
	if err := b.layoutOpt.Save(j.sc, report); err != nil {
		return errors.Join(err, b.Start(quiet))
	}
	grown, err := b.join(quiet, b.run, j.slot.Name, j.source, j.target, report)
	if err != nil && !grown {
		return errors.Join(err, shr.Close(quiet, b.run, j.slot.Name), b.layoutOpt.Save(before, report), b.Start(quiet))
	}
	return errors.Join(err, b.layoutOpt.Commit(j.sc, report))
}

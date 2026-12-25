package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/shr"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
)

// OpKeepSHR uses a Synology disk as it is, as the only data disk of a new
// array — docs/ko/design-migration.md §5.
const OpKeepSHR = "keep-shr"

// KeepSHRParams selects the disk by its by-id name.
type KeepSHRParams struct {
	ID string `json:"id"`
}

// synologyDisks returns the chosen disk, and the other half of its mirror.
func (b *Backend) synologyDisks(ctx context.Context, params json.RawMessage) ([]storage.Disk, error) {
	var kp KeepSHRParams
	if err := json.Unmarshal(params, &kp); err != nil {
		return nil, errors.New(`params must be {"id": "..."}`)
	}
	disks, err := b.lister.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range disks {
		if d.ID == kp.ID {
			return shr.Members(ctx, b.run, d, disks)
		}
	}
	return nil, errors.New("디스크를 찾을 수 없습니다")
}

func (b *Backend) planKeepSHR(ctx context.Context, params json.RawMessage) (storage.Plan, error) {
	if !b.setup.Writable {
		return storage.Plan{}, &storage.RefusedError{Reason: arrayconf.NotWritable}
	}
	disks, err := b.synologyDisks(ctx, params)
	if err != nil {
		return storage.Plan{}, &storage.RefusedError{Reason: "이어 쓸 수 없습니다: " + err.Error()}
	}
	fp, err := b.Fingerprint(ctx)
	if err != nil {
		return storage.Plan{}, err
	}
	d := disks[0]
	risk := "디스크가 고장 나면 파일을 잃습니다. 나중에 디스크 화면에서 새 디스크를 붙여 미러로 만들면 보호됩니다"
	link := "파일을 그대로 둔 채 OpenRAID 에 연결합니다. 포맷하지 않습니다"
	if len(disks) == 2 {
		risk = "디스크 하나가 고장 나도 파일은 남지만, 실수로 지운 파일은 되살리지 못합니다"
		link = fmt.Sprintf("%s 와 %s 를 묶인 그대로 OpenRAID 에 연결합니다. 포맷하지 않습니다", d.Name, disks[1].Name)
	}
	return storage.Plan{
		Op: OpKeepSHR, Fingerprint: fp,
		Title: "시놀로지 디스크 이어 쓰기",
		Steps: []storage.Step{
			{Title: fmt.Sprintf("%s (%s, %s)가 열리는지 먼저 시험합니다. 실패하면 디스크를 바꾸지 않고 멈춥니다", d.Name, d.Model, gb(d.SizeBytes))},
			{Title: "시놀로지 전용 표시를 디스크에서 지웁니다. 파일은 바뀌지 않습니다"},
			{Title: link},
		},
		Warnings: []string{
			risk,
			"헤놀로지로 다시 켜도 파일이 보이지만, 사용자별 용량 제한은 다시 설정해야 할 수 있습니다",
		},
		Confirm: "다시 구할 수 없는 파일은 다른 곳에 복사해 두었습니다",
	}, nil
}

func (b *Backend) applyKeepSHR(ctx context.Context, p storage.Plan, report func(storage.Progress)) error {
	disks, err := b.synologyDisks(ctx, p.Params)
	if err != nil {
		return err
	}
	d := disks[0]
	owner, err := shr.Try(ctx, b.run, d, report)
	if err != nil {
		return err
	}
	const slot = "disk1"
	keep := &config.SHRSlot{Owner: owner}
	if len(disks) == 2 {
		keep.Mirror = disks[1].ID
	}
	sc := config.SnapRAIDConfig{Data: []config.DataSlot{{Slot: slot, ID: d.ID, SHR: keep}}}
	if err := sc.Validate(); err != nil {
		return err
	}
	if len(disks) == 2 {
		err = shr.OpenMirror(ctx, b.run, disks, slot, true, report)
	} else {
		err = shr.Open(ctx, b.run, d, slot, true, report)
	}
	if err != nil {
		return err
	}
	if err := b.saveAndRestart(sc, report); err != nil {
		return errors.Join(err, shr.Close(context.WithoutCancel(ctx), b.run, slot))
	}
	m := "연결했습니다. 공유 화면에서 시놀로지와 같은 이름으로 공유 폴더를 만들면 파일이 보입니다"
	report(storage.Progress{Percent: 100, Message: m, LogLine: m})
	return nil
}

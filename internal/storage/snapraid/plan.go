package snapraid

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/shr"
	"github.com/openraid/openraid/internal/storage"
)

// Planned operations of this backend (design §6.2). Destructive ones
// (import, create, replace) follow in later steps.
const (
	OpStop      = "stop"       // unmount pool and disks
	OpStart     = "start"      // mount disks and pool
	OpForceSync = "force-sync" // sync although the guard refused
)

// Fingerprint hashes everything a plan's preview depends on: which disks
// exist (by id, device, size, serial), which array mounts are up, and the
// configured layout. Any change between preview and apply invalidates it.
func (b *Backend) Fingerprint(ctx context.Context) (string, error) {
	found, err := b.lister.List(ctx) // fresh, not the 30 s cache
	if err != nil {
		return "", err
	}
	var lines []string
	for _, d := range found {
		lines = append(lines, fmt.Sprintf("disk %s %s %d %s %v", d.ID, d.Device, d.SizeBytes, d.Serial, d.System))
	}
	for _, m := range append(b.members(), b.mirrors()...) {
		lines = append(lines, fmt.Sprintf("member %s %s -> %s", m.Name, m.ID, b.resolve(m.ID)))
	}
	mounts, _ := b.mounts()
	for _, dir := range append(b.memberDirs(), b.layout.Pool.Mount) {
		_, up := mounts[dir]
		lines = append(lines, fmt.Sprintf("mount %s %v", dir, up))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

func (b *Backend) memberDirs() []string {
	var out []string
	for _, m := range b.members() {
		out = append(out, m.Dir)
	}
	return out
}

// PlanOp implements storage.Planner.
func (b *Backend) PlanOp(ctx context.Context, op string, params json.RawMessage) (storage.Plan, error) {
	fp, err := b.Fingerprint(ctx)
	if err != nil {
		return storage.Plan{}, err
	}
	var p storage.Plan
	switch op {
	case OpStop:
		p, err = b.planStop()
	case OpStart:
		p, err = b.planStart()
	case OpForceSync:
		p, err = b.planForceSync(ctx)
	case OpRepair:
		p, err = b.planRepair(ctx)
	case OpAddDisk:
		p, err = b.planAddDisk(ctx, params)
	case OpReplace:
		p, err = b.planReplace(ctx, params)
	case OpRebuild:
		p, err = b.planRebuild()
	case OpParitySwap:
		p, err = b.planParitySwap(ctx, params)
	case OpCopyIn:
		p, err = b.planCopyIn(ctx, params)
	case OpNetCopyIn:
		p, err = b.planNetCopy(params)
	case OpSHRMirror:
		p, err = b.planMirror(ctx, params)
	case OpCacheCreate:
		p, err = b.planCacheCreate(ctx, params)
	case OpCacheRemove:
		p, err = b.planCacheRemove()
	default:
		return storage.Plan{}, fmt.Errorf("%w: %s", storage.ErrUnknownOp, op)
	}
	if err != nil {
		return storage.Plan{}, err
	}
	p.Op, p.Fingerprint = op, fp
	return p, nil
}

func (b *Backend) planStop() (storage.Plan, error) {
	mounts, _ := b.mounts()
	if _, up := mounts[b.layout.Pool.Mount]; !up {
		return storage.Plan{}, &storage.RefusedError{Reason: "어레이가 이미 정지되어 있습니다"}
	}
	n := 0
	for _, d := range b.memberDirs() {
		if _, ok := mounts[d]; ok {
			n++
		}
	}
	var steps []storage.Step
	if b.BeforeStop != nil {
		steps = append(steps, storage.Step{Title: "공유 폴더(SMB) 서비스 정지"})
	}
	steps = append(steps,
		storage.Step{Title: fmt.Sprintf("풀 %s 마운트 해제 (mergerfs)", b.layout.Pool.Mount)},
		storage.Step{Title: fmt.Sprintf("디스크 %d개 마운트 해제", n)})
	if b.layout.Cache != nil {
		steps = append(steps, storage.Step{Title: "SSD 풀 " + b.layout.Cache.Dir + " 마운트 해제"})
	}
	return storage.Plan{
		Title: "어레이 정지",
		Steps: steps,
		Warnings: []string{
			b.layout.Pool.Mount + " 를 쓰는 공유 폴더·앱은 다시 시작할 때까지 파일에 접근할 수 없습니다",
			"예약된 동기화·검사는 어레이가 정지된 동안 실행되지 않습니다",
		},
	}, nil
}

func (b *Backend) planStart() (storage.Plan, error) {
	mounts, _ := b.mounts()
	if _, up := mounts[b.layout.Pool.Mount]; up {
		return storage.Plan{}, &storage.RefusedError{Reason: "어레이가 이미 시작되어 있습니다"}
	}
	var present, missing []string
	for _, m := range b.members() {
		other, _ := mirrorOf(m)
		if b.resolve(m.ID) == "" && (other.ID == "" || b.resolve(other.ID) == "") {
			missing = append(missing, m.Name)
		} else {
			present = append(present, m.Name)
		}
	}
	p := storage.Plan{
		Title: "어레이 시작",
		Steps: []storage.Step{
			{Title: "snapraid.conf 와 마운트 유닛 생성"},
			{Title: "디스크 마운트: " + strings.Join(present, ", ")},
			{Title: fmt.Sprintf("풀 %s 마운트 (mergerfs)", b.layout.Pool.Mount)},
		},
	}
	if len(missing) > 0 {
		p.Warnings = append(p.Warnings, "없는 디스크를 빼고 성능 저하(degraded) 상태로 시작합니다: "+strings.Join(missing, ", "))
	}
	return p, nil
}

func (b *Backend) planForceSync(ctx context.Context) (storage.Plan, error) {
	if err := b.ready(); err != nil {
		return storage.Plan{}, &storage.RefusedError{Reason: err.Error()}
	}
	reasons, err := b.guardReasons(ctx)
	if err != nil {
		return storage.Plan{}, err
	}
	p := storage.Plan{
		Title: "강제 패리티 동기화",
		Steps: []storage.Step{
			{Title: "안전장치를 무시하고 현재 디스크 상태를 패리티에 기록", Destructive: true},
		},
		Warnings: append([]string{
			"동기화하면 사라지거나 바뀐 파일을 이전 상태로 되돌릴 수 없게 됩니다 — 디스크가 빠졌거나 실수로 지운 것이 아닌지 먼저 확인하세요",
		}, reasons...),
	}
	if len(reasons) == 0 {
		p.Warnings = append(p.Warnings, "지금은 안전장치에 걸리는 문제가 없습니다 — 일반 동기화로 충분합니다")
	}
	return p, nil
}

// ApplyOp implements storage.Planner.
func (b *Backend) ApplyOp(ctx context.Context, p storage.Plan, report func(storage.Progress)) error {
	switch p.Op {
	case OpStop:
		return b.Stop(ctx, report)
	case OpStart:
		report(storage.Progress{Indefinite: true, Message: "어레이 시작 중", LogLine: "start array"})
		return b.Start(ctx)
	case OpForceSync:
		return b.Sync(ctx, storage.SyncOptions{Force: true}, report)
	case OpRepair:
		return b.Repair(ctx, report)
	case OpAddDisk:
		return b.applyAddDisk(ctx, p, report)
	case OpReplace:
		return b.applyReplace(ctx, p, report)
	case OpRebuild:
		return b.Rebuild(ctx, report)
	case OpParitySwap:
		return b.applyParitySwap(ctx, p, report)
	case OpCopyIn:
		return b.applyCopyIn(ctx, p, report)
	case OpNetCopyIn:
		return b.applyNetCopy(ctx, p, report)
	case OpSHRMirror:
		return b.applyMirror(ctx, p, report)
	case OpCacheCreate:
		return b.applyCacheCreate(ctx, p, report)
	case OpCacheRemove:
		return b.applyCacheRemove(ctx, report)
	default:
		return fmt.Errorf("%w: %s", storage.ErrUnknownOp, p.Op)
	}
}

// Stop unmounts the pool, then every array disk. Later steps will stop
// Docker and VMs first (design §6.2).
func (b *Backend) Stop(ctx context.Context, report func(storage.Progress)) error {
	b.lockOp()
	defer b.opMu.Unlock()
	if b.BeforeStop != nil {
		report(storage.Progress{Indefinite: true, Message: "공유 폴더 서비스 정지", LogLine: "stop SMB shares"})
		if err := b.BeforeStop(ctx); err != nil {
			return fmt.Errorf("stop services using the pool: %w", err)
		}
	}
	report(storage.Progress{Indefinite: true, Message: "풀 마운트 해제", LogLine: "stop " + MountUnitName(b.layout.Pool.Mount)})
	if err := b.systemctl(ctx, "stop", MountUnitName(b.layout.Pool.Mount)); err != nil {
		return fmt.Errorf("unmount pool (is something still using %s?): %w", b.layout.Pool.Mount, err)
	}
	units := []string{}
	for _, m := range b.members() {
		units = append(units, m.Unit())
	}
	report(storage.Progress{Indefinite: true, Message: "디스크 마운트 해제", LogLine: "stop " + strings.Join(units, " ")})
	if err := b.systemctl(ctx, append([]string{"stop"}, units...)...); err != nil {
		return err
	}
	for _, d := range b.layout.Data {
		if d.SHR != nil {
			if err := shr.Close(ctx, b.run, d.Name); err != nil {
				return err
			}
		}
	}
	if err := b.stopCache(ctx); err != nil {
		return fmt.Errorf("unmount the cache (is something still using %s?): %w", config.CacheMount, err)
	}
	b.mu.Lock()
	b.startErr, b.stopped = nil, true
	b.mu.Unlock()
	slog.Info("array stopped")
	return nil
}

// guardReasons is the sync guard's check, shared by Sync and the
// force-sync preview.
func (b *Backend) guardReasons(ctx context.Context) ([]string, error) {
	b.refreshMu.Lock()
	defer b.refreshMu.Unlock()
	df, err := b.run(ctx, "snapraid", "-c", b.confPath, "diff")
	if err != nil {
		return nil, err
	}
	if df.ExitCode != 0 && df.ExitCode != 2 {
		return nil, fmt.Errorf("snapraid diff: exit %d: %s", df.ExitCode, lastLine(df.Output))
	}
	return b.reasonsFor(ParseDiff(string(df.Output))), nil
}

// reasonsFor lists what speaks against a sync. Records that a power cut left
// unequal (contentDiffers) do not: a plain sync writes them all again (tried
// with either copy the older one, then a full scrub and a restore). Many
// deleted files or an emptied disk still stop it.
func (b *Backend) reasonsFor(changes Changes) []string {
	reasons := slices.Clone(changes.Warnings)
	b.mu.Lock()
	if b.status != nil {
		for _, w := range b.status.Warnings {
			if !slices.Contains(reasons, w) { // diff and status say the same
				reasons = append(reasons, w)
			}
		}
	}
	b.mu.Unlock()
	if limit := b.cfg.Safety.MaxDeletedBeforeSync; changes.Removed > limit {
		reasons = append(reasons, fmt.Sprintf("마지막 동기화 이후 파일 %d개가 삭제됨 (한도 %d개)", changes.Removed, limit))
	}
	return slices.DeleteFunc(reasons, func(r string) bool { return r == contentDiffers })
}

package snapraid

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/storage"
)

// Schedule returns the configured maintenance schedule (defaults applied).
func (b *Backend) Schedule() (syncSpec, scrubSpec string, scrub storage.ScrubOptions) {
	s := b.cfg.Schedule
	return s.Sync, s.Scrub, storage.ScrubOptions{Percent: s.ScrubPercent, OlderThanDays: s.ScrubOlderThanDays}
}

// ready refuses maintenance unless every array disk is mounted: SnapRAID
// would otherwise fail midway or, worse, treat a missing disk as emptied.
func (b *Backend) ready() error {
	if !b.Protected() {
		return errors.New("패리티 디스크가 없어 동기화·검사를 할 수 없습니다 — 먼저 패리티 디스크를 추가하세요")
	}
	if r := b.RebuildPending(); len(r) > 0 {
		// Syncing now would write the half-restored disk into parity.
		return fmt.Errorf("%s 복구가 끝나기 전에는 동기화·검사를 할 수 없습니다", strings.Join(r, ", "))
	}
	mounts, err := b.mounts()
	if err != nil {
		return err
	}
	var missing []string
	for _, d := range b.members() {
		if _, ok := mounts[d.Dir]; !ok {
			missing = append(missing, d.Name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("array is not fully mounted (missing: %s)", strings.Join(missing, ", "))
	}
	return nil
}

// Sync updates parity. Before syncing it runs `snapraid diff` and refuses —
// unless opts.Force — when SnapRAID raised a warning (e.g. every file on a
// disk vanished) or more files were deleted than the safety limit. Syncing
// in those situations would overwrite the parity needed to get files back.
func (b *Backend) Sync(ctx context.Context, opts storage.SyncOptions, report func(storage.Progress)) error {
	if err := b.ready(); err != nil {
		return err
	}
	b.refreshMu.Lock() // no status/diff run may overlap (SnapRAID locks the array)
	err := b.sync(ctx, opts, report)
	b.refreshMu.Unlock()
	b.refreshAfter(ctx, err)
	return err
}

func (b *Backend) sync(ctx context.Context, opts storage.SyncOptions, report func(storage.Progress)) error {
	report(storage.Progress{Indefinite: true, Message: "마지막 동기화 이후 변경 사항 확인 중", LogLine: "snapraid diff"})
	df, err := b.run(ctx, "snapraid", "-c", b.confPath, "diff")
	if err != nil {
		return err
	}
	if df.ExitCode != 0 && df.ExitCode != 2 {
		return fmt.Errorf("snapraid diff: exit %d: %s", df.ExitCode, lastLine(df.Output))
	}
	changes := ParseDiff(string(df.Output))

	reasons := b.reasonsFor(changes)
	if len(reasons) > 0 && !opts.Force {
		return &storage.GuardError{Reasons: reasons}
	}

	args := []string{"-c", b.confPath}
	if len(changes.Warnings) > 0 && opts.Force {
		// SnapRAID itself refuses a sync after a disk's files all vanished
		// unless told explicitly; the user confirmed this in the UI.
		args = append(args, "--force-empty")
	}
	args = append(args, "sync")
	if changes.Pending() == 0 && len(changes.Warnings) == 0 {
		report(storage.Progress{Percent: 100, Message: "변경 사항 없음"})
	}
	return b.stream(ctx, "sync", args, report)
}

// Scrub verifies part of the array against parity.
func (b *Backend) Scrub(ctx context.Context, opts storage.ScrubOptions, report func(storage.Progress)) error {
	if err := b.ready(); err != nil {
		return err
	}
	if opts.Percent < 1 || opts.Percent > 100 {
		return fmt.Errorf("scrub percent must be 1–100, got %d", opts.Percent)
	}
	if opts.OlderThanDays < 0 {
		return errors.New("scrub age must not be negative")
	}
	b.refreshMu.Lock()
	err := b.stream(ctx, "scrub", []string{"-c", b.confPath,
		"-p", strconv.Itoa(opts.Percent), "-o", strconv.Itoa(opts.OlderThanDays), "scrub"}, report)
	b.refreshMu.Unlock()
	b.refreshAfter(ctx, err)
	return err
}

// reDamaged: "Error reading file '/mnt/disk3/a' at offset 0 for size 262144.
// Input/output error." and "0%, 0 MB   Data error in file '…' at position '0',
// diff bits 61/128" (both captured in the VM).
var reDamaged = regexp.MustCompile(`(?:Error reading file|Data error in file|Input/Output error in file) '(.+?)' at `)

// stream runs snapraid, turning progress lines into reports. Other lines are
// returned through the error on failure so the job log explains what broke.
func (b *Backend) stream(ctx context.Context, what string, args []string, report func(storage.Progress)) error {
	start := b.now()
	var last string
	full := false
	var damaged []string
	cur := storage.Progress{Indefinite: true}
	res, err := b.lineRun(ctx, func(line string) {
		if p, ok := ParseProgress(line); ok {
			cur = storage.Progress{Percent: p.Percent, BytesDone: p.MB * 1_000_000, BytesPerS: p.MBPerSec * 1_000_000, Message: strings.TrimSpace(line)}
			if p.HasETA {
				cur.ETA = time.Duration(p.ETASecond) * time.Second
			} else if cur.BytesPerS == 0 && p.Percent > 0 && p.Percent < 100 {
				// No speed from SnapRAID yet: estimate from elapsed time.
				el := b.now().Sub(start)
				cur.ETA = time.Duration(float64(el) * (100 - p.Percent) / p.Percent)
			}
			report(cur)
			return
		}
		t := strings.TrimSpace(line)
		if t == "" || strings.Contains(t, "|") { // skip the wait-time histogram
			return
		}
		last = t
		if m := reDamaged.FindStringSubmatch(t); m != nil && !slices.Contains(damaged, m[1]) {
			damaged = append(damaged, m[1])
		}
		full = full || strings.Contains(t, "Insufficient parity space") || strings.Contains(t, "No space left on device")
		// Keep the last percentage; only the message changes.
		upd := cur
		upd.Message, upd.LogLine = t, t
		report(upd)
	}, "snapraid", args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 && len(damaged) > 0 {
		list, more := damaged, ""
		if len(list) > 3 {
			list, more = list[:3], fmt.Sprintf(" 외 %d개", len(damaged)-3)
		}
		return fmt.Errorf("읽지 못하거나 내용이 달라진 파일이 있습니다: %s%s. 대시보드의 \"손상된 파일 되살리기\"로 고치고 디스크 화면에서 상태를 확인하세요. 디스크가 고장 나기 시작한 것일 수 있습니다", strings.Join(list, ", "), more)
	}
	if res.ExitCode != 0 && full {
		return errors.New("디스크에 남은 공간이 없어 동기화하지 못했습니다. 패리티 디스크에 따로 넣은 파일이 있으면 지우고, 데이터 디스크보다 작으면 더 큰 디스크로 바꾸세요. 그동안 새로 바뀐 파일은 보호되지 않습니다")
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("snapraid %s: exit %d: %s", what, res.ExitCode, last)
	}
	return nil
}

// refreshAfter updates status/diff after a sync or scrub, whatever the outcome.
func (b *Backend) refreshAfter(ctx context.Context, opErr error) {
	if errors.Is(opErr, context.Canceled) {
		ctx = context.WithoutCancel(ctx)
	}
	if err := b.Refresh(ctx); err != nil {
		slog.Warn("snapraid status after maintenance", "err", err)
	}
}

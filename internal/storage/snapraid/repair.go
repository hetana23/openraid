package snapraid

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openraid/openraid/internal/storage"
)

// OpRepair brings back the files a scrub found damaged (`snapraid -e fix`).
// Only the marked files are read and written. SnapRAID leaves a file alone
// that was changed after the last sync (tried with real files), so new work
// is never replaced by an old version.
const OpRepair = "repair"

var reRepair = regexp.MustCompile(`^(recoverable|recovered|unrecoverable) (.+)$`)
var reEscaped = regexp.MustCompile(`\\(.)`)

// repairLine reads "recovered it\'s\ b"; SnapRAID escapes names for a shell.
func repairLine(line string) (what, file string, ok bool) {
	m := reRepair.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", "", false
	}
	return m[1], reEscaped.ReplaceAllString(m[2], "$1"), true
}

// named shortens a list of files for a message.
func named(files []string) string {
	if len(files) > 5 {
		return fmt.Sprintf("%s 외 %d개", strings.Join(files[:5], ", "), len(files)-5)
	}
	return strings.Join(files, ", ")
}

func (b *Backend) planRepair(ctx context.Context) (storage.Plan, error) {
	refuse := func(s string) (storage.Plan, error) { return storage.Plan{}, &storage.RefusedError{Reason: s} }
	if err := b.ready(); err != nil {
		return refuse(err.Error())
	}
	b.refreshMu.Lock()
	res, err := b.run(ctx, "snapraid", "-c", b.confPath, "-e", "check") // reads only
	b.refreshMu.Unlock()
	if err != nil {
		return storage.Plan{}, err
	}
	var good, lost []string
	for _, l := range strings.FieldsFunc(string(res.Output), func(r rune) bool { return r == '\n' || r == '\r' }) {
		switch what, f, _ := repairLine(l); what {
		case "recoverable":
			good = append(good, f)
		case "unrecoverable":
			lost = append(lost, f)
		}
	}
	if len(good) == 0 && len(lost) == 0 {
		return refuse("되살릴 파일이 없습니다. 손상 표시가 남아 있다면 그 파일이 나중에 바뀌었거나 지워진 것입니다. 동기화한 뒤 검사하면 표시가 사라집니다")
	}
	if len(good) == 0 {
		return refuse("패리티로 되살릴 수 있는 파일이 없습니다: " + named(lost) + ". 다른 곳에 사본이 있으면 그것으로 바꾸세요")
	}
	p := storage.Plan{
		Title: "손상된 파일 되살리기",
		Steps: []storage.Step{
			{Title: fmt.Sprintf("파일 %d개의 손상된 부분을 패리티로 다시 만들어 고침: %s", len(good), named(good))},
			{Title: "고친 곳을 다시 검사"},
		},
		Warnings: []string{
			"마지막 동기화 때의 내용으로 되살립니다. 그 뒤에 직접 고친 파일은 건드리지 않습니다",
			"같은 디스크에서 손상이 또 나오면 디스크가 고장 나는 중일 수 있습니다. 디스크 화면에서 상태를 확인하세요",
		},
	}
	if len(lost) > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("되살릴 수 없는 파일 %d개는 지금 그대로 둡니다: %s", len(lost), named(lost)))
	}
	return p, nil
}

// Repair runs the plan.
func (b *Backend) Repair(ctx context.Context, report func(storage.Progress)) error {
	if err := b.ready(); err != nil {
		return err
	}
	b.refreshMu.Lock()
	err := b.repair(ctx, report)
	b.refreshMu.Unlock()
	b.refreshAfter(ctx, err)
	return err
}

func (b *Backend) repair(ctx context.Context, report func(storage.Progress)) error {
	var done, lost []string
	report(storage.Progress{Indefinite: true, Message: "손상된 파일을 되살리는 중", LogLine: "snapraid -e fix"})
	err := b.stream(ctx, "fix", []string{"-c", b.confPath, "-e", "fix"}, func(p storage.Progress) {
		switch what, f, _ := repairLine(p.LogLine); what {
		case "recovered":
			done = append(done, f)
		case "unrecoverable":
			lost = append(lost, f)
		}
		report(p)
	})
	for _, f := range lost {
		b.keepName(f)
	}
	if err != nil && (len(lost) == 0 || ctx.Err() != nil) { // it also fails when some could not be restored
		return fmt.Errorf("손상된 파일을 되살리지 못했습니다: %w", err)
	}
	slog.Info("damaged files repaired", "files", len(done), "lost", lost)
	// Clears the marks. It complains about files changed since the last
	// sync; those marks go with the next sync and scrub.
	report(storage.Progress{Indefinite: true, Message: "고친 곳을 다시 검사하는 중", LogLine: "snapraid -p bad scrub"})
	serr := b.stream(ctx, "scrub", []string{"-c", b.confPath, "-p", "bad", "scrub"}, report)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(lost) > 0 {
		return fmt.Errorf("파일 %d개를 되살렸고, %d개는 되살릴 수 없어 그대로 두었습니다: %s. 다른 곳에 사본이 있으면 그것으로 바꾸세요", len(done), len(lost), named(lost))
	}
	if serr != nil {
		slog.Warn("scrub after the repair", "err", serr)
	}
	return nil
}

// keepName undoes SnapRAID's renaming of a file it could not restore to
// <name>.unrecoverable: the content is as it was, and a film with one bad
// spot still plays.
func (b *Backend) keepName(file string) {
	if !filepath.IsLocal(file) {
		return
	}
	for _, d := range b.layout.Data {
		p := filepath.Join(b.root+d.Dir, file)
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		if _, err := os.Lstat(p + ".unrecoverable"); err != nil {
			continue
		}
		if err := os.Rename(p+".unrecoverable", p); err != nil {
			slog.Warn("name of a damaged file", "file", p, "err", err)
		}
		return
	}
}

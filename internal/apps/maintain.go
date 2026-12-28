package apps

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Resource use, image updates and appdata backups (design-docker.md §2).

// usageCache: container stats take about a second each inside dockerd,
// so List shows the last sample and refreshes it in the background.
type usageCache struct {
	mu      sync.Mutex
	at      time.Time
	running bool
	byID    map[string]Usage
}

const usageMaxAge = 10 * time.Second

// usage returns the cached samples and starts a refresh when they are old.
func (m *Manager) usage(cs []Container) map[string]Usage {
	u := &m.usageC
	u.mu.Lock()
	stale := !u.running && time.Since(u.at) > usageMaxAge
	if stale {
		u.running = true
	}
	u.mu.Unlock()
	if stale {
		var ids []string
		for _, c := range cs {
			if c.State == "running" {
				ids = append(ids, c.ID)
			}
		}
		m.Async(func() { m.sampleUsage(ids) })
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.byID
}

func (m *Manager) sampleUsage(ids []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := make(map[string]Usage, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s, err := m.Engine.Stats(ctx, id); err == nil {
				mu.Lock()
				out[id] = s
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	u := &m.usageC
	u.mu.Lock()
	u.byID, u.at, u.running = out, time.Now(), false
	u.mu.Unlock()
}

// images lists the image references in a compose file (not interpolated
// ones: "${TAG}" cannot be checked without compose).
func images(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var f composeFile
	if yaml.Unmarshal(data, &f) != nil {
		return nil
	}
	var out []string
	for _, s := range f.Services {
		if s.Image != "" && !strings.Contains(s.Image, "$") && !slices.Contains(out, s.Image) {
			out = append(out, s.Image)
		}
	}
	sort.Strings(out)
	return out
}

// splitRef splits "repo[:tag]" (a registry port is not a tag). Digest
// pinned references are never updated: ok is false.
func splitRef(ref string) (repo, tag string, ok bool) {
	if strings.Contains(ref, "@") {
		return "", "", false
	}
	slash, colon := strings.LastIndex(ref, "/"), strings.LastIndex(ref, ":")
	if colon > slash {
		return ref[:colon], ref[colon+1:], true
	}
	return ref, "latest", true
}

// imageOutdated: the registry has a newer image for ref than the local one.
func (m *Manager) imageOutdated(ctx context.Context, ref string) (bool, error) {
	if _, _, ok := splitRef(ref); !ok {
		return false, nil
	}
	local, err := m.Engine.Image(ctx, ref)
	if err != nil {
		return false, nil // not pulled yet: nothing to compare
	}
	remote, err := m.Engine.RemoteDigest(ctx, ref)
	if err != nil || remote == "" {
		return false, err
	}
	for _, d := range local.RepoDigests {
		if strings.HasSuffix(d, "@"+remote) {
			return false, nil
		}
	}
	return true, nil
}

// CheckUpdates asks the registries whether the apps' images changed. It
// only compares digests; nothing is downloaded.
func (m *Manager) CheckUpdates(ctx context.Context) error {
	if !m.engineUp(ctx) {
		return &RefusedError{Reason: "Docker 엔진이 돌고 있지 않습니다"}
	}
	found, checked := map[string]bool{}, map[string]bool{}
	var firstErr error
	for _, n := range m.Names() {
		checked[n] = true
		for _, ref := range images(filepath.Join(m.appDir(n), "compose.yaml")) {
			out, err := m.imageOutdated(ctx, ref)
			if err != nil {
				slog.Warn("update check", "app", n, "image", ref, "err", err)
				checked[n] = false
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", ref, err)
				}
			}
			if out {
				found[n] = true
			}
		}
	}
	m.mu.Lock()
	m.updates, m.checked, m.checkedAt = found, checked, time.Now()
	var fresh []string // not told yet, and not updating by themselves
	for n := range found {
		if !m.told[n] && !m.ownAutoUpdate(n, m.cfg.AutoUpdate) {
			fresh = append(fresh, n)
		}
	}
	m.told = found
	m.mu.Unlock()
	if len(fresh) > 0 && m.Notify != nil {
		slices.Sort(fresh)
		m.Notify("앱 업데이트 있음", fmt.Sprintf("새 버전이 있는 앱: %s. Docker › 내 앱에서 \"업데이트 적용\" 을 누르세요.", strings.Join(fresh, ", ")))
	}
	return firstErr
}

// UpdateStatus is when the last update check ran.
func (m *Manager) UpdateCheckedAt() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkedAt
}

// ApplyUpdate pulls the app's images and recreates its containers. If the
// app does not come up again, the previous images get their names back and
// the app is recreated from them.
func (m *Manager) ApplyUpdate(ctx context.Context, name string) error {
	if !m.exists(name) {
		return ErrNotFound
	}
	return m.backgroundFree(name, "update", func(ctx context.Context) error {
		p, err := m.ensureEngine(ctx)
		if err != nil {
			return err
		}
		old := map[string]string{}
		for _, ref := range images(filepath.Join(m.appDir(name), "compose.yaml")) {
			if img, err := m.Engine.Image(ctx, ref); err == nil {
				old[ref] = img.ID
			}
		}
		if err := m.composeLines(ctx, p, name, m.pulling(name), "pull"); err != nil {
			return fmt.Errorf("새 이미지를 받지 못했습니다 (앱은 그대로): %w", err)
		}
		oldTags := func(ctx context.Context) {
			for ref, id := range old {
				repo, tag, _ := splitRef(ref)
				if terr := m.Engine.Tag(ctx, id, repo, tag); terr != nil {
					slog.Error("rollback tag", "image", ref, "err", terr)
				}
			}
		}
		// Downloads run side by side; the containers of connected apps
		// change one after the other.
		m.stage(name, "wait")
		release, err := m.holdUpdate(ctx, name)
		if err != nil {
			oldTags(context.WithoutCancel(ctx))
			return err
		}
		defer release()
		m.stage(name, "start")
		err = m.compose(ctx, p, name, "up", "-d", "--remove-orphans")
		if err == nil {
			m.stage(name, "check")
			err = m.waitRunning(ctx, name)
		}
		if err == nil {
			m.mu.Lock()
			delete(m.updates, name)
			if m.checked == nil {
				m.checked = map[string]bool{}
			}
			m.checked[name] = true
			m.mu.Unlock()
			m.rejoin(ctx, p, name)
			return nil
		}
		m.stage(name, "undo")
		oldTags(ctx)
		if rerr := m.compose(ctx, p, name, "up", "-d", "--remove-orphans"); rerr != nil {
			return fmt.Errorf("업데이트 실패, 이전 버전으로 되돌리기도 실패: %v / %v", err, rerr)
		}
		m.rejoin(ctx, p, name)
		return fmt.Errorf("업데이트한 앱이 시작되지 않아 이전 버전으로 되돌렸습니다: %w", err)
	})
}

// UpdateAll updates every app a newer image was found for.
func (m *Manager) UpdateAll(ctx context.Context) {
	m.mu.Lock()
	var names []string
	for n := range m.updates {
		names = append(names, n)
	}
	m.mu.Unlock()
	names = slices.DeleteFunc(names, func(n string) bool { return !m.autoUpdate(n) })
	for _, n := range m.startOrder(names) {
		if m.stoppedByUser(n) {
			continue // updating starts it
		}
		if err := m.ApplyUpdate(ctx, n); err != nil {
			slog.Warn("automatic update", "app", n, "err", err)
		}
	}
}

// settle is how long an updated app must keep running to count as up.
var settle = 15 * time.Second

func (m *Manager) waitRunning(ctx context.Context, name string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(settle):
	}
	cs, err := m.Engine.Containers(ctx)
	if err != nil {
		return err
	}
	n := 0
	for _, c := range cs {
		if c.Labels["com.docker.compose.project"] != name {
			continue
		}
		n++
		if c.State != "running" {
			return fmt.Errorf("%s 컨테이너가 %s 상태입니다", c.Labels["com.docker.compose.service"], c.State)
		}
	}
	if n == 0 {
		return errors.New("컨테이너가 없습니다")
	}
	return nil
}

// backupStamp names a backup folder.
const backupStamp = "20060102-150405"

// LastBackup is the newest backup of an app (zero if none).
func (m *Manager) lastBackup(name string) time.Time {
	if m.BackupRoot == nil {
		return time.Time{}
	}
	root, err := m.BackupRoot()
	if err != nil {
		return time.Time{}
	}
	stamps := backups(filepath.Join(root, name))
	if len(stamps) == 0 {
		return time.Time{}
	}
	t, _ := time.ParseInLocation(backupStamp, stamps[len(stamps)-1], time.Local)
	return t
}

// backups lists the backup folders of one app, oldest first.
func backups(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if _, err := time.Parse(backupStamp, e.Name()); e.IsDir() && err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Backup copies every app's appdata to the array, keeping keep copies per
// app. A running app is stopped for the copy (databases are not copied
// while being written) and started again.
func (m *Manager) Backup(ctx context.Context, keep int, log func(string)) error {
	if m.BackupRoot == nil {
		return errors.New("백업 위치가 없습니다")
	}
	if keep <= 0 {
		keep = m.BackupKeep
	}
	if keep <= 0 {
		keep = 4
	}
	root, err := m.BackupRoot()
	if err != nil {
		return err
	}
	p, err := m.Locate()
	if err != nil {
		return err
	}
	up := m.engineUp(ctx)
	running := map[string]bool{}
	if up {
		if cs, err := m.Engine.Containers(ctx); err == nil {
			for _, c := range cs {
				if c.State == "running" {
					running[c.Labels["com.docker.compose.project"]] = true
				}
			}
		}
	}
	stamp := m.now().Format(backupStamp)
	var failed []string
	for _, n := range m.Names() {
		src := filepath.Join(p.AppData, n)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := m.backupOne(ctx, p, n, src, filepath.Join(root, n), stamp, keep, running[n], log); err != nil {
			log(fmt.Sprintf("%s: %v", n, err))
			failed = append(failed, n)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("백업하지 못한 앱: %s", strings.Join(failed, ", "))
	}
	return nil
}

func (m *Manager) backupOne(ctx context.Context, p Paths, name, src, dir, stamp string, keep int, running bool, log func(string)) error {
	if !m.begin(name, "backup") {
		return ErrBusy
	}
	defer func() {
		m.mu.Lock()
		delete(m.ops, name)
		m.wake()
		m.mu.Unlock()
	}()
	release, err := m.hold(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	if running {
		log(name + ": 잠깐 멈춤")
		if err := m.compose(ctx, p, name, "stop"); err != nil {
			return err
		}
		defer func() {
			if err := m.compose(context.WithoutCancel(ctx), p, name, "start"); err != nil {
				log(fmt.Sprintf("%s: 다시 시작하지 못함: %v", name, err))
			} else {
				m.rejoin(context.WithoutCancel(ctx), p, name) // a VPN the backup stopped
			}
		}()
	}
	dst := filepath.Join(dir, stamp)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	log(fmt.Sprintf("%s: %s → %s", name, src, dst))
	res, err := m.Run(ctx, "rsync", "-a", "--delete", src+"/", dst+"/")
	if err == nil && res.ExitCode != 0 && res.ExitCode != 24 { // 24: files vanished during the copy
		err = errors.New(lastLines(string(res.Output), 3))
	}
	if err != nil {
		_ = os.RemoveAll(dst) // never leave a half copy that looks like a backup
		return err
	}
	all := backups(dir)
	for len(all) > keep {
		if err := os.RemoveAll(filepath.Join(dir, all[0])); err != nil {
			return err
		}
		log(fmt.Sprintf("%s: 오래된 백업 %s 삭제", name, all[0]))
		all = all[1:]
	}
	return nil
}

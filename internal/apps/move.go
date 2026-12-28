package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// App folders left on a data disk (docs/ko/design-docker.md §3): without an
// SSD pool they live in /mnt/disk1/system/appdata; once a pool exists the
// apps use /mnt/cache/appdata, and MoveAppData brings the old folders over.

// Leftover lists the apps whose folder is still at the old place, with
// the bytes to copy. Nothing when there is no other place.
func (m *Manager) Leftover() (names []string, size int64) {
	old := m.oldAppData()
	if old == "" {
		return nil, 0
	}
	es, _ := os.ReadDir(old)
	for _, e := range es {
		if !e.IsDir() || ValidName(e.Name()) != nil {
			continue // also <app>.before-restore and the like
		}
		names = append(names, e.Name())
		size += treeSize(filepath.Join(old, e.Name()))
	}
	return names, size
}

// oldAppData is the old place when it differs from the current one.
func (m *Manager) oldAppData() string {
	if m.DiskAppData == nil {
		return ""
	}
	old := m.DiskAppData()
	p, err := m.Locate()
	if old == "" || err != nil || filepath.Clean(old) == filepath.Clean(p.AppData) {
		return ""
	}
	return old
}

// beforeMove keeps a folder an app made at the new place before its old
// one was moved there.
const beforeMove = ".before-move"

// MoveAppData moves every leftover app folder to the current place: the
// running apps stop, each folder is copied (a folder the app already made
// there is kept aside as <app>.before-move), the old copy is removed only
// after its copy succeeded, and the apps start again.
func (m *Manager) MoveAppData(ctx context.Context, log func(string)) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	old := m.oldAppData()
	names, _ := m.Leftover()
	if old == "" || len(names) == 0 {
		return &RefusedError{Reason: "옮길 앱 폴더가 없습니다"}
	}
	p, err := m.Locate()
	if err != nil {
		return err
	}
	running := map[string]bool{}
	if m.engineUp(ctx) {
		if cs, err := m.Engine.Containers(ctx); err == nil {
			for _, c := range cs {
				if c.State == "running" || c.State == "paused" {
					running[c.Labels["com.docker.compose.project"]] = true
				}
			}
		}
	}
	var failed []string
	for _, n := range names {
		if err := m.moveOne(ctx, p, old, n, running[n] && m.exists(n), log); err != nil {
			log(fmt.Sprintf("%s: %v", n, err))
			failed = append(failed, n)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("옮기지 못한 앱 폴더: %v (원래 자리에 그대로 있습니다)", failed)
	}
	return nil
}

func (m *Manager) moveOne(ctx context.Context, p Paths, old, name string, running bool, log func(string)) error {
	if !m.begin(name, "move") {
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
		_ = m.compose(ctx, p, name, "unpause")
		if err := m.compose(ctx, p, name, "stop"); err != nil {
			return err
		}
		defer func() {
			if err := m.compose(context.WithoutCancel(ctx), p, name, "up", "-d", "--remove-orphans"); err != nil {
				log(fmt.Sprintf("%s: 다시 시작하지 못함: %v", name, err))
			} else {
				m.rejoin(context.WithoutCancel(ctx), p, name)
			}
		}()
	}
	src, dst := filepath.Join(old, name), filepath.Join(p.AppData, name)
	if _, err := os.Stat(dst); err == nil {
		aside := dst + beforeMove
		if _, err := os.Stat(aside); err == nil {
			return fmt.Errorf("%s 가 이미 있습니다 — 확인하고 지운 뒤 다시 옮기세요", aside)
		}
		log(fmt.Sprintf("%s: SSD 에 이미 있던 폴더는 %s 로 둠", name, aside))
		if err := os.Rename(dst, aside); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(p.AppData, 0o775); err != nil {
		return err
	}
	log(fmt.Sprintf("%s: %s → %s", name, src, dst))
	res, err := m.Run(ctx, "rsync", "-aHAX", src+"/", dst+"/")
	if err == nil && res.ExitCode != 0 {
		err = errors.New(lastLines(string(res.Output), 3))
	}
	if err != nil {
		_ = os.RemoveAll(dst)
		if _, serr := os.Stat(dst + beforeMove); serr == nil {
			_ = os.Rename(dst+beforeMove, dst)
		}
		return err
	}
	return os.RemoveAll(src)
}

// treeSize adds up the regular files under dir.
func treeSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

package shares

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/openraid/openraid/internal/config"
)

// Files an app made as root cannot be deleted over SMB, which works as
// nobody (docs/ko/design-shares.md; seen on the NAS: Jellyfin's .trickplay
// folders). Once a day root's files in the shares are given to
// nobody:users, and the shares page can do it at once.

// appFolders hold data whose owners the apps and VMs decide (a database
// refuses to start when its files change hands): never touched, even when
// someone shares the folder.
var appFolders = []string{"appdata", "system", "domains"}

func appOwned(s config.Share) bool {
	first, _, _ := strings.Cut(strings.Trim(s.Dir(), "/"), "/")
	return slices.Contains(appFolders, first)
}

// OwnerFix is what the last daily pass changed in a share.
type OwnerFix struct {
	Fixed int
	// Others belong to an account that is neither root nor nobody. They are
	// left alone (the app that made them may need them) but told.
	Others int
	At     time.Time
}

// FixRootOwned gives what root owns at path (a folder with everything in
// it, or a file) to nobody:users. Only root's: a program that runs as root
// keeps its access whoever the owner is, one with an account of its own
// would lose it.
func FixRootOwned(ctx context.Context, path string) (int, error) {
	return fixOwners(ctx, path, func(uid uint32, _ bool) bool { return uid == 0 }, lchown, true)
}

func lchown(r *os.Root, name string) error {
	uid, gid := nobodyUID(), usersGID()
	return r.Lchown(name, uid, gid)
}

// fixOwners changes the owner of what matches (its owner, and whether that
// one may not write it); unlock also lets the owner write what is locked.
// It works inside an os.Root:
// a container can write in these folders while root walks them, and must
// not lead the walk out with a symlink.
func fixOwners(ctx context.Context, path string, match func(uid uint32, locked bool) bool, chown func(*os.Root, string) error, unlock bool) (int, error) {
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	defer r.Close()
	n := 0
	var failed error
	err = fs.WalkDir(r.FS(), filepath.Base(path), func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil // vanished meanwhile
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		// The owner must be able to change it; the rest of the mode stays.
		need := fs.FileMode(0o600)
		if d.IsDir() {
			need = 0o700
		}
		locked := fi.Mode().Perm()&need != need
		if !ok || !match(st.Uid, locked) {
			return nil
		}
		if err := chown(r, p); err != nil {
			if !os.IsNotExist(err) {
				failed = err
			}
			return nil
		}
		if locked && unlock {
			_ = r.Chmod(p, fi.Mode().Perm()|need)
		}
		n++
		return nil
	})
	if err == nil {
		err = failed
	}
	return n, err
}

// FixOwners makes everything in one share changeable over SMB now, whoever
// owns it.
func (m *Manager) FixOwners(ctx context.Context, name string) (int, error) {
	m.mu.Lock()
	i := shareIndex(m.shares, name)
	var s config.Share
	if i >= 0 {
		s = m.shares[i]
	}
	m.mu.Unlock()
	switch {
	case i < 0:
		return 0, ErrNotFound
	case appOwned(s):
		return 0, &RefusedError{Reason: "앱과 VM 의 데이터 폴더는 소유자를 바꾸지 않습니다. 앱마다 필요한 소유자가 달라 앱이 멈출 수 있습니다"}
	case s.Storage != "cache" && !m.PoolUp(), s.Storage == "cache" && !m.CacheUp():
		return 0, &RefusedError{Reason: "공유 폴더의 디스크가 연결되지 않았습니다"}
	}
	nobody := uint32(nobodyUID())
	n, err := fixOwners(ctx, m.dir(s), func(uid uint32, locked bool) bool { return uid != nobody || locked }, m.lchown(), true)
	if err == nil {
		m.mu.Lock()
		if f, ok := m.fixes[s.Name]; ok {
			f.Others = 0
			m.fixes[s.Name] = f
		}
		m.mu.Unlock()
	}
	return n, err
}

// FixAllOwners is the daily pass: what root owns in every share. A file that
// is locked stays locked: nobody can tell whether the user wanted it so.
func (m *Manager) FixAllOwners(ctx context.Context) (int, error) {
	m.mu.Lock()
	list := slices.Clone(m.shares)
	m.mu.Unlock()
	nobody := uint32(nobodyUID())
	total := 0
	var failed error
	seen := map[string]bool{} // two shares of one folder
	for _, s := range list {
		dir := m.dir(s)
		if appOwned(s) || seen[dir] || s.Storage != "cache" && !m.PoolUp() || s.Storage == "cache" && !m.CacheUp() {
			continue
		}
		seen[dir] = true
		others := 0
		n, err := fixOwners(ctx, dir, func(uid uint32, _ bool) bool {
			if uid != m.rootUID && uid != nobody {
				others++
			}
			return uid == m.rootUID
		}, m.lchown(), false)
		total += n
		if n > 0 || others > 0 || m.hasFix(s.Name) {
			m.mu.Lock()
			if m.fixes == nil {
				m.fixes = map[string]OwnerFix{}
			}
			f := OwnerFix{Fixed: n, Others: others, At: m.now()}
			if old := m.fixes[s.Name]; n == 0 {
				f.Fixed, f.At = old.Fixed, old.At // the last time something was fixed
			}
			m.fixes[s.Name] = f
			m.mu.Unlock()
		}
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if err != nil && !os.IsNotExist(err) {
			failed = err
		}
	}
	return total, failed
}

func (m *Manager) hasFix(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.fixes[name]
	return ok
}

func (m *Manager) lchown() func(*os.Root, string) error {
	if m.Lchown != nil {
		return m.Lchown
	}
	return lchown
}

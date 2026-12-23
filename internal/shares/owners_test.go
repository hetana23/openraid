package shares

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openraid/openraid/internal/config"
)

func TestFixOwners(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	m.CacheUp = func() bool { return true }
	m.FixTree = nil
	var got []string
	m.Lchown = func(_ *os.Root, p string) error { got = append(got, p); return nil }
	m.rootUID = uint32(os.Getuid())
	// The config refuses to share appdata from now on; the NAS has such a
	// share from before.
	m.shares = []config.Share{{Name: "data"}, {Name: "again", Folder: "data"}, {Name: "appdata", Storage: "cache"}, {Name: "gone"}}
	dir := filepath.Join(m.Root, "mnt/user/data")
	app := filepath.Join(m.Root, "mnt/cache/appdata/db")
	outside := filepath.Join(m.Root, "outside")
	for _, d := range []string{filepath.Join(dir, "movie/x.trickplay"), app, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "movie/x.trickplay/1.jpg"), nil, 0o444)
	os.WriteFile(filepath.Join(app, "ibdata"), nil, 0o600)
	os.WriteFile(filepath.Join(outside, "secret"), nil, 0o600)
	os.Symlink(outside, filepath.Join(dir, "link"))

	n, err := m.FixAllOwners(ctx)
	want := []string{"data", "data/movie", "data/movie/x.trickplay", "data/movie/x.trickplay/1.jpg"}
	if err != nil || n != 4 || !slices.Equal(got, want) {
		t.Fatalf("fixed %d %v, err %v; want each once, no link, no app data", n, got, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "movie/x.trickplay/1.jpg")); fi.Mode().Perm() != 0o444 {
		t.Errorf("mode %v: the daily pass must not unlock a file", fi.Mode())
	}
	if l := m.List(); l[0].OwnersFixed != 4 || l[0].OwnersFixedAt == "" || l[2].OwnersFixed != 0 {
		t.Errorf("list: %+v", l)
	}
	// Another account's files stay in the daily pass; the button takes them.
	got = nil
	m.rootUID = 12345
	if n, err := m.FixAllOwners(ctx); n != 0 || err != nil {
		t.Errorf("daily pass took another account's: %d %v", n, err)
	}
	if n, err := m.FixOwners(ctx, "data"); n != 4 || err != nil {
		t.Errorf("button: %d %v", n, err)
	}
	var r *RefusedError
	if _, err := m.FixOwners(ctx, "appdata"); !errors.As(err, &r) {
		t.Errorf("app data: %v", err)
	}
	if _, err := m.FixOwners(ctx, "nope"); err != ErrNotFound {
		t.Errorf("missing share: %v", err)
	}
	// One file, for an app's single-file data.
	m.rootUID = uint32(os.Getuid())
	if n, err := fixOwners(ctx, filepath.Join(app, "ibdata"), func(uint32, bool) bool { return true }, m.Lchown, true); n != 1 || err != nil {
		t.Errorf("file: %d %v", n, err)
	}
	m.Lchown = func(*os.Root, string) error { return os.ErrPermission }
	if _, err := m.FixOwners(ctx, "data"); err == nil {
		t.Error("a failure must be reported")
	}
}

// The button also opens files their right owner may not write; the daily
// pass leaves those (someone may want them so) and counts other accounts'.
func TestFixLockedAndOthers(t *testing.T) {
	m, _ := newManager(t)
	m.CacheUp = func() bool { return true }
	m.Lchown = func(*os.Root, string) error { return nil }
	m.shares = []config.Share{{Name: "data"}}
	dir := filepath.Join(m.Root, "mnt/user/data")
	os.MkdirAll(dir, 0o755)
	f := filepath.Join(dir, "ro")
	os.WriteFile(f, nil, 0o444)
	m.rootUID = 12345
	if n, err := m.FixAllOwners(context.Background()); n != 0 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o444 {
		t.Error("the daily pass changed a mode")
	}
	if l := m.List(); l[0].OwnersOther != 2 || l[0].OwnersFixedAt != "" {
		t.Errorf("%+v", l[0])
	}
	if _, err := m.FixOwners(context.Background(), "data"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
	if l := m.List(); l[0].OwnersOther != 0 {
		t.Error("still counted")
	}
}

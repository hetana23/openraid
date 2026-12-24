package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/storage"
)

type fixture struct {
	m    *Manager
	boot string
	rel  string // release directory
	priv ed25519.PrivateKey
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{boot: filepath.Join(root, "boot"), rel: filepath.Join(root, "release")}
	must := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Running image: slot A, serial 100.
	for _, n := range slotFiles {
		must(filepath.Join(f.boot, "images/a", n), "old "+n)
	}
	must(filepath.Join(f.boot, "images/a/VERSION"), "0.1.0\n")
	must(filepath.Join(f.boot, "images/a/SERIAL"), "100\n")
	must(filepath.Join(f.boot, "loader/entries/openraid-a.conf"), "title OpenRAID 0.1.0 (A)\nsort-key openraid\nversion 100\nlinux /images/a/vmlinuz\ninitrd /images/a/initrd.img\noptions boot=live toram live-media-path=/images/a isolcpus=2,3 quiet\n")
	must(filepath.Join(root, "cmdline"), "BOOT_IMAGE=/images/a/vmlinuz boot=live toram live-media-path=/images/a quiet\n")
	must(filepath.Join(root, "release.json"), `{"version":"0.1.0","serial":100}`)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f.priv = priv
	must(filepath.Join(root, "keys/test.pub"), base64.StdEncoding.EncodeToString(pub))

	// Release 0.2.0, serial 200.
	files := map[string]File{}
	for _, n := range slotFiles {
		data := "new " + n + strings.Repeat("x", 5000)
		must(filepath.Join(f.rel, n), data)
		sum := sha256.Sum256([]byte(data))
		files[n] = File{URL: n, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	f.writeIndex(t, Index{Releases: []Release{
		{Version: "0.0.9", Serial: 90, Files: files},
		{Version: "0.2.0", Serial: 200, Files: files, Security: true},
	}})

	f.m = New("file://" + filepath.Join(f.rel, "index.json"))
	f.m.BootDir, f.m.KeysDir = f.boot, filepath.Join(root, "keys")
	f.m.Release, f.m.Cmdline = filepath.Join(root, "release.json"), filepath.Join(root, "cmdline")
	return f
}

func (f *fixture) writeIndex(t *testing.T, ix Index) {
	b, _ := json.Marshal(ix)
	os.WriteFile(filepath.Join(f.rel, "index.json"), b, 0o644)
	os.WriteFile(filepath.Join(f.rel, "index.json.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, b))), 0o644)
}

func (f *fixture) entryFiles() []string {
	es, _ := os.ReadDir(filepath.Join(f.boot, "loader/entries"))
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestCheckStageBlessRollback(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	st := f.m.Status()
	if st.Disabled != "" || st.Running.Slot != "a" || st.Running.State != "good" || st.Other != nil {
		t.Fatalf("status = %+v", st)
	}
	rel, err := f.m.Check(ctx)
	if err != nil || rel == nil || rel.Version != "0.2.0" {
		t.Fatalf("check: %v %+v", err, rel)
	}
	var last storage.Progress
	if err := f.m.Stage(ctx, *rel, func(p storage.Progress) { last = p }); err != nil {
		t.Fatal(err)
	}
	if last.Percent != 100 {
		t.Errorf("progress %+v", last)
	}
	ent, _ := os.ReadFile(filepath.Join(f.boot, "loader/entries/openraid-b+3.conf"))
	for _, want := range []string{"version  200", "linux    /images/b/vmlinuz", "live-media-path=/images/b isolcpus=2,3"} {
		if !strings.Contains(string(ent), want) {
			t.Errorf("entry misses %q:\n%s", want, ent)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(f.boot, "images/b/rootfs.squashfs")); !strings.HasPrefix(string(b), "new ") {
		t.Error("slot B content")
	}
	if st := f.m.Status(); !st.Staged || st.Other.State != "trying" || st.Other.TriesLeft != 3 {
		t.Errorf("staged status %+v %+v", st, st.Other)
	}

	// Reboot into B: systemd-boot counted one try (b+2-1), openraidd confirms.
	os.Rename(filepath.Join(f.boot, "loader/entries/openraid-b+3.conf"), filepath.Join(f.boot, "loader/entries/openraid-b+2-1.conf"))
	os.WriteFile(f.m.Cmdline, []byte("boot=live live-media-path=/images/b\n"), 0o644)
	if ok, err := f.m.Bless(); err != nil || !ok {
		t.Fatalf("bless: %v %v", ok, err)
	}
	if got := strings.Join(f.entryFiles(), " "); got != "openraid-a.conf openraid-b.conf" {
		t.Errorf("entries after bless: %s", got)
	}
	// Manual rollback to A.
	if err := f.m.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.entryFiles(), " "); got != "openraid-a.conf openraid-b+0-1.conf" {
		t.Errorf("entries after rollback: %s", got)
	}
	// After the reboot into A: B was set aside by the user, not broken.
	os.WriteFile(f.m.Cmdline, []byte("boot=live live-media-path=/images/a\n"), 0o644)
	if st := f.m.Status(); st.Other == nil || st.Other.State != "rolledback" {
		t.Errorf("other after rollback: %+v", st.Other)
	}
	// systemd-boot used up every try: that is a failure.
	os.Rename(filepath.Join(f.boot, "loader/entries/openraid-b+0-1.conf"), filepath.Join(f.boot, "loader/entries/openraid-b+0-3.conf"))
	if st := f.m.Status(); st.Other == nil || st.Other.State != "bad" {
		t.Errorf("other after three failed boots: %+v", st.Other)
	}
}

func TestTamperedDownloadIsNotBootable(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rel, _ := f.m.Check(ctx)
	os.WriteFile(filepath.Join(f.rel, "rootfs.squashfs"), []byte("evil"+strings.Repeat("x", 5015)), 0o644)
	if err := f.m.Stage(ctx, *rel, func(storage.Progress) {}); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(f.entryFiles(), " "); got != "openraid-a.conf" {
		t.Errorf("a damaged slot must not get a boot entry: %s", got)
	}
	if _, err := os.Stat(filepath.Join(f.boot, "images/b")); !os.IsNotExist(err) {
		t.Error("no half-written slot B")
	}
}

func TestBadSignatureRefused(t *testing.T) {
	f := newFixture(t)
	os.WriteFile(filepath.Join(f.rel, "index.json"), []byte(`{"releases":[{"version":"9.9","serial":999}]}`), 0o644)
	if _, err := f.m.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "서명") {
		t.Errorf("err = %v", err)
	}
	if f.m.Status().Available != nil {
		t.Error("nothing available after a bad signature")
	}
}

func TestNoKeysDisablesUpdates(t *testing.T) {
	f := newFixture(t)
	os.RemoveAll(f.m.KeysDir)
	if st := f.m.Status(); !strings.Contains(st.Disabled, "서명 키") {
		t.Errorf("status = %+v", st)
	}
}

func TestNothingNewer(t *testing.T) {
	f := newFixture(t)
	f.writeIndex(t, Index{Releases: []Release{{Version: "0.0.9", Serial: 90}}})
	if rel, err := f.m.Check(context.Background()); err != nil || rel != nil {
		t.Errorf("rel=%+v err=%v", rel, err)
	}
	_ = time.Now
}

// The boot USB holds two images: an update replaces the spare slot's old
// one when both would not fit, and is refused before anything changes when
// even that is not enough.
func TestBootSpace(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, n := range slotFiles {
		os.MkdirAll(filepath.Join(f.boot, "images/b"), 0o755)
		os.WriteFile(filepath.Join(f.boot, "images/b", n), []byte(strings.Repeat("o", 6000)), 0o644)
	}
	os.WriteFile(filepath.Join(f.boot, "images/b/VERSION"), []byte("0.0.5\n"), 0o644)
	os.WriteFile(filepath.Join(f.boot, "loader/entries/openraid-b.conf"), []byte("version 50\n"), 0o644)
	rel, err := f.m.Check(ctx)
	if err != nil || rel == nil {
		t.Fatal(err)
	}
	// Not enough even with the spare slot: refused, slot B still bootable.
	f.m.Space = func(string) (int64, int64, error) { return 1000, 1 << 30, nil }
	if err := f.m.Stage(ctx, *rel, func(storage.Progress) {}); err == nil || !strings.Contains(err.Error(), "공간") {
		t.Fatalf("stage: %v", err)
	}
	if got := strings.Join(f.entryFiles(), " "); got != "openraid-a.conf openraid-b.conf" {
		t.Errorf("entries: %s", got)
	}
	if st := f.m.Status(); st.SpaceWarning == "" {
		t.Error("no warning")
	}
	// Enough in place of the spare slot (1 MB margin): staged.
	f.m.Space = func(string) (int64, int64, error) { return 1 << 20, 1 << 30, nil }
	if err := f.m.Stage(ctx, *rel, func(storage.Progress) {}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.boot, "images/b/VERSION")); string(b) != "0.2.0\n" {
		t.Errorf("slot B: %q", b)
	}
	// Staged with little room left: nothing more has to fit (real NAS, 2026-12-24).
	f.m.Space = func(string) (int64, int64, error) { return 1000, 1 << 30, nil }
	if st := f.m.Status(); !st.Staged || st.SpaceWarning != "" {
		t.Errorf("staged: %+v", st)
	}
	f.m.Space = func(string) (int64, int64, error) { return 1 << 30, 1 << 30, nil }
	if st := f.m.Status(); st.SpaceWarning != "" || st.BootTotal != 1<<30 {
		t.Errorf("status: %+v", st)
	}
}

// A stick made before the rename keeps its entry names and sort key: mixed
// ones would make systemd-boot pick by name, and the older version in the
// other slot only knows freeraid-* entries.
func TestLegacyStickKeepsItsEntryNames(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	dir := filepath.Join(f.boot, "loader/entries")
	old, _ := os.ReadFile(filepath.Join(dir, "openraid-a.conf"))
	os.Remove(filepath.Join(dir, "openraid-a.conf"))
	os.WriteFile(filepath.Join(dir, "freeraid-a.conf"), []byte(strings.ReplaceAll(string(old), "sort-key openraid", "sort-key freeraid")), 0o644)
	rel, err := f.m.Check(ctx)
	if err != nil || rel == nil {
		t.Fatal(err)
	}
	if err := f.m.Stage(ctx, *rel, func(storage.Progress) {}); err != nil {
		t.Fatal(err)
	}
	ent, _ := os.ReadFile(filepath.Join(dir, "freeraid-b+3.conf"))
	if !strings.Contains(string(ent), "sort-key freeraid") || !strings.Contains(string(ent), "title    OpenRAID") {
		t.Fatalf("staged entry:\n%s", ent)
	}
	os.Rename(filepath.Join(dir, "freeraid-b+3.conf"), filepath.Join(dir, "freeraid-b+2-1.conf"))
	os.WriteFile(f.m.Cmdline, []byte("boot=live live-media-path=/images/b\n"), 0o644)
	if ok, err := f.m.Bless(); err != nil || !ok {
		t.Fatalf("bless: %v %v", ok, err)
	}
	if err := f.m.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.entryFiles(), " "); got != "freeraid-a.conf freeraid-b+0-1.conf" {
		t.Errorf("entries: %s", got)
	}
}

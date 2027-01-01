package shares

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

func TestRenderConf(t *testing.T) {
	conf := RenderConf([]config.Share{
		{Name: "photos", Comment: "가족 사진", Access: config.AccessPrivate, Users: []string{"alice"}, ReadUsers: []string{"tv"}},
		{Name: "media", Access: config.AccessPublicRead, Users: []string{"alice"}},
		{Name: "drop", Access: config.AccessPublic},
		{Name: "locked", Access: config.AccessPrivate},
	}, "/mnt/user", "/boot/config/samba/smbpasswd")
	for _, want := range []string{
		"server min protocol = SMB2_10",
		"passdb backend = smbpasswd:/boot/config/samba/smbpasswd",
		"hosts allow = " + LANOnly,
		// Not nobody: the shares force nobody, who must keep an owner's rights.
		"guest account = openraid-guest",
		"[photos]\n\tpath = /mnt/user/photos\n\tcomment = 가족 사진",
		"valid users = alice tv\n\twrite list = alice",
		"[media]\n\tpath = /mnt/user/media\n\tbrowseable = yes\n\tforce user = nobody\n\tforce group = users\n\tcreate mask = 0664\n\tdirectory mask = 0775\n\tguest ok = yes\n\tread only = yes\n\twrite list = alice",
		"[drop]\n\tpath = /mnt/user/drop\n\tbrowseable = yes\n\tforce user = nobody\n\tforce group = users\n\tcreate mask = 0664\n\tdirectory mask = 0775\n\tguest ok = yes\n\tread only = no",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q in:\n%s", want, conf)
		}
	}
	// A private share without users must not fall back to "everyone".
	locked := conf[strings.Index(conf, "[locked]"):]
	if !strings.Contains(locked, "valid users = nobody") {
		t.Errorf("empty private share must admit no one:\n%s", locked)
	}
}

type fake struct {
	calls  []string
	stdin  []string
	users  map[string]bool
	passdb string
}

func newManager(t *testing.T) (*Manager, *fake) {
	t.Helper()
	root := t.TempDir()
	f := &fake{users: map[string]bool{"nobody": true}}
	cfgPath := filepath.Join(root, "openraid.yaml")
	if err := config.Save(cfgPath, config.Default()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "mnt/user"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.passdb = filepath.Join(root, "boot/samba/smbpasswd")
	m := New(config.Default(), cfgPath, true, "/mnt/user")
	m.Root = root
	m.SmbConf = filepath.Join(root, "etc/samba/smb.conf")
	m.AdiskFile = filepath.Join(root, "etc/avahi/services/timemachine.service")
	m.ExportsFile = "" // TestNFS sets it
	m.Passdb = f.passdb
	m.PoolUp = func() bool { return true }
	m.HasUser = func(n string) bool { return f.users[n] }
	m.OwnAccount = func(n string) bool { return f.users[n] && n != "nobody" && n != "backupuser" }
	m.Chown = nil
	m.Run = func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
		c := name + " " + strings.Join(args, " ")
		f.calls = append(f.calls, c)
		if name == "useradd" {
			f.users[args[len(args)-1]] = true
		}
		if name == "userdel" {
			delete(f.users, args[len(args)-1])
		}
		return sysexec.Result{}, nil
	}
	m.RunInput = func(_ context.Context, in []byte, name string, args ...string) (sysexec.Result, error) {
		f.calls = append(f.calls, name+" "+strings.Join(args, " "))
		f.stdin = append(f.stdin, string(in))
		// smbpasswd -a adds the user to the passdb file.
		if args[0] == "-a" {
			fh, _ := os.OpenFile(f.passdb, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fh.WriteString(args[len(args)-1] + ":1000:XXXX:HASH:[U          ]:LCT-0:\n")
			fh.Close()
		}
		return sysexec.Result{}, nil
	}
	return m, f
}

func TestCreateUserAndShare(t *testing.T) {
	m, f := newManager(t)
	ctx := context.Background()
	if err := m.CreateUser(ctx, "alice", "correct horse"); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(f.calls, "\n")
	if !strings.Contains(all, "--no-user-group openraid-guest") {
		t.Errorf("no guest account:\n%s", all)
	}
	if !strings.Contains(all, "useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --gid users --no-user-group alice") ||
		!strings.Contains(all, "smbpasswd -a -s alice") {
		t.Errorf("commands:\n%s", all)
	}
	if strings.Contains(all, "correct horse") || f.stdin[0] != "correct horse\ncorrect horse\n" {
		t.Error("the password must go on stdin only")
	}
	if err := m.CreateShare(ctx, config.Share{Name: "photos", Access: config.AccessPrivate, Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(m.Root, "mnt/user/photos")); err != nil || !fi.IsDir() {
		t.Error("share folder must be created")
	}
	conf, _ := os.ReadFile(m.SmbConf)
	if !strings.Contains(string(conf), "[photos]") || !strings.Contains(strings.Join(f.calls, "\n"), "systemctl reload-or-restart smbd.service") {
		t.Errorf("smb.conf / reload missing:\n%s\n%s", conf, strings.Join(f.calls, "\n"))
	}
	saved, err := config.Load(m.ConfigPath, false)
	if err != nil || len(saved.Shares) != 1 || len(saved.ShareUsers) != 1 {
		t.Errorf("saved config: %v %+v", err, saved)
	}
	u := m.Users()
	if len(u) != 1 || !u[0].HasPassword || len(u[0].Shares) != 1 {
		t.Errorf("users = %+v", u)
	}
	l := m.List()
	if len(l) != 1 || !l[0].Exists || l[0].Path != "/mnt/user/photos" {
		t.Errorf("shares = %+v", l)
	}
}

func TestExistingFolderGetsPermissionsFixed(t *testing.T) {
	m, _ := newManager(t)
	var fixed []string
	m.FixTree = func(d string) { fixed = append(fixed, d) }
	os.MkdirAll(filepath.Join(m.Root, "mnt/user/imported-USB"), 0o755)
	ctx := context.Background()
	if err := m.CreateShare(ctx, config.Share{Name: "imported-USB", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateShare(ctx, config.Share{Name: "fresh", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if len(fixed) != 1 || !strings.HasSuffix(fixed[0], "imported-USB") {
		t.Errorf("fixed = %v (only the pre-existing folder)", fixed)
	}
}

func TestDeleteShareKeepsFiles(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	if err := m.CreateShare(ctx, config.Share{Name: "media", Access: config.AccessPublicRead}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(m.Root, "mnt/user/media/movie.mkv")
	os.WriteFile(file, []byte("x"), 0o644)
	if err := m.DeleteShare(ctx, "MEDIA"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Error("deleting a share must keep its files")
	}
	if len(m.List()) != 0 {
		t.Error("share must be gone from the list")
	}
}

func TestRefusals(t *testing.T) {
	m, f := newManager(t)
	ctx := context.Background()
	f.users["backupuser"] = true // an unrelated system account
	var r *RefusedError
	for name, err := range map[string]error{
		"short password":   m.CreateUser(ctx, "bob", "short"),
		"reserved user":    m.CreateUser(ctx, "root", "long enough pw"),
		"system account":   m.CreateUser(ctx, "backupuser", "long enough pw"),
		"bad share":        m.CreateShare(ctx, config.Share{Name: "../x", Access: config.AccessPublic}),
		"unknown user":     m.CreateShare(ctx, config.Share{Name: "x", Access: config.AccessPrivate, Users: []string{"ghost"}}),
		"newline password": m.CreateUser(ctx, "carol", "aaaaaaaa\n[global]"),
	} {
		if !errors.As(err, &r) {
			t.Errorf("%s: want refusal, got %v", name, err)
		}
	}
	if err := m.CreateShare(ctx, config.Share{Name: "dup", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateShare(ctx, config.Share{Name: "DUP", Access: config.AccessPublic}); !errors.As(err, &r) {
		t.Errorf("case-insensitive duplicate: %v", err)
	}
	m.Writable = false
	if err := m.CreateShare(ctx, config.Share{Name: "y", Access: config.AccessPublic}); !errors.As(err, &r) {
		t.Errorf("read-only config: %v", err)
	}
}

func TestDeleteUserRemovesFromShares(t *testing.T) {
	m, f := newManager(t)
	ctx := context.Background()
	m.CreateUser(ctx, "alice", "long enough pw")
	m.CreateShare(ctx, config.Share{Name: "photos", Access: config.AccessPrivate, Users: []string{"alice"}})
	if err := m.DeleteUser(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if l := m.List(); len(l[0].Users) != 0 {
		t.Errorf("user still on the share: %+v", l)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "smbpasswd -x alice") || !strings.Contains(strings.Join(f.calls, "\n"), "userdel alice") {
		t.Error("samba password and account must be removed")
	}
	// Seen in the VM: the name must be usable again right away.
	if err := m.CreateUser(ctx, "alice", "another long pw"); err != nil {
		t.Errorf("re-create after delete: %v", err)
	}
}

func TestPoolDownStopsServices(t *testing.T) {
	m, f := newManager(t)
	ctx := context.Background()
	m.CreateShare(ctx, config.Share{Name: "media", Access: config.AccessPublic})
	m.PoolUp = func() bool { return false }
	f.calls = nil
	if err := m.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, "\n") != "systemctl stop smbd.service\nsystemctl stop wsdd2.service avahi-daemon.service" {
		t.Errorf("calls: %v", f.calls)
	}
}

func TestCacheShare(t *testing.T) {
	m, f := newManager(t)
	ctx := context.Background()
	share := config.Share{Name: "games", Access: config.AccessPublic, Storage: "cache"}
	// No cache pool configured: refused.
	if err := m.CreateShare(ctx, share); err == nil {
		t.Fatal("a cache share without a cache pool must be refused")
	}
	cfg, _ := config.Load(m.ConfigPath, false)
	cfg.Storage = config.StorageConfig{Backend: "snapraid", SnapRAID: &config.SnapRAIDConfig{
		Parity: []string{"ata-P"}, Data: []config.DataSlot{{Slot: "disk1", ID: "ata-A"}},
		Cache: &config.CacheConfig{Devices: []string{"nvme-Fast_SSD_123"}}}}
	if err := config.Save(m.ConfigPath, cfg); err != nil {
		t.Fatal(err)
	}
	cacheUp := false
	m.CacheUp = func() bool { return cacheUp }
	if err := m.CreateShare(ctx, config.Share{Name: "media", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateShare(ctx, share); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(m.SmbConf)
	if strings.Contains(string(conf), "[games]") {
		t.Errorf("an unmounted cache share must not be served (writes would land in RAM):\n%s", conf)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "mnt/cache/games")); err == nil {
		t.Error("no folder may be made under an unmounted /mnt/cache")
	}
	cacheUp = true
	os.MkdirAll(filepath.Join(m.Root, "mnt/cache"), 0o755) // the mount point
	f.calls = nil
	if err := m.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	conf, _ = os.ReadFile(m.SmbConf)
	if !strings.Contains(string(conf), "[games]") || !strings.Contains(string(conf), "path = /mnt/cache/games") ||
		!strings.Contains(string(conf), "path = /mnt/user/media") {
		t.Errorf("smb.conf:\n%s", conf)
	}
	if fi, err := os.Stat(filepath.Join(m.Root, "mnt/cache/games")); err != nil || !fi.IsDir() {
		t.Error("cache share folder must be created on the cache")
	}
	if fi, _ := os.Stat(filepath.Join(m.Root, "mnt/cache/games")); fi != nil && fi.Mode().Perm() != 0o775 {
		t.Errorf("share folder mode %o, want 775 (group users writes)", fi.Mode().Perm())
	}
	for _, s := range m.List() {
		if s.Name == "games" && (s.Path != "/mnt/cache/games" || s.Storage != "cache" || !s.Exists) {
			t.Errorf("list: %+v", s)
		}
		if s.Name == "media" && s.Storage != "array" {
			t.Errorf("list: %+v", s)
		}
	}
}

func TestSubFolderShare(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	var fixed []string
	m.FixTree = func(d string) { fixed = append(fixed, d) }
	movie := filepath.Join(m.Root, "mnt/user/data/movie")
	os.MkdirAll(movie, 0o755)
	os.WriteFile(filepath.Join(movie, "a.mkv"), []byte("x"), 0o644)
	if err := m.CreateShare(ctx, config.Share{Name: "data", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	info, err := m.Folder("data/movie", "array")
	if err != nil || !info.Exists || info.Entries != 1 || len(info.Overlaps) != 1 || info.Overlaps[0] != "data" {
		t.Fatalf("preview = %+v, %v", info, err)
	}
	if err := m.CreateShare(ctx, config.Share{Name: "movie", Folder: "data/movie", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(m.SmbConf)
	if !strings.Contains(string(conf), "[movie]\n\tpath = /mnt/user/data/movie") {
		t.Errorf("smb.conf:\n%s", conf)
	}
	if len(fixed) == 0 || fixed[len(fixed)-1] != movie {
		t.Errorf("fixed = %v, want the existing sub-folder", fixed)
	}
	for _, f := range []string{"system", "@docker/x", "../etc", "/mnt/user/data", "data/.hidden", "data//x", "data/"} {
		if err := m.CreateShare(ctx, config.Share{Name: "bad", Folder: f, Access: config.AccessPublic}); err == nil {
			t.Errorf("folder %q must be refused", f)
		}
	}
	if err := m.CreateShare(ctx, config.Share{Name: "deep", Folder: "nothere/x", Access: config.AccessPublic}); err == nil {
		t.Error("a folder without its parent must be refused")
	}
	// Renaming keeps the folder: nothing moves.
	if err := m.UpdateShare(ctx, "data", config.Share{Name: "everything", Access: config.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateShare(ctx, "movie", config.Share{Name: "everything", Access: config.AccessPublic}); err == nil {
		t.Error("a rename onto another share's name must be refused")
	}
	saved, _ := config.Load(m.ConfigPath, false)
	for _, s := range saved.Shares {
		if s.Name == "everything" && (s.Folder != "data" || s.Path() != "/mnt/user/data") {
			t.Errorf("renamed share = %+v", s)
		}
	}
	// A sub-folder share whose parent vanished does not stop the others
	// (without the top share, which would make its folder again).
	if err := m.DeleteShare(ctx, "everything"); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(m.Root, "mnt/user/data"))
	if err := m.Apply(ctx); err != nil {
		t.Fatalf("apply with a missing parent: %v", err)
	}
	for _, s := range m.List() {
		if s.Name == "movie" && (s.Exists || s.Folder != "data/movie") {
			t.Errorf("list: %+v", s)
		}
	}
}

func TestDrivesAreServedReadOnly(t *testing.T) {
	m, _ := newManager(t)
	m.users = []config.ShareUser{{Name: "alice"}}
	m.Drives = func() []config.Share {
		return []config.Share{{Name: "pikpak", Access: config.AccessPrivate, ReadUsers: []string{"alice", "gone"}, Storage: config.StorageDrive}}
	}
	if err := m.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(m.SmbConf)
	if err != nil {
		t.Fatal(err)
	}
	_, drive, _ := strings.Cut(string(b), "[pikpak]")
	if !strings.Contains(drive, "path = /mnt/drives/pikpak\n") || !strings.Contains(drive, "read only = yes\n\tvalid users = alice\n") || strings.Contains(drive, "write list") {
		t.Errorf("drive section:\n%s", drive)
	}
	if len(m.List()) != 0 || m.Serving() != 1 {
		t.Error("a drive is no share of the pool, but keeps Samba running")
	}
	if err := m.CreateShare(t.Context(), config.Share{Name: "PikPak", Access: config.AccessPublic}); err == nil {
		t.Error("made a share with a drive's name")
	}
}

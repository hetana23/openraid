package shares

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

// Share is a share as the API shows it.
type Share struct {
	Name      string   `json:"name"`
	Comment   string   `json:"comment"`
	Access    string   `json:"access"`
	Users     []string `json:"users"`
	ReadUsers []string `json:"readUsers"`
	Path      string   `json:"path"`
	// Folder is the path inside the pool (data/movie); usually the name.
	Folder string `json:"folder"`
	// Exists: the pool folder is there (false while the array is stopped).
	Exists bool `json:"exists"`
	// Storage: array (parity-protected pool) or cache (SSD pool).
	Storage string `json:"storage"`
	// Fields the dashboard already shows (shared with the mock inventory).
	UsedBytes uint64 `json:"usedBytes"`
	// UsageAt is when UsedBytes was measured ("" never; once a day).
	UsageAt string `json:"usageAt,omitempty"`
	// OwnersFixed: how many of root's files the daily pass last gave to
	// nobody:users, and when (owners.go).
	OwnersFixed   int    `json:"ownersFixed,omitempty"`
	OwnersFixedAt string `json:"ownersFixedAt,omitempty"`
	// OwnersOther: files of accounts other than root and nobody, which
	// Windows cannot delete either.
	OwnersOther int  `json:"ownersOther,omitempty"`
	SMB         bool `json:"smb"`
	// Recycle: deleted files stay in #recycle for RecycleDays days.
	Recycle     bool `json:"recycle"`
	RecycleDays int  `json:"recycleDays"`
	// TimeMachine: Macs can back up here, up to TimeMachineGB (0: no limit).
	TimeMachine   bool   `json:"timeMachine"`
	TimeMachineGB int    `json:"timeMachineGB"`
	NFSMode       string `json:"nfsMode"` // "", ro, rw
	// Disks: the placement rule; On: the disks that have the folder now.
	Disks    []string `json:"disks"`
	DisksOn  []string `json:"disksOn"`
	NFSHosts []string `json:"nfsHosts"`
	NFS      bool     `json:"nfs"`
	UseCache bool     `json:"useCache"`
}

// User is a share user as the API shows it (never the password).
type User struct {
	Name        string   `json:"name"`
	HasPassword bool     `json:"hasPassword"`
	Shares      []string `json:"shares"` // shares this user can open
}

// RefusedError is a request the manager will not carry out (shown to the user).
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// ErrNotFound: no share or user with that name.
var ErrNotFound = errors.New("not found")

// Manager owns smb.conf, the share users' accounts and the shares section
// of openraid.yaml.
type Manager struct {
	ConfigPath  string // the boot USB's openraid.yaml
	Writable    bool   // false when running on the built-in config
	Pool        string // pool mount, e.g. /mnt/user
	SmbConf     string // /etc/samba/smb.conf
	AdiskFile   string // /etc/avahi/services/timemachine.service
	ExportsFile string // /etc/exports.d/openraid.exports ("" no NFS)
	// DataDisks lists the array's data disks and the mounted ones' folders
	// (placement rules, placement.go); nil: none.
	DataDisks func() (names []string, dirs map[string]string)
	Passdb    string // /boot/config/samba/smbpasswd
	// Drives are the cloud drives to serve as well, read-only; nil: none.
	Drives func() []config.Share

	// Replaceable for tests.
	Run      sysexec.Runner
	RunInput func(ctx context.Context, input []byte, name string, args ...string) (sysexec.Result, error)
	PoolUp   func() bool             // is the pool mounted?
	CacheUp  func() bool             // is the cache pool mounted?
	HasUser  func(name string) bool  // does the Linux account exist?
	Chown    func(path string) error // give a new share folder to nobody:users
	// FixTree makes an existing folder usable through SMB (nobody:users,
	// 775/664). Runs in the background for big trees; nil skips it.
	FixTree func(dir string)
	// OwnAccount: the Linux account was made by OpenRAID for a share user
	// (no home, group users), so its name may be reused.
	OwnAccount   func(name string) bool
	Root         string // prefix for Pool paths (tests)
	trouble      string // Watch
	smbdSeen     bool
	smbdRestarts int
	usage        map[string]uint64   // MeasureUsage
	on           map[string][]string // disks with each share's folder (apply, MeasureUsage: never wakes disks to list)
	usageAt      time.Time
	fixes        map[string]OwnerFix          // FixAllOwners
	Lchown       func(*os.Root, string) error // owners.go; nil: nobody:users (tests)
	rootUID      uint32                       // whose files the daily pass takes: 0 (tests: their own)
	Now          func() time.Time

	mu     sync.Mutex
	shares []config.Share
	users  []config.ShareUser
}

// New returns a manager for the shares in cfg with the system defaults.
func New(cfg config.Config, configPath string, writable bool, pool string) *Manager {
	return &Manager{
		ConfigPath: configPath, Writable: writable, Pool: pool,
		SmbConf: "/etc/samba/smb.conf", Passdb: "/boot/config/samba/smbpasswd", AdiskFile: "/etc/avahi/services/timemachine.service", ExportsFile: "/etc/exports.d/openraid.exports",
		Run: sysexec.Run, RunInput: sysexec.RunInput, Now: time.Now,
		PoolUp: func() bool {
			fi, err := os.Stat(pool)
			return err == nil && fi.IsDir() && isMountPoint(pool)
		},
		CacheUp: func() bool { return isMountPoint(config.CacheMount) },
		HasUser: func(n string) bool { _, err := user.Lookup(n); return err == nil },
		Chown:   chownNobodyUsers,
		FixTree: func(dir string) { go fixTree(dir) },
		OwnAccount: func(n string) bool {
			u, err := user.Lookup(n)
			g, gerr := user.LookupGroup("users")
			return err == nil && gerr == nil && u.HomeDir == "/nonexistent" && u.Gid == g.Gid
		},
		shares: slices.Clone(cfg.Shares),
		users:  slices.Clone(cfg.ShareUsers),
	}
}

func (m *Manager) dir(s config.Share) string { return m.Root + sharePath(s, m.Pool) }

// served are the shares whose storage is mounted: a cache share while the
// cache is missing is left out of smb.conf (writes would land in RAM).
func (m *Manager) served() []config.Share {
	var out []config.Share
	for _, s := range m.shares {
		if s.Storage == "cache" && (m.CacheUp == nil || !m.CacheUp()) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// drives are the cloud drives to serve. A reader who is no longer a share
// user is left out: the name may belong to someone else later.
func (m *Manager) drives() []config.Share {
	if m.Drives == nil {
		return nil
	}
	l := m.Drives()
	for i := range l {
		l[i].ReadUsers = slices.DeleteFunc(slices.Clone(l[i].ReadUsers), func(n string) bool {
			return !slices.ContainsFunc(m.users, func(u config.ShareUser) bool { return u.Name == n })
		})
	}
	// A share made later by hand in the config wins over a drive's name.
	return slices.DeleteFunc(l, func(d config.Share) bool { return shareIndex(m.shares, d.Name) >= 0 })
}

// Serving is the number of shares reachable now (0: Samba is stopped).
func (m *Manager) Serving() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.PoolUp() {
		return 0
	}
	return len(m.served()) + len(m.drives())
}

// List returns the configured shares.
func (m *Manager) List() []Share {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Share{}
	for _, s := range m.shares {
		fi, err := os.Stat(m.dir(s))
		out = append(out, Share{Name: s.Name, Comment: s.Comment, Access: s.Access,
			Users: nonNil(s.Users), ReadUsers: nonNil(s.ReadUsers), Path: sharePath(s, m.Pool), Folder: s.Dir(), Storage: storageOf(s),
			Exists: err == nil && fi.IsDir(), SMB: true, Recycle: s.Recycle, RecycleDays: s.KeepDays(),
			TimeMachine: s.TimeMachine, TimeMachineGB: s.TimeMachineGB, NFS: s.NFS != "", NFSMode: s.NFS, NFSHosts: s.NFSHosts,
			Disks: s.Disks, DisksOn: m.on[s.Name]})
		if n, ok := m.usage[s.Name]; ok {
			out[len(out)-1].UsedBytes, out[len(out)-1].UsageAt = n, m.usageAt.Format(time.RFC3339)
		}
		if f, ok := m.fixes[s.Name]; ok {
			out[len(out)-1].OwnersOther = f.Others
			if f.Fixed > 0 {
				out[len(out)-1].OwnersFixed, out[len(out)-1].OwnersFixedAt = f.Fixed, f.At.Format(time.RFC3339)
			}
		}
	}
	return out
}

// Users returns the share users.
func (m *Manager) Users() []User {
	m.mu.Lock()
	defer m.mu.Unlock()
	withPw := m.passwordUsers()
	out := []User{}
	for _, u := range m.users {
		x := User{Name: u.Name, HasPassword: withPw[u.Name], Shares: []string{}}
		for _, s := range m.shares {
			if s.Access != config.AccessPrivate || slices.Contains(s.Users, u.Name) || slices.Contains(s.ReadUsers, u.Name) {
				x.Shares = append(x.Shares, s.Name)
			}
		}
		out = append(out, x)
	}
	return out
}

// passwordUsers reads the user names from the smbpasswd file.
func (m *Manager) passwordUsers() map[string]bool {
	out := map[string]bool{}
	f, err := os.Open(m.Passdb)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if n, _, ok := strings.Cut(sc.Text(), ":"); ok && n != "" && !strings.HasPrefix(n, "#") {
			out[n] = true
		}
	}
	return out
}

// Apply makes the system match the config: accounts, folders, smb.conf and
// the SMB services. Called at start, after the array starts, and after
// every change. With the pool down the services are stopped, so an empty
// mount point is never shared (writes would land in RAM).
func (m *Manager) Apply(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apply(ctx)
}

func (m *Manager) apply(ctx context.Context) error {
	if err := m.ensureAccount(ctx, GuestAccount); err != nil {
		return err
	}
	for _, u := range m.users {
		if err := m.ensureAccount(ctx, u.Name); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(m.Passdb), 0o700); err != nil {
		return fmt.Errorf("samba password directory: %w", err)
	}
	served, drives := m.served(), m.drives()
	if err := writeAtomic(m.SmbConf, []byte(RenderConf(slices.Concat(served, drives), m.Pool, m.Passdb))); err != nil {
		return err
	}
	if m.AdiskFile != "" {
		// avahi reads its service folder again by itself.
		if ad := RenderAdisk(served); ad != "" {
			if err := writeAtomic(m.AdiskFile, []byte(ad)); err != nil {
				slog.Warn("Time Machine announcement", "err", err)
			}
		} else {
			_ = os.Remove(m.AdiskFile)
		}
	}
	up := m.PoolUp()
	if len(served)+len(drives) == 0 || !up {
		return m.stop(ctx)
	}
	for _, s := range served {
		m.place(s) // before the pool makes the folder on a disk of its choice
		if err := m.ensureDir(s); err != nil {
			return err
		}
	}
	if err := m.systemctl(ctx, "reload-or-restart", "smbd.service"); err != nil {
		return err
	}
	m.on = map[string][]string{}
	for _, s := range served {
		m.on[s.Name] = m.disksOn(s)
	}
	m.applyNFS(ctx, served, true)
	// Discovery is a convenience: a failure must not fail the change.
	if err := m.systemctl(ctx, append([]string{"start"}, discoveryUnits...)...); err != nil {
		slog.Warn("network discovery for shares", "err", err)
	}
	return nil
}

// discoveryUnits announce the NAS on the network (Windows, macOS).
var discoveryUnits = []string{"wsdd2.service", "avahi-daemon.service"}

// Stop stops the SMB and NFS services (before the array is stopped).
func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stop(ctx)
}

func (m *Manager) stop(ctx context.Context) error {
	m.applyNFS(ctx, nil, false)
	if err := m.systemctl(ctx, "stop", "smbd.service"); err != nil {
		return err
	}
	// Discovery is optional; a missing unit must not block stopping the array.
	if err := m.systemctl(ctx, append([]string{"stop"}, discoveryUnits...)...); err != nil {
		slog.Warn("stop network discovery", "err", err)
	}
	return nil
}

func (m *Manager) ensureAccount(ctx context.Context, name string) error {
	if m.HasUser(name) {
		return nil
	}
	return m.cmd(ctx, "useradd", "--system", "--no-create-home", "--home-dir", "/nonexistent",
		"--shell", "/usr/sbin/nologin", "--gid", "users", "--no-user-group", name)
}

func (m *Manager) ensureDir(s config.Share) error {
	d := m.dir(s)
	if fi, err := os.Stat(d); err == nil && fi.IsDir() {
		return nil
	}
	// A share of a sub-folder (data/movie) whose parent is gone is left
	// as it is (shown as missing): it must not stop the other shares.
	if strings.Contains(s.Dir(), "/") {
		if _, err := os.Stat(filepath.Dir(d)); err != nil {
			slog.Warn("share folder's parent is missing", "share", s.Name, "folder", s.Dir())
			return nil
		}
	}
	if err := os.Mkdir(d, 0o775); err != nil && !os.IsExist(err) {
		return fmt.Errorf("create share folder %s: %w", d, err)
	}
	// Share users reach the folder through the "users" group; the umask
	// (022) would leave it 0755 and Samba then denies writes (seen in the
	// VM on a new cache share: check_parent_access ACCESS_DENIED).
	if err := os.Chmod(d, 0o775); err != nil {
		return err
	}
	if m.Chown != nil {
		return m.Chown(d)
	}
	return nil
}

func (m *Manager) systemctl(ctx context.Context, args ...string) error {
	return m.cmd(ctx, "systemctl", args...)
}

func (m *Manager) cmd(ctx context.Context, name string, args ...string) error {
	r, err := m.Run(ctx, name, args...)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("%s %s: exit %d: %s", name, strings.Join(args, " "), r.ExitCode, strings.TrimSpace(string(r.Output)))
	}
	return nil
}

// change validates and saves an edited share/user list, then applies it.
func (m *Manager) change(ctx context.Context, edit func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error)) error {
	if !m.Writable {
		return &RefusedError{Reason: "부팅 USB의 설정을 쓸 수 없어 변경을 저장할 수 없습니다 (내장 설정으로 동작 중)"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	shares, users, err := edit(slices.Clone(m.shares), slices.Clone(m.users))
	if err != nil {
		return err
	}
	cfg, err := config.Load(m.ConfigPath, false)
	if err != nil {
		return fmt.Errorf("read %s: %w", m.ConfigPath, err)
	}
	cfg.Shares, cfg.ShareUsers = shares, users
	if err := cfg.Validate(); err != nil {
		return &RefusedError{Reason: err.Error()}
	}
	if err := config.Save(m.ConfigPath, cfg); err != nil {
		return err
	}
	m.shares, m.users = shares, users
	return m.apply(ctx)
}

func shareIndex(shares []config.Share, name string) int {
	return slices.IndexFunc(shares, func(s config.Share) bool { return strings.EqualFold(s.Name, name) })
}

// CreateShare adds a share. An existing folder (e.g. one made by copy-in,
// or a sub-folder such as data/movie) is shared as it is.
func (m *Manager) CreateShare(ctx context.Context, s config.Share) error {
	if err := config.ValidShareName(s.Name); err != nil {
		return &RefusedError{Reason: err.Error()}
	}
	if s.Folder == s.Name {
		s.Folder = "" // the default: keep the config short
	}
	if s.Folder != "" {
		if err := config.ValidShareFolder(s.Folder, s.Storage); err != nil {
			return &RefusedError{Reason: err.Error()}
		}
		if _, err := os.Stat(filepath.Dir(m.dir(s))); err != nil {
			return &RefusedError{Reason: fmt.Sprintf("폴더 %s 의 상위 폴더가 없습니다", s.Folder)}
		}
	}
	_, statErr := os.Stat(m.dir(s))
	existed := statErr == nil
	err := m.change(ctx, func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error) {
		if shareIndex(shares, s.Name) >= 0 {
			return nil, nil, &RefusedError{Reason: fmt.Sprintf("공유 %s가 이미 있습니다", s.Name)}
		}
		if m.Drives != nil && shareIndex(m.Drives(), s.Name) >= 0 {
			return nil, nil, &RefusedError{Reason: fmt.Sprintf("같은 이름의 외부 드라이브가 있습니다: %s", s.Name)}
		}
		return append(shares, s), users, nil
	})
	// A folder that was there before (copied in, made by hand) may belong to
	// root: SMB writes as nobody, so hand the tree over (seen in the VM:
	// "access denied" on a share over an existing root-owned folder).
	if err == nil && existed && m.FixTree != nil {
		m.FixTree(m.dir(s))
	}
	return err
}

// UpdateShare replaces a share's settings. The folder and the storage stay
// (moving them would leave the files behind); the name may change: only
// what Windows shows changes, the folder is kept. An empty name keeps it.
func (m *Manager) UpdateShare(ctx context.Context, name string, s config.Share) error {
	if s.Name != "" {
		if err := config.ValidShareName(s.Name); err != nil {
			return &RefusedError{Reason: err.Error()}
		}
	}
	return m.change(ctx, func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error) {
		i := shareIndex(shares, name)
		if i < 0 {
			return nil, nil, ErrNotFound
		}
		old := shares[i]
		if s.Name == "" {
			s.Name = old.Name
		}
		if j := shareIndex(shares, s.Name); j >= 0 && j != i {
			return nil, nil, &RefusedError{Reason: fmt.Sprintf("공유 %s가 이미 있습니다", s.Name)}
		}
		if s.Name != old.Name && m.Drives != nil && shareIndex(m.Drives(), s.Name) >= 0 {
			return nil, nil, &RefusedError{Reason: fmt.Sprintf("같은 이름의 외부 드라이브가 있습니다: %s", s.Name)}
		}
		s.Storage, s.Folder = old.Storage, old.Dir()
		if s.Folder == s.Name {
			s.Folder = ""
		}
		shares[i] = s
		return shares, users, nil
	})
}

// FolderInfo is what sharing a folder would do, shown before it is shared.
type FolderInfo struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Entries int    `json:"entries"` // files and folders whose owner would be set (capped)
	More    bool   `json:"more"`    // more than Entries
	// Overlaps names the shares that contain this folder or lie inside it.
	Overlaps []string `json:"overlaps"`
}

// maxCount bounds the walk behind the preview (it must answer quickly).
const maxCount = 100000

// Folder describes a folder before it becomes a share.
func (m *Manager) Folder(folder, storage string) (FolderInfo, error) {
	if storage == "array" {
		storage = ""
	}
	if err := config.ValidShareFolder(folder, storage); err != nil {
		return FolderInfo{}, &RefusedError{Reason: err.Error()}
	}
	s := config.Share{Name: "x", Folder: folder, Storage: storage}
	info := FolderInfo{Path: sharePath(s, m.Pool), Overlaps: []string{}}
	m.mu.Lock()
	for _, o := range m.shares {
		if storageOf(o) == storageOf(s) && overlaps(o.Dir(), folder) {
			info.Overlaps = append(info.Overlaps, o.Name)
		}
	}
	m.mu.Unlock()
	d := m.dir(s)
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
		return info, nil
	}
	info.Exists = true
	_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == d {
			return nil
		}
		if info.Entries >= maxCount {
			info.More = true
			return fs.SkipAll
		}
		info.Entries++
		return nil
	})
	return info, nil
}

// overlaps: one folder is the other or lies inside it (case-insensitive,
// like the share names, since Windows users see both).
func overlaps(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// DeleteShare stops sharing the folder. The folder and its files stay.
func (m *Manager) DeleteShare(ctx context.Context, name string) error {
	return m.change(ctx, func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error) {
		i := shareIndex(shares, name)
		if i < 0 {
			return nil, nil, ErrNotFound
		}
		return slices.Delete(shares, i, i+1), users, nil
	})
}

func checkPassword(pw string) error {
	switch {
	case len(pw) < 8:
		return &RefusedError{Reason: "비밀번호는 8자 이상이어야 합니다"}
	case len(pw) > 128 || strings.ContainsAny(pw, "\n\r\x00"):
		return &RefusedError{Reason: "비밀번호는 128자 이하의 한 줄이어야 합니다"}
	}
	return nil
}

// CreateUser adds a share user with a password.
func (m *Manager) CreateUser(ctx context.Context, name, password string) error {
	if err := config.ValidUserName(name); err != nil {
		return &RefusedError{Reason: err.Error()}
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	m.mu.Lock()
	known := slices.ContainsFunc(m.users, func(u config.ShareUser) bool { return u.Name == name })
	m.mu.Unlock()
	if known {
		return &RefusedError{Reason: fmt.Sprintf("사용자 %s가 이미 있습니다", name)}
	}
	if m.HasUser(name) && (m.OwnAccount == nil || !m.OwnAccount(name)) {
		// A system account of that name exists and is not ours.
		return &RefusedError{Reason: fmt.Sprintf("%s는 시스템에서 이미 쓰는 이름입니다", name)}
	}
	if err := m.change(ctx, func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error) {
		return shares, append(users, config.ShareUser{Name: name}), nil
	}); err != nil {
		return err
	}
	return m.setPassword(ctx, name, password, true)
}

// SetPassword changes a share user's password.
func (m *Manager) SetPassword(ctx context.Context, name, password string) error {
	if err := checkPassword(password); err != nil {
		return err
	}
	m.mu.Lock()
	known := slices.ContainsFunc(m.users, func(u config.ShareUser) bool { return u.Name == name })
	m.mu.Unlock()
	if !known {
		return ErrNotFound
	}
	return m.setPassword(ctx, name, password, !m.passwordUsers()[name])
}

func (m *Manager) setPassword(ctx context.Context, name, password string, add bool) error {
	args := []string{"-s", name}
	if add {
		args = []string{"-a", "-s", name}
	}
	// The password goes on stdin only (twice: new + confirm).
	r, err := m.RunInput(ctx, []byte(password+"\n"+password+"\n"), "smbpasswd", args...)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("smbpasswd %s: exit %d: %s", name, r.ExitCode, strings.TrimSpace(string(r.Output)))
	}
	return nil
}

// DeleteUser removes a share user from every share and from Samba. The
// Linux account goes away at the next boot (the OS runs from RAM).
func (m *Manager) DeleteUser(ctx context.Context, name string) error {
	err := m.change(ctx, func(shares []config.Share, users []config.ShareUser) ([]config.Share, []config.ShareUser, error) {
		i := slices.IndexFunc(users, func(u config.ShareUser) bool { return u.Name == name })
		if i < 0 {
			return nil, nil, ErrNotFound
		}
		for j := range shares {
			shares[j].Users = slices.DeleteFunc(slices.Clone(shares[j].Users), func(u string) bool { return u == name })
			shares[j].ReadUsers = slices.DeleteFunc(slices.Clone(shares[j].ReadUsers), func(u string) bool { return u == name })
		}
		return shares, slices.Delete(users, i, i+1), nil
	})
	if err != nil {
		return err
	}
	if m.passwordUsers()[name] {
		if r, err := m.Run(ctx, "smbpasswd", "-x", name); err != nil || r.ExitCode != 0 {
			slog.Warn("remove samba password", "user", name, "err", err, "out", strings.TrimSpace(string(r.Output)))
		}
	}
	// The account would vanish at the next boot anyway (RAM OS); remove it
	// now so the name can be used again right away.
	if m.HasUser(name) && m.OwnAccount != nil && m.OwnAccount(name) {
		if r, err := m.Run(ctx, "userdel", name); err != nil || r.ExitCode != 0 {
			slog.Warn("remove share user account", "user", name, "err", err)
		}
	}
	return nil
}

func storageOf(s config.Share) string {
	if s.Storage == "cache" {
		return "cache"
	}
	return "array"
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func writeAtomic(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// isMountPoint compares the device of p with its parent's.
func isMountPoint(p string) bool {
	a, err1 := os.Stat(p)
	b, err2 := os.Stat(filepath.Dir(p))
	if err1 != nil || err2 != nil {
		return false
	}
	return devOf(a) != devOf(b)
}

// fixTree gives every file under dir to nobody:users with group write
// (directories 0775, files 0664 keeping execute bits). Symlinks are skipped.
func fixTree(dir string) {
	start := time.Now()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		mode := fs.FileMode(0o664) | info.Mode().Perm()&0o111
		if d.IsDir() {
			mode = 0o775
		}
		if err := chownNobodyUsers(p); err == nil {
			_ = os.Chmod(p, mode)
		}
		n++
		return nil
	})
	slog.Info("share permissions fixed", "dir", dir, "entries", n, "took", time.Since(start).Round(time.Millisecond), "err", err)
}

// ChownNobodyUsers gives p to nobody:users (the owner of everything shared).
func ChownNobodyUsers(p string) error { return chownNobodyUsers(p) }

func chownNobodyUsers(p string) error {
	uid, gid := 65534, 100
	if u, err := user.Lookup("nobody"); err == nil {
		uid, _ = strconv.Atoi(u.Uid)
	}
	if g, err := user.LookupGroup("users"); err == nil {
		gid, _ = strconv.Atoi(g.Gid)
	}
	return os.Chown(p, uid, gid)
}

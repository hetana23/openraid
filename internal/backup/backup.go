// Package backup saves the NAS's settings to one file and brings them back
// — docs/ko/design-settings.md §9.
//
// Restoring must not cost data or access. Disks are never reassigned on a
// running array, and on a new boot USB only when every disk is there and
// its label still says the role the backup gives it (roles may have changed
// since). The admin account, addresses, firewall and web UI ports stay as
// they are, so the browser that restores stays connected.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/drives"
	"github.com/openraid/openraid/internal/replica"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/version"
)

const (
	configName   = "openraid.yaml"
	legacyConfig = "freeraid.yaml" // backups made before the rename
	manifestName = "manifest.json"
	maxFile      = 1 << 20
	maxFiles     = 2000
	maxTotal     = 32 << 20 // unpacked: a small upload must not fill the memory
)

// included are the files of the settings folder that go into a backup, and
// the only ones a restore writes. Left out on purpose: the admin password
// (admin.*), session and recovery keys, SSH host keys, the passwords of the
// backup jobs (backup-jobs/*.secret) and the cloud drives (drives/*.secret).
var included = regexp.MustCompile(`^(openraid\.yaml|freeraid\.yaml|notifications\.yaml|samba/smbpasswd|ssh/authorized_keys|apps/[a-z0-9][a-z0-9_-]{0,62}/(compose\.yaml|\.env|stopped)|vms/[a-z0-9][a-z0-9-]{0,30}\.yaml|backup-jobs/[a-z0-9][a-z0-9_-]{0,62}\.yaml|drives/[a-z0-9][a-z0-9_-]{0,30}\.yaml)$`)

// tlsFiles are the user's own certificate and domain (only when asked for).
var tlsFiles = regexp.MustCompile(`^tls/(custom-cert\.pem|custom-key\.pem|acme-account\.pem|domain\.yaml)$`)

// Manifest describes a backup.
type Manifest struct {
	Format   int       `json:"format"`
	Created  time.Time `json:"created"`
	Hostname string    `json:"hostname"`
	Version  string    `json:"version"`
}

// Create writes a backup of the settings folder dir.
func Create(w io.Writer, dir string, withTLS bool, m Manifest) error {
	m.Format, m.Version = 1, version.Version
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: m.Created}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	mj, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := add(manifestName, mj); err != nil {
		return err
	}
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if !included.MatchString(rel) && !(withTLS && tlsFiles.MatchString(rel)) {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return add(rel, data)
	})
	return errors.Join(err, tw.Close(), gz.Close())
}

// Archive is a backup that was read and checked.
type Archive struct {
	Manifest Manifest
	Config   config.Config
	files    map[string][]byte // without openraid.yaml
}

// ErrNotBackup: the file is something else, damaged or too new.
var ErrNotBackup = errors.New("OpenRAID 설정 백업 파일이 아니거나 손상됐습니다")

// Read checks an uploaded backup; files it does not know are ignored.
func Read(r io.Reader) (*Archive, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, ErrNotBackup
	}
	a := &Archive{files: map[string][]byte{}}
	tr := tar.NewReader(gz)
	total := 0
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || n > maxFiles || h.Size > maxFile {
			return nil, ErrNotBackup
		}
		if h.Typeflag != tar.TypeReg || !(h.Name == manifestName || included.MatchString(h.Name) || tlsFiles.MatchString(h.Name)) {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxFile))
		if err != nil {
			return nil, ErrNotBackup
		}
		if total += len(data); total > maxTotal {
			return nil, ErrNotBackup
		}
		a.files[h.Name] = data
	}
	if a.files[configName] == nil && a.files[legacyConfig] != nil {
		a.files[configName] = a.files[legacyConfig]
	}
	delete(a.files, legacyConfig)
	if json.Unmarshal(a.files[manifestName], &a.Manifest) != nil || a.Manifest.Format == 0 || a.files[configName] == nil {
		return nil, ErrNotBackup
	}
	if a.Manifest.Format > 1 {
		return nil, errors.New("더 새로운 OpenRAID 에서 만든 백업입니다 — 먼저 업데이트하세요")
	}
	tmp, err := os.CreateTemp("", "openraid-restore-*.yaml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(a.files[configName])
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return nil, err
	}
	if a.Config, err = config.Load(tmp.Name(), false); err != nil {
		return nil, fmt.Errorf("백업 안의 설정이 올바르지 않습니다: %w", err)
	}
	delete(a.files, manifestName)
	delete(a.files, configName)
	return a, nil
}

// Preview says what a restore does.
type Preview struct {
	Manifest
	Restores []string `json:"restores"`
	Keeps    []string `json:"keeps"`
	Warnings []string `json:"warnings"`
}

// Plan merges the backup into the current settings.
func (a *Archive) Plan(cur config.Config, disks []storage.Disk) (Preview, config.Config) {
	p := Preview{Manifest: a.Manifest, Restores: []string{}, Warnings: []string{},
		Keeps: []string{"관리자 계정과 비밀번호", "IP 주소, 방화벽, 관리 화면 포트 (접속이 끊기지 않게)"}}
	b, next := a.Config, cur
	does := func(f string, v ...any) { p.Restores = append(p.Restores, fmt.Sprintf(f, v...)) }
	warn := func(f string, v ...any) { p.Warnings = append(p.Warnings, fmt.Sprintf(f, v...)) }

	// Server (ports, firewall, login) and addresses stay.
	next.System = b.System
	next.System.Network, next.System.Metrics = cur.System.Network, cur.System.Metrics
	next.SSH, next.Apps = b.SSH, b.Apps
	does("서버 이름, 시간대, SSH 설정")

	next.Storage = cur.Storage
	if hasArray(cur) {
		p.Keeps = append(p.Keeps, "디스크 구성 (지금 어레이 그대로)")
		if hasArray(b) {
			next.Storage.SnapRAID = behaviour(*cur.Storage.SnapRAID, *b.Storage.SnapRAID)
			does("동기화·검사 일정과 디스크 동작")
		}
	} else if hasArray(b) {
		if why := fits(*b.Storage.SnapRAID, disks); why != "" {
			warn("어레이는 되살리지 않습니다: %s. 나머지 설정만 복원합니다", why)
		} else {
			next.Storage = b.Storage
			does("어레이 구성: 디스크 %d개 (포맷하지 않고 그대로 연결)", len(b.Storage.SnapRAID.Parity)+len(b.Storage.SnapRAID.Data))
		}
	}

	next.Shares, next.ShareUsers = slices.Clone(b.Shares), b.ShareUsers
	if next.Storage.SnapRAID == nil || next.Storage.SnapRAID.Cache == nil {
		next.Shares = slices.DeleteFunc(next.Shares, func(s config.Share) bool {
			if s.Storage == "cache" {
				warn("SSD 풀이 없어 SSD 풀 공유 %s 는 복원하지 않습니다", s.Name)
			}
			return s.Storage == "cache"
		})
	}
	does("공유 폴더 %d개, 공유 사용자 %d명", len(next.Shares), len(next.ShareUsers))
	for _, s := range cur.Shares {
		if !slices.ContainsFunc(next.Shares, func(x config.Share) bool { return x.Name == s.Name }) {
			warn("백업에 없는 공유 %s 는 공유 목록에서 빠집니다 (파일은 그대로 남음)", s.Name)
		}
	}
	apps := 0
	for n := range a.files {
		if strings.HasSuffix(n, "/compose.yaml") {
			apps++
		}
	}
	if apps > 0 {
		does("앱 %d개의 설정 (앱 데이터는 들어 있지 않음)", apps)
	}
	n := 0
	for f := range a.files {
		if strings.HasPrefix(f, "vms/") {
			n++
		}
	}
	if n > 0 {
		does("가상 머신 %d개의 설정 (디스크는 들어 있지 않음)", n)
	}
	if a.files["notifications.yaml"] != nil {
		does("알림 설정")
	}
	if a.files["tls/custom-cert.pem"] != nil {
		does("내 HTTPS 인증서")
	}
	if a.files["tls/domain.yaml"] != nil {
		does("도메인 연결 (인증서 자동 갱신)")
	}
	return p, next
}

// jobs prepares the backup jobs for the settings folder dir. One that is there
// unchanged goes on as it is; the others come back paused (replica.Job).
func (a *Archive) jobs(dir string, p *Preview) {
	var paused, noPassword []string
	n := 0
	for _, f := range slices.Sorted(maps.Keys(a.files)) {
		base, ok := strings.CutPrefix(f, "backup-jobs/")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(base, ".yaml")
		if old, err := os.ReadFile(filepath.Join(dir, f)); err == nil && bytes.Equal(old, a.files[f]) {
			n++
			continue
		}
		j, data, err := replica.Restored(name, a.files[f])
		if err != nil {
			delete(a.files, f)
			p.Warnings = append(p.Warnings, fmt.Sprintf("백업 작업 %s 는 복원하지 않습니다: %v", name, err))
			continue
		}
		a.files[f] = data
		n++
		if j.Paused {
			paused = append(paused, name)
		}
		if _, err := os.Stat(filepath.Join(dir, "backup-jobs", name+".secret")); err != nil && j.User != "" {
			noPassword = append(noPassword, name)
		}
	}
	if n > 0 {
		p.Restores = append(p.Restores, fmt.Sprintf("다른 NAS 로 백업하는 작업 %d개", n))
	}
	if len(paused) > 0 {
		p.Warnings = append(p.Warnings, "백업 작업 "+strings.Join(paused, ", ")+" 은(는) 일정을 멈춘 채 복원합니다. 공유 폴더에 파일이 제대로 있는지 확인한 뒤, 설정 › 백업·복원에서 편집을 열어 저장하면 다시 시작합니다")
	}
	if len(noPassword) > 0 {
		p.Warnings = append(p.Warnings, "백업 작업 "+strings.Join(noPassword, ", ")+" 의 비밀번호는 백업 파일에 없습니다. 편집에서 다시 넣으세요")
	}
}

// drives checks the cloud drives; their passwords are not in a backup.
func (a *Archive) drives(dir string, p *Preview) {
	var noPassword []string
	n := 0
	for _, f := range slices.Sorted(maps.Keys(a.files)) {
		base, ok := strings.CutPrefix(f, "drives/")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(base, ".yaml")
		d, err := drives.Restored(name, a.files[f])
		if err != nil {
			delete(a.files, f)
			p.Warnings = append(p.Warnings, fmt.Sprintf("외부 드라이브 %s 는 복원하지 않습니다: %v", name, err))
			continue
		}
		n++
		if drives.NeedsPassword(filepath.Join(dir, "drives"), d) {
			noPassword = append(noPassword, name)
		}
	}
	if n > 0 {
		p.Restores = append(p.Restores, fmt.Sprintf("외부 드라이브 %d개", n))
	}
	if len(noPassword) > 0 {
		p.Warnings = append(p.Warnings, "외부 드라이브 "+strings.Join(noPassword, ", ")+" 의 비밀번호는 백업 파일에 없습니다. 공유 화면의 편집에서 다시 넣으세요")
	}
}

func hasArray(c config.Config) bool {
	return c.Storage.Backend == "snapraid" && c.Storage.SnapRAID != nil && len(c.Storage.SnapRAID.Data) > 0
}

// behaviour is cur's disks with b's settings.
func behaviour(cur, b config.SnapRAIDConfig) *config.SnapRAIDConfig {
	mount := cur.Pool.Mount
	cur.Schedule, cur.Safety, cur.Pool = b.Schedule, b.Safety, b.Pool
	cur.Pool.Mount = mount
	cur.Autostart, cur.SpindownMinutes, cur.Filesystem = b.Autostart, b.SpindownMinutes, b.Filesystem
	return &cur
}

// fits says why the disks at hand are not the backup's array ("" if they
// are). The label OpenRAID gave a disk names its slot; after a replace or a
// parity move an old backup would mount a parity disk as data.
func fits(sc config.SnapRAIDConfig, disks []storage.Disk) string {
	if len(sc.Rebuild) > 0 {
		return "백업할 때 디스크 복구가 끝나지 않은 상태였습니다"
	}
	check := func(id, slot string) string {
		i := slices.IndexFunc(disks, func(d storage.Disk) bool { return d.ID == id })
		if i < 0 {
			return fmt.Sprintf("%s 디스크가 연결돼 있지 않습니다 (%s)", slot, id)
		}
		want := "FR-" + strings.ToUpper(slot)
		if !slices.ContainsFunc(disks[i].Partitions, func(p storage.Partition) bool { return p.Label == want }) {
			return fmt.Sprintf("%s 디스크(%s)의 역할이 백업 뒤에 바뀌었거나 확인할 수 없습니다", slot, disks[i].Name)
		}
		return ""
	}
	for i, id := range sc.Parity {
		if why := check(id, fmt.Sprintf("parity%d", i+1)); why != "" {
			return why
		}
	}
	for _, d := range sc.Data {
		if why := check(d.ID, d.Slot); why != "" {
			return why
		}
	}
	if sc.Cache != nil {
		for _, id := range sc.Cache.Devices {
			if why := check(id, "cache"); why != "" {
				return why
			}
		}
	}
	return ""
}

// Manager restores into the running system.
type Manager struct {
	ConfigPath string
	Writable   bool
	Disks      func() ([]storage.Disk, error)
	Restart    func() // the daemon picks the settings up at start
}

func (m *Manager) plan(a *Archive) (Preview, config.Config, error) {
	cur, err := config.Load(m.ConfigPath, false)
	if err != nil {
		return Preview{}, cur, err
	}
	disks, err := m.Disks()
	if err != nil {
		return Preview{}, cur, err
	}
	p, next := a.Plan(cur, disks)
	a.jobs(filepath.Dir(m.ConfigPath), &p)
	a.drives(filepath.Dir(m.ConfigPath), &p)
	return p, next, next.Validate()
}

// Preview reports what Restore would do.
func (m *Manager) Preview(a *Archive) (Preview, error) {
	p, _, err := m.plan(a)
	return p, err
}

// Restore writes the settings and restarts the daemon.
func (m *Manager) Restore(a *Archive) (Preview, error) {
	if !m.Writable {
		return Preview{}, errors.New("설정이 부팅 USB에 저장되지 않는 상태라 복원할 수 없습니다")
	}
	p, next, err := m.plan(a)
	if err != nil {
		return p, err
	}
	dir := filepath.Dir(m.ConfigPath)
	for name, data := range a.files {
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return p, err
		}
		if err := os.WriteFile(dst+".new", data, 0o600); err != nil {
			return p, err
		}
		if err := os.Rename(dst+".new", dst); err != nil {
			return p, err
		}
	}
	if err := config.Save(m.ConfigPath, next); err != nil { // last: syncs the USB
		return p, err
	}
	go func() {
		time.Sleep(1500 * time.Millisecond) // let the answer reach the browser
		m.Restart()
	}()
	return p, nil
}

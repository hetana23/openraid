package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/replica"
	"github.com/openraid/openraid/internal/storage"
)

const photosJob = "name: photos\nsource: photos\nhost: 192.0.2.7\nshare: b\nuser: bk\nmode: mirror\nschedule: 0 3 * * *\n"

func array() *config.SnapRAIDConfig {
	return &config.SnapRAIDConfig{Parity: []string{"ata-P"}, Data: []config.DataSlot{{Slot: "disk1", ID: "ata-A"}}, Schedule: config.Schedule{Sync: "0 1 * * *"}}
}

func disks(p, a string) []storage.Disk {
	d := func(id, l string) storage.Disk {
		return storage.Disk{Name: id, ID: id, Partitions: []storage.Partition{{Label: l}}}
	}
	return []storage.Disk{d("ata-P", p), d("ata-A", a)}
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for n, c := range files {
		p := filepath.Join(dir, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// source is a settings folder with everything, and its backup.
func source(t *testing.T, withTLS bool) *Archive {
	t.Helper()
	dir := t.TempDir()
	c := config.Default()
	c.System.Hostname = "mynas"
	c.System.Network.Interfaces = []config.InterfaceConfig{{MAC: "00:15:5d:01:02:03", Mode: "dhcp", DNS: []string{"1.1.1.1"}}}
	c.Server.AllowRemoteChanges = true
	c.Storage = config.StorageConfig{Backend: "snapraid", SnapRAID: array()}
	c.ShareUsers = []config.ShareUser{{Name: "alice"}}
	c.Shares = []config.Share{{Name: "photos", Access: config.AccessPrivate, Users: []string{"alice"}}}
	if err := config.Save(filepath.Join(dir, configName), c); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"samba/smbpasswd": "alice:hash", "apps/web/compose.yaml": "services: {}", "apps/web/.env": "PW=1",
		"notifications.yaml": "min_level: error", "backup-jobs/photos.yaml": photosJob, "backup-jobs/photos.secret": "SECRET", "backup-jobs/photos.last": "ok: true",
		"admin.hash": "SECRET", "session.key": "SECRET", "ssh/ssh_host_rsa_key": "SECRET",
		"tls/key.pem": "SECRET", "tls/custom-cert.pem": "cert", "tls/custom-key.pem": "TLSKEY"})
	var b bytes.Buffer
	if err := Create(&b, dir, withTLS, Manifest{Created: time.Now(), Hostname: "mynas"}); err != nil {
		t.Fatal(err)
	}
	a, err := Read(&b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestBackupContents(t *testing.T) {
	a := source(t, false)
	for n, d := range a.files {
		if strings.Contains(string(d), "SECRET") || strings.Contains(string(d), "TLSKEY") {
			t.Errorf("%s must not be in the backup", n)
		}
	}
	if len(a.files) != 5 || a.Config.System.Hostname != "mynas" {
		t.Errorf("files %v", a.files)
	}
	if a := source(t, true); string(a.files["tls/custom-key.pem"]) != "TLSKEY" || a.files["tls/key.pem"] != nil {
		t.Error("own certificate only, on request")
	}
}

func TestRestoreOnNewUSB(t *testing.T) {
	a := source(t, false)
	dir := t.TempDir()
	cfg := filepath.Join(dir, configName)
	cur := config.Default()
	cur.Storage.Backend = "host"
	cur.Server.Listen = ":8080"
	if err := config.Save(cfg, cur); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"admin.hash": "mine"})
	restarted := make(chan bool, 1)
	m := &Manager{ConfigPath: cfg, Writable: true, Restart: func() { restarted <- true },
		Disks: func() ([]storage.Disk, error) { return disks("FR-PARITY1", "FR-DISK1"), nil }}
	if _, err := m.Restore(a); err != nil {
		t.Fatal(err)
	}
	<-restarted
	got, _ := config.Load(cfg, false)
	if !hasArray(got) || len(got.Shares) != 1 || got.System.Hostname != "mynas" {
		t.Errorf("restored %+v", got)
	}
	if got.Server.Listen != ":8080" || got.Server.AllowRemoteChanges || len(got.System.Network.Interfaces) != 0 {
		t.Errorf("access settings must stay: %+v %+v", got.Server, got.System.Network)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "admin.hash")); string(b) != "mine" {
		t.Error("the admin account stays")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "apps/web/.env")); string(b) != "PW=1" {
		t.Error("apps")
	}
}

func TestBackupJobs(t *testing.T) {
	dir := t.TempDir()
	if err := config.Save(filepath.Join(dir, configName), config.Default()); err != nil {
		t.Fatal(err)
	}
	m := &Manager{ConfigPath: filepath.Join(dir, configName), Writable: true, Restart: func() {},
		Disks: func() ([]storage.Disk, error) { return nil, nil }}
	jobs := replica.New(filepath.Join(dir, "backup-jobs"), true, dir)

	// On a new boot USB: there, but it must not empty the other NAS's copy.
	a := source(t, false)
	a.files["backup-jobs/bad.yaml"] = []byte("host: -oops\nshare: b\nsource: x\nmode: mirror\n")
	p, err := m.Restore(a)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, "\n")
	j, err := jobs.Get("photos")
	if err != nil || !j.Paused || j.Schedule != "0 3 * * *" || len(jobs.Scheduled()) != 0 {
		t.Errorf("must come back paused: %+v %v", j, err)
	}
	if !strings.Contains(w, "멈춘 채") || !strings.Contains(w, "비밀번호는") || !strings.Contains(w, "bad 는 복원하지") || len(jobs.Names()) != 1 {
		t.Errorf("%s %v", w, jobs.Names())
	}
	// Saved again: runs again.
	j.Password = "pw"
	if err := jobs.Save("photos", j); err != nil || len(jobs.Scheduled()) != 1 {
		t.Error("saving starts the schedule", err)
	}
	// A job that is there unchanged goes on.
	write(t, dir, map[string]string{"backup-jobs/photos.yaml": photosJob})
	if p, err = m.Restore(source(t, false)); err != nil || strings.Contains(strings.Join(p.Warnings, ""), "백업 작업") || len(jobs.Scheduled()) != 1 {
		t.Errorf("unchanged: %v %v", p.Warnings, err)
	}
	if j, _ := jobs.Get("photos"); !j.HasPassword {
		t.Error("the password stays")
	}
}

func TestArrayOnlyWhenDisksStillFit(t *testing.T) {
	a := source(t, false)
	cur := config.Default()
	cur.Storage.Backend = "host"
	for name, d := range map[string][]storage.Disk{
		"missing":       disks("FR-PARITY1", "FR-DISK1")[:1],
		"roles swapped": disks("FR-DISK1", "FR-PARITY1"),
		"foreign":       disks("", "data"),
	} {
		p, next := a.Plan(cur, d)
		if hasArray(next) || len(p.Warnings) == 0 {
			t.Errorf("%s: the array must not be restored: %v", name, p.Warnings)
		}
	}
	a.Config.Storage.SnapRAID.Rebuild = []string{"disk1"}
	if _, next := a.Plan(cur, disks("FR-PARITY1", "FR-DISK1")); hasArray(next) {
		t.Error("an unfinished rebuild must not be resumed from a backup")
	}
}

func TestRunningArrayKeepsItsDisks(t *testing.T) {
	a := source(t, false)
	cur := config.Default()
	cur.Storage = config.StorageConfig{Backend: "snapraid", SnapRAID: &config.SnapRAIDConfig{Parity: []string{"ata-X"}, Data: []config.DataSlot{{Slot: "disk1", ID: "ata-P"}}}}
	cur.Shares = []config.Share{{Name: "new", Access: config.AccessPublic}}
	a.Config.Shares = append(a.Config.Shares, config.Share{Name: "fast", Access: config.AccessPublic, Storage: "cache"})
	p, next := a.Plan(cur, nil)
	sc := next.Storage.SnapRAID
	if sc.Parity[0] != "ata-X" || sc.Data[0].ID != "ata-P" || sc.Schedule.Sync != "0 1 * * *" {
		t.Errorf("disks stay, schedule comes back: %+v", sc)
	}
	if len(next.Shares) != 1 || next.Validate() != nil {
		t.Errorf("cache share without a cache: %+v %v", next.Shares, next.Validate())
	}
	w := strings.Join(p.Warnings, "\n")
	if !strings.Contains(w, "fast") || !strings.Contains(w, "new") {
		t.Errorf("warnings %v", p.Warnings)
	}
	if cur.Storage.SnapRAID.Schedule.Sync != "" {
		t.Error("planning must not change the current config")
	}
}

func TestReadRefusesOtherFiles(t *testing.T) {
	if _, err := Read(strings.NewReader("hello")); !errors.Is(err, ErrNotBackup) {
		t.Error(err)
	}
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for n, c := range map[string]string{manifestName: `{"format":1}`, configName: "server:\n  listen: :80\n", "../../etc/passwd": "x", "apps/../../x/compose.yaml": "x", "admin.hash": "x"} {
		tw.WriteHeader(&tar.Header{Name: n, Size: int64(len(c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(c))
	}
	tw.Close()
	gz.Close()
	a, err := Read(&b)
	if err != nil || len(a.files) != 0 {
		t.Errorf("only known files are taken: %v %v", a, err)
	}
}

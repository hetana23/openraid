package apps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

type fakeEngine struct {
	networks   []Network
	up         bool
	containers []Container
	images     map[string]ImageInfo // ref -> local image
	remote     map[string]string    // ref -> registry digest
	tags       []string
	usage      map[string]Usage
	pruned     bool
}

func (f *fakeEngine) Ping(context.Context) error {
	if !f.up {
		return errors.New("no socket")
	}
	return nil
}

func (f *fakeEngine) Containers(context.Context) ([]Container, error) { return f.containers, nil }

func (f *fakeEngine) Image(_ context.Context, ref string) (ImageInfo, error) {
	if i, ok := f.images[ref]; ok {
		return i, nil
	}
	return ImageInfo{}, errors.New("no such image")
}

func (f *fakeEngine) RemoteDigest(_ context.Context, ref string) (string, error) {
	if d, ok := f.remote[ref]; ok {
		return d, nil
	}
	return "", errors.New("registry does not answer")
}

func (f *fakeEngine) Tag(_ context.Context, id, repo, tag string) error {
	f.tags = append(f.tags, id+" "+repo+":"+tag)
	return nil
}

func (f *fakeEngine) Stats(_ context.Context, id string) (Usage, error) { return f.usage[id], nil }

func (f *fakeEngine) ImageUsage(context.Context) (int64, int64, error)    { return 10, 4, nil }
func (f *fakeEngine) PruneImages(context.Context) error                   { f.pruned = true; return nil }
func (f *fakeEngine) Exec(_ context.Context, id string) (Terminal, error) { return nil, errors.New(id) }
func (f *fakeEngine) Networks(context.Context) ([]Network, error)         { return f.networks, nil }
func (f *fakeEngine) CreateNetwork(_ context.Context, s NetworkSpec) error {
	n := Network{Name: s.Name, Driver: s.Driver, Options: s.Options}
	if s.IPAM != nil {
		n.IPAM.Config = s.IPAM.Config
	}
	f.networks = append(f.networks, n)
	return nil
}
func (f *fakeEngine) RemoveNetwork(_ context.Context, name string) error {
	f.networks = slices.DeleteFunc(f.networks, func(n Network) bool { return n.Name == name })
	return nil
}

type env struct {
	m     *Manager
	eng   *fakeEngine
	calls []string
	paths Paths
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	e := &env{eng: &fakeEngine{}}
	e.paths = Paths{DataRoot: filepath.Join(root, "mnt/cache/system/docker"), AppData: filepath.Join(root, "mnt/cache/appdata")}
	m := New(filepath.Join(root, "boot/config/apps"), true, func() (Paths, error) { return e.paths, nil }, e.eng)
	m.DaemonJSON = filepath.Join(root, "etc/docker/daemon.json")
	m.EnvDir = filepath.Join(root, "run/apps")
	m.Async = func(f func()) { f() }
	m.Run = func(_ context.Context, name string, args ...string) (sysexec.Result, error) {
		e.calls = append(e.calls, name+" "+strings.Join(args, " "))
		if name == "systemctl" && (args[0] == "start" || args[0] == "restart") {
			e.eng.up = true
		}
		if name == "systemctl" && args[0] == "stop" {
			e.eng.up = false
		}
		return sysexec.Result{}, nil
	}
	m.Stream = func(ctx context.Context, _ func(string), name string, args ...string) (sysexec.Result, error) {
		return m.Run(ctx, name, args...)
	}
	e.m = m
	return e
}

const whoami = `services:
  web:
    image: traefik/whoami
    ports:
      - "8081:80"
    volumes:
      - ./data:/data
      - /mnt/user/media:/media:ro
`

func (e *env) joined() string { return strings.Join(e.calls, "\n") }

func TestCreateStartsEngineAndApp(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.m.Create(ctx, Input{Name: "whoami", Compose: whoami, Env: "FOO=1\n"}, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(e.m.Dir, "whoami/compose.yaml")); err != nil || string(b) != whoami {
		t.Errorf("compose.yaml not saved: %v", err)
	}
	var dj map[string]any
	b, _ := os.ReadFile(e.m.DaemonJSON)
	if json.Unmarshal(b, &dj) != nil || dj["data-root"] != e.paths.DataRoot || dj["live-restore"] != nil {
		t.Errorf("daemon.json: %s", b)
	}
	all := e.joined()
	if !strings.Contains(all, "systemctl start docker.service") {
		t.Errorf("engine not started:\n%s", all)
	}
	// Project directory = appdata (relative paths never land on the USB);
	// the generated env first, the user's .env after it.
	want := "docker-compose -p whoami --project-directory " + filepath.Join(e.paths.AppData, "whoami") +
		" -f " + filepath.Join(e.m.Dir, "whoami/compose.yaml") + " --env-file " + filepath.Join(e.m.EnvDir, "whoami.env") +
		" --env-file " + filepath.Join(e.m.Dir, "whoami/.env") + " up -d --remove-orphans"
	if !slices.Contains(e.calls, want) {
		t.Errorf("compose up missing, want\n%s\ngot\n%s", want, all)
	}
	gen, _ := os.ReadFile(filepath.Join(e.m.EnvDir, "whoami.env"))
	if !strings.Contains(string(gen), "APPDATA="+filepath.Join(e.paths.AppData, "whoami")) || !strings.Contains(string(gen), "PUID=65534") {
		t.Errorf("generated env: %s", gen)
	}
	if fi, err := os.Stat(filepath.Join(e.paths.AppData, "whoami")); err != nil || fi.Mode().Perm() != 0o775 {
		t.Errorf("appdata folder: %v", err)
	}
}

func TestListFromContainers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "whoami", Compose: whoami}, false)
	c := Container{Image: "traefik/whoami", State: "running", Labels: map[string]string{"com.docker.compose.project": "whoami", "com.docker.compose.service": "web"}}
	c.Ports = append(c.Ports, struct {
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	}{80, 8081, "tcp"})
	e.eng.containers = []Container{c}
	l, err := e.m.List(ctx)
	if err != nil || len(l) != 1 {
		t.Fatalf("list: %v %+v", err, l)
	}
	if a := l[0]; a.State != "running" || a.WebPort != 8081 || a.Image != "traefik/whoami" || a.Services != 1 {
		t.Errorf("app = %+v", a)
	}
	// Engine down: the app is listed as stopped, image from compose.yaml.
	e.eng.up = false
	l, _ = e.m.List(ctx)
	if l[0].State != "stopped" || l[0].Image != "traefik/whoami" {
		t.Errorf("app = %+v", l[0])
	}
}

func TestCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "whoami", Compose: whoami}, false)
	cases := map[string]struct {
		compose string
		errs    []string
		warns   []string
	}{
		"reserved port":   {"services:\n  a:\n    image: x\n    ports: [\"445:445\"]\n", []string{"SMB"}, nil},
		"other app port":  {"services:\n  a:\n    image: x\n    ports: [\"127.0.0.1:8081:80/tcp\"]\n", []string{"whoami"}, nil},
		"long form port":  {"services:\n  a:\n    image: x\n    ports: [{target: 80, published: 443}]\n", []string{"관리 화면"}, nil},
		"build":           {"services:\n  a:\n    build: .\n", []string{"build"}, nil},
		"no services":     {"version: '3'\n", []string{"services"}, nil},
		"bad yaml":        {"services: [\n", []string{"YAML"}, nil},
		"privileged":      {"services:\n  a:\n    image: x\n    privileged: true\n", nil, []string{"privileged"}},
		"docker socket":   {"services:\n  a:\n    image: x\n    volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]\n", nil, []string{"Docker 소켓"}},
		"host path":       {"services:\n  a:\n    image: x\n    volumes: [{type: bind, source: /etc, target: /h}]\n", nil, []string{"/etc"}},
		"host network":    {"services:\n  a:\n    image: x\n    network_mode: host\n", nil, []string{"host", "x-openraid"}},
		"host declared":   {"services:\n  a:\n    image: x\n    network_mode: host\nx-openraid: {ports: [8123, \"1900/udp\"]}\n", nil, []string{"host"}},
		"host clash":      {"services:\n  a:\n    image: x\n    network_mode: host\nx-openraid: {ports: [445]}\n", []string{"SMB"}, []string{"host"}},
		"host bad port":   {"services:\n  a:\n    image: x\n    network_mode: host\nx-openraid: {ports: [web]}\n", []string{"x-openraid"}, []string{"host"}},
		"fine":            {"services:\n  a:\n    image: x\n    ports: [\"8090:80\", 9000]\n    volumes: [\"./cfg:/cfg\", \"data:/data\", \"/mnt/cache/appdata/a:/x\"]\n", nil, nil},
		"dup in one file": {"services:\n  a:\n    image: x\n    ports: [\"8090:80\"]\n  b:\n    image: y\n    ports: [\"8090:81\"]\n", []string{"같이"}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, err := e.m.Check(ctx, Input{Name: "new", Compose: tc.compose}, false)
			if err != nil {
				t.Fatal(err)
			}
			if !matches(r.Errors, tc.errs) || !matches(r.Warnings, tc.warns) {
				t.Errorf("errors %q warnings %q, want %q / %q", r.Errors, r.Warnings, tc.errs, tc.warns)
			}
		})
	}
	if _, err := e.m.Check(ctx, Input{Name: "Bad Name", Compose: whoami}, false); err == nil {
		t.Error("bad name must be refused")
	}
	if _, err := e.m.Check(ctx, Input{Name: "whoami", Compose: whoami}, false); err == nil {
		t.Error("an existing app must be refused")
	}
}

func matches(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			return false
		}
	}
	return true
}

func TestWarningsNeedAcknowledgement(t *testing.T) {
	e := newEnv(t)
	in := Input{Name: "p", Compose: "services:\n  a:\n    image: x\n    privileged: true\n"}
	var r *RefusedError
	if err := e.m.Create(context.Background(), in, false); !errors.As(err, &r) {
		t.Fatalf("err = %v", err)
	}
	if e.m.exists("p") {
		t.Error("nothing may be saved before the acknowledgement")
	}
	if err := e.m.Create(context.Background(), in, true); err != nil {
		t.Fatal(err)
	}
}

func TestStartStopFollowArray(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// No apps: the engine stays off.
	if err := e.m.Start(ctx); err != nil || len(e.calls) != 0 {
		t.Fatalf("no apps must not start the engine: %v %v", err, e.calls)
	}
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.m.Create(ctx, Input{Name: "b", Compose: strings.ReplaceAll(whoami, "8081", "8082")}, false)
	if err := e.m.SetAutostart("b", false); err != nil {
		t.Fatal(err)
	}
	e.calls = nil
	if err := e.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	all := e.joined()
	if !strings.Contains(all, "-p a ") || !strings.HasSuffix(e.calls[0], " stop") ||
		e.calls[len(e.calls)-1] != "systemctl stop docker.socket docker.service containerd.service" {
		t.Errorf("stop:\n%s", all)
	}
	e.calls = nil
	if err := e.m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	all = e.joined()
	if !strings.Contains(all, "-p a ") || strings.Contains(all, "-p b ") && !strings.Contains(all, " stop") || strings.Count(all, " up -d") != 1 {
		t.Errorf("start must skip the app that does not start by itself:\n%s", all)
	}
}

func TestStorageNotReady(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.m.Stop(ctx)
	e.m.Locate = func() (Paths, error) { return Paths{}, errors.New("SSD 풀이 연결되지 않았습니다") }
	e.calls = nil
	if err := e.m.Start(ctx); err == nil || !strings.Contains(e.m.Problem(), "SSD 풀") {
		t.Errorf("err %v problem %q", err, e.m.Problem())
	}
	if strings.Contains(e.joined(), "systemctl start") {
		t.Error("the engine must not start without its storage")
	}
}

func TestDeleteKeepsDataByDefaultAndStopsIdleEngine(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	keep := filepath.Join(e.paths.AppData, "a", "db.sqlite")
	os.WriteFile(keep, []byte("x"), 0o644)
	if err := e.m.Delete(ctx, "a", false); err != nil {
		t.Fatal(err)
	}
	if e.m.exists("a") {
		t.Error("app files must be gone from the USB")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("appdata must stay unless asked")
	}
	all := e.joined()
	if !strings.Contains(all, " down --remove-orphans") || !strings.HasSuffix(all, "systemctl stop docker.socket docker.service containerd.service") {
		t.Errorf("calls:\n%s", all)
	}
	e.m.Create(ctx, Input{Name: "b", Compose: whoami}, false)
	os.WriteFile(filepath.Join(e.paths.AppData, "b", "x"), nil, 0o644)
	e.m.Delete(ctx, "b", true)
	if _, err := os.Stat(filepath.Join(e.paths.AppData, "b")); !os.IsNotExist(err) {
		t.Error("removeData must delete the app's folder")
	}
}

func TestNotWritable(t *testing.T) {
	e := newEnv(t)
	e.m.Writable = false
	var r *RefusedError
	if err := e.m.Create(context.Background(), Input{Name: "a", Compose: whoami}, false); !errors.As(err, &r) {
		t.Errorf("err = %v", err)
	}
}

func TestLogsStripEscapes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.m.Run = func(context.Context, string, ...string) (sysexec.Result, error) {
		return sysexec.Result{Output: []byte("\x1b[2Kweb-1  | started\n")}, nil
	}
	if got, err := e.m.Logs(ctx, "a", 10); err != nil || got != "web-1  | started\n" {
		t.Errorf("logs %q %v", got, err)
	}
}

func running(project, id, state string) Container {
	return Container{ID: id, Image: "traefik/whoami", State: state, Labels: map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": "web"}}
}

func TestSplitRef(t *testing.T) {
	for ref, want := range map[string]string{
		"traefik/whoami":       "traefik/whoami latest",
		"nginx:1.27":           "nginx 1.27",
		"localhost:5000/app":   "localhost:5000/app latest",
		"ghcr.io/x/y:stable":   "ghcr.io/x/y stable",
		"localhost:5000/app:2": "localhost:5000/app 2",
	} {
		r, tg, ok := splitRef(ref)
		if !ok || r+" "+tg != want {
			t.Errorf("%s: %s %s", ref, r, tg)
		}
	}
	if _, _, ok := splitRef("nginx@sha256:abc"); ok {
		t.Error("digest-pinned images are not updated")
	}
}

func TestUsageAndUpdateCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.eng.containers = []Container{running("a", "c1", "running")}
	e.eng.usage = map[string]Usage{"c1": {CPUPercent: 1.5, MemBytes: 42 << 20}}
	e.eng.images = map[string]ImageInfo{"traefik/whoami": {ID: "sha256:old", RepoDigests: []string{"traefik/whoami@sha256:aaa"}}}
	e.eng.remote = map[string]string{"traefik/whoami": "sha256:aaa"}
	l, _ := e.m.List(ctx) // first call samples in the "background" (sync in tests)
	l, _ = e.m.List(ctx)
	if l[0].MemBytes != 42<<20 || l[0].CPUPercent != 1.5 {
		t.Errorf("usage: %+v", l[0])
	}
	if l[0].UpdateChecked {
		t.Error("not checked yet, but shown as checked")
	}
	if err := e.m.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if l, _ = e.m.List(ctx); l[0].UpdateAvailable || !l[0].UpdateChecked {
		t.Error("same digest: checked, no update")
	}
	var told []string
	e.m.Notify = func(title, msg string) { told = append(told, msg) }
	e.eng.remote["traefik/whoami"] = "sha256:bbb"
	e.m.CheckUpdates(ctx)
	if l, _ = e.m.List(ctx); !l[0].UpdateAvailable {
		t.Error("new digest: update available")
	}
	// Told once, not at every check.
	e.m.CheckUpdates(ctx)
	if len(told) != 1 || !strings.Contains(told[0], l[0].Name) {
		t.Errorf("told: %q", told)
	}
	// The registry does not answer: nothing is known, not "up to date".
	delete(e.eng.remote, "traefik/whoami")
	if err := e.m.CheckUpdates(ctx); err == nil {
		t.Error("no error without an answer")
	}
	if l, _ = e.m.List(ctx); l[0].UpdateChecked {
		t.Error("no answer, but shown as checked")
	}
}

func TestApplyUpdateRollsBack(t *testing.T) {
	settle = 0
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.eng.images = map[string]ImageInfo{"traefik/whoami": {ID: "sha256:old"}}
	// The new image crashes.
	e.eng.containers = []Container{running("a", "c1", "restarting")}
	e.calls = nil
	if err := e.m.ApplyUpdate(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	l, _ := e.m.List(ctx)
	if !strings.Contains(l[0].Error, "되돌렸습니다") || len(e.eng.tags) != 1 || e.eng.tags[0] != "sha256:old traefik/whoami:latest" {
		t.Errorf("error %q tags %v", l[0].Error, e.eng.tags)
	}
	ups := 0
	for _, c := range e.calls {
		if strings.HasSuffix(c, " up -d --remove-orphans") {
			ups++
		}
	}
	if !strings.Contains(e.joined(), " pull") || ups != 2 {
		t.Errorf("calls:\n%s", e.joined())
	}
	// A good update: no rollback, the flag clears.
	e.eng.containers = []Container{running("a", "c1", "running")}
	e.eng.tags = nil
	e.m.updates = map[string]bool{"a": true}
	e.m.ApplyUpdate(ctx, "a")
	if l, _ = e.m.List(ctx); l[0].Error != "" || l[0].UpdateAvailable || !l[0].UpdateChecked || len(e.eng.tags) != 0 {
		t.Errorf("app %+v tags %v", l[0], e.eng.tags)
	}
}

func TestBackupStopsCopiesAndPrunes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "mnt/user/backups/appdata")
	e.m.BackupRoot = func() (string, error) { return root, nil }
	e.m.Create(ctx, Input{Name: "a", Compose: whoami}, false)
	e.eng.containers = []Container{running("a", "c1", "running")}
	// Three old backups, keep 3: the oldest goes.
	for _, s := range []string{"20260101-040000", "20260108-040000", "20260115-040000"} {
		os.MkdirAll(filepath.Join(root, "a", s), 0o755)
	}
	e.m.now = func() time.Time { return time.Date(2026, 1, 22, 4, 0, 0, 0, time.Local) }
	var rsync string
	run := e.m.Run
	e.m.Run = func(ctx context.Context, name string, args ...string) (sysexec.Result, error) {
		if name == "rsync" {
			rsync = strings.Join(args, " ")
			os.MkdirAll(strings.TrimSuffix(args[len(args)-1], "/"), 0o755)
		}
		return run(ctx, name, args...)
	}
	e.calls = nil
	var log []string
	if err := e.m.Backup(ctx, 3, func(s string) { log = append(log, s) }); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(e.paths.AppData, "a")
	if rsync != "-a --delete "+src+"/ "+filepath.Join(root, "a", "20260122-040000")+"/" {
		t.Errorf("rsync %s", rsync)
	}
	all := e.joined()
	stop, start := strings.Index(all, " stop"), strings.LastIndex(all, " start")
	if stop < 0 || start < stop || !strings.Contains(all, "rsync") {
		t.Errorf("a running app is stopped for the copy and started again:\n%s", all)
	}
	if got := backups(filepath.Join(root, "a")); len(got) != 3 || got[0] != "20260108-040000" {
		t.Errorf("kept %v", got)
	}
	l, _ := e.m.List(ctx)
	if !strings.HasPrefix(l[0].LastBackup, "2026-01-22T04:00:00") {
		t.Errorf("last backup %q", l[0].LastBackup)
	}
}

func TestSettingsSave(t *testing.T) {
	e := newEnv(t)
	cfgPath := filepath.Join(t.TempDir(), "openraid.yaml")
	if err := config.Save(cfgPath, config.Default()); err != nil {
		t.Fatal(err)
	}
	rescheduled := 0
	e.m.SetConfig(config.AppsConfig{}, cfgPath)
	e.m.OnSettings = func() { rescheduled++ }
	if s := e.m.Settings(); s.Backup != "0 4 * * 1" || s.Keep != 4 {
		t.Fatalf("defaults %+v", s)
	}
	if err := e.m.SaveSettings(Settings{Backup: "off", Keep: 4}); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load(cfgPath, false)
	if c.Apps.Backup != "off" || c.Apps.BackupKeep != 0 {
		t.Errorf("saved %+v", c.Apps)
	}
	if rescheduled != 1 {
		t.Errorf("rescheduled %d", rescheduled)
	}
	var r *RefusedError
	if err := e.m.SaveSettings(Settings{Backup: "weekly", Keep: 4}); !errors.As(err, &r) {
		t.Errorf("bad cron: %v", err)
	}
	if err := ValidName("settings"); err == nil {
		t.Error("reserved name")
	}
}

func TestExposed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.Create(ctx, Input{Name: "web", Compose: whoami}, false)
	host := "services:\n  a:\n    image: x\n    network_mode: host\nx-openraid: {ports: [8123, \"1900/udp\"]}\n"
	if err := e.m.Create(ctx, Input{Name: "ha", Compose: host}, true); err != nil {
		t.Fatal(err)
	}
	x := e.m.Exposed()
	if len(x) != 2 || x[0].App != "ha" || !x[0].Host || x[0].TCP[0] != 8123 || x[0].UDP[0] != 1900 || x[1].Host || x[1].TCP[0] != 8081 {
		t.Errorf("exposed %+v", x)
	}
	e.m.SetRunning(ctx, "ha", false)
	if x := e.m.Exposed(); len(x) != 1 || x[0].App != "web" {
		t.Errorf("a stopped app exposes nothing: %+v", x)
	}
}

func TestCloudDriveVolumes(t *testing.T) {
	e := newEnv(t)
	warns := func(v string) bool {
		r, err := e.m.Check(t.Context(), Input{Name: "x", Compose: "services:\n  a:\n    image: b\n    volumes:\n      - " + v + "\n"}, false)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(r.Warnings, " "), "외부 드라이브")
	}
	for v, want := range map[string]bool{
		drivesVolume:                      false,
		"/mnt/drives:/drives:ro":          true,
		"/mnt/drives/pikpak:/m:ro,rslave": true,
		"/mnt/user/media:/media":          false,
		"/mnt/drives/:/drives:rslave,ro":  false,
	} {
		if warns(v) != want {
			t.Errorf("%s: warning %v, want %v", v, !want, want)
		}
	}
}

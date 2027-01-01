// Command openraidd is the OpenRAID system daemon: it serves the REST API and
// the web UI, and (later) orchestrates storage, shares, apps and VMs.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openraid/openraid/internal/access"
	"github.com/openraid/openraid/internal/api"
	"github.com/openraid/openraid/internal/apps"
	"github.com/openraid/openraid/internal/auth"
	"github.com/openraid/openraid/internal/backup"
	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/domain"
	"github.com/openraid/openraid/internal/drives"
	"github.com/openraid/openraid/internal/firewall"
	"github.com/openraid/openraid/internal/inventory"
	"github.com/openraid/openraid/internal/jobs"
	"github.com/openraid/openraid/internal/logkeep"
	"github.com/openraid/openraid/internal/netconf"
	"github.com/openraid/openraid/internal/netinfo"
	"github.com/openraid/openraid/internal/notify"
	"github.com/openraid/openraid/internal/power"
	"github.com/openraid/openraid/internal/replica"
	"github.com/openraid/openraid/internal/schedule"
	"github.com/openraid/openraid/internal/scripts"
	"github.com/openraid/openraid/internal/shares"
	"github.com/openraid/openraid/internal/sshsvc"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/storage/arrayconf"
	"github.com/openraid/openraid/internal/storage/discovery"
	"github.com/openraid/openraid/internal/storage/host"
	"github.com/openraid/openraid/internal/storage/mock"
	"github.com/openraid/openraid/internal/storage/snapraid"
	"github.com/openraid/openraid/internal/sysconf"
	"github.com/openraid/openraid/internal/sysexec"
	"github.com/openraid/openraid/internal/sysinfo"
	"github.com/openraid/openraid/internal/tlscert"
	"github.com/openraid/openraid/internal/update"
	"github.com/openraid/openraid/internal/ups"
	"github.com/openraid/openraid/internal/usbcopy"
	"github.com/openraid/openraid/internal/version"
	"github.com/openraid/openraid/internal/vms"
)

// errRestart asks systemd to start the daemon again (Restart=on-failure).
var errRestart = errors.New("restart requested")

// exitRestart is the exit status used for a requested restart (EX_TEMPFAIL).
const exitRestart = 75

func main() {
	err := run()
	if errors.Is(err, errRestart) {
		os.Exit(exitRestart)
	}
	if err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// leveled marks warnings and errors for the system log, which otherwise
// takes every line for information.
type leveled struct{ w io.Writer }

func (l leveled) Write(b []byte) (int, error) {
	if os.Getenv("JOURNAL_STREAM") != "" {
		for mark, level := range map[string]string{"<3>": " level=ERROR ", "<4>": " level=WARN "} {
			if head, _, _ := bytes.Cut(b, []byte(" msg=")); bytes.Contains(append(head, ' '), []byte(level)) {
				_, err := l.w.Write(append([]byte(mark), b...))
				return len(b), err
			}
		}
	}
	return l.w.Write(b)
}

func run() error {
	cfgPath := flag.String("config", config.DefaultPath, "path to openraid.yaml")
	fallbackPath := flag.String("fallback-config", "", "config to use when -config (and its .bak) is missing or invalid, e.g. the one built into the OS image")
	listen := flag.String("listen", "", "override server.listen (e.g. :8080)")
	webDir := flag.String("web", "", "override server.web_dir")
	debug := flag.Bool("debug", false, "enable debug logging")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	// A boot USB from before the rename keeps freeraid.yaml and its default
	// host name (config.Resolve).
	if p, legacy := config.Resolve(*cfgPath); legacy {
		*cfgPath = p
		sysconf.DefaultHostname = sysconf.LegacyHostname
	}

	if *showVersion {
		fmt.Printf("%s %s (%s)\n", version.Name, version.Version, version.Commit)
		return nil
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(leveled{os.Stderr}, &slog.HandlerOptions{Level: level})))

	// A missing config is fine only when the user did not ask for a specific file.
	cfg, source, err := loadConfig(*cfgPath, *fallbackPath)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Server.Listen = *listen
	}
	if *webDir != "" {
		cfg.Server.WebDir = *webDir
	}
	// Settings from before the rename name the web UI's old folder. Only
	// what this process uses changes: the file keeps the old path for an
	// older version in the other A/B slot.
	if rest, ok := strings.CutPrefix(cfg.Server.WebDir, "/usr/share/freeraid/"); ok {
		cfg.Server.WebDir = "/usr/share/openraid/" + rest
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	web := &access.Listeners{Failed: make(chan error, 4)}
	go aliveLoop(ctx, web.Alive)

	store, err := newBackend(ctx, cfg.Storage)
	if err != nil {
		return err
	}
	// The import plan saves a new storage section and restarts the daemon
	// (systemd brings it back up on the new backend).
	restart := make(chan struct{}, 1)
	layout := arrayconf.Options{
		ConfigPath: *cfgPath,
		Writable:   source == config.SourceFile || source == config.SourceBackup || source == config.SourceDefaults,
		Base:       cfg,
		Restart: func() {
			select {
			case restart <- struct{}{}:
			default:
			}
		},
	}
	// Schedules can be replaced while running (settings apply without a
	// restart); reschedule is set once the storage backend is known.
	sched := schedule.NewScheduler(ctx)
	reschedule := func() {}
	// Host name, time zone, NTP — before schedules (they follow the zone)
	// and the certificate (it names the host). Installed OS only.
	var sysMgr *sysconf.Manager
	if *fallbackPath != "" {
		sysMgr = sysconf.New(cfg, *cfgPath, layout.Writable)
		sysMgr.OnTimezone = func() { reschedule() } // cron follows time.Local
		if err := sysMgr.Apply(ctx); err != nil {
			slog.Error("system settings", "err", err)
		}
	}

	switch b := store.(type) {
	case *host.Backend:
		b.EnableSetup(layout) // import / create
	case *snapraid.Backend:
		b.EnableChanges(layout) // add disk
		b.SetFolderOwner(shares.ChownNobodyUsers)
	}

	// Notifications: settings (with secrets) next to the config on the USB,
	// the event log on the array once it is up.
	notifier := notify.New(filepath.Join(filepath.Dir(*cfgPath), "notifications.yaml"), layout.Writable)
	notifier.ProblemsPath = filepath.Join(filepath.Dir(*cfgPath), "open-problems.json")
	onJob := func(j jobs.Job) { notifyJob(notifier, j) }

	// Sign-ins and warnings are kept on the array, across restarts.
	logins := auth.NewLogins("")
	logs := &logkeep.Keeper{RunFile: "/run/openraid-log.cursor", Run: sysexec.Run}
	if b, ok := store.(*snapraid.Backend); ok {
		logins = auth.NewLogins(filepath.Join(b.SystemDir(), "logins.json"))
		logs.Path = filepath.Join(b.SystemDir(), "system.log")
	}
	logs.Logins = logins
	logins.OnRepeated = func(l auth.Login) {
		notifier.Notify(notify.LevelWarning, "로그인 실패 반복", fmt.Sprintf("%s 에서 비밀번호를 %d번 틀렸습니다. 본인이 아니라면 그 기기를 확인하세요.", l.Address, l.Count))
	}

	// Long operations run as jobs; history goes to the array once it is up.
	jobManager := jobs.NewManager("", onJob)

	// A/B updates and boot confirmation (installed OS only).
	var updater *update.Manager
	var reboot, powerOff func()
	if *fallbackPath != "" {
		updater = update.New(cfg.System.UpdateURL)
		// Stop the array in order first (apps → shares → pool → disks):
		// systemd alone has no ordering between dockerd and the disk mounts.
		power := func(verb string) func() {
			return func() {
				if b, ok := store.(*snapraid.Backend); ok {
					logs.Read(context.Background())
					logs.Save(true) // the array is gone when openraidd ends
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
					if err := b.Stop(ctx, func(storage.Progress) {}); err != nil {
						slog.Warn("array did not stop cleanly before "+verb, "err", err)
					}
					cancel()
				}
				if _, err := sysexec.Run(context.Background(), "systemctl", verb); err != nil {
					slog.Error(verb, "err", err)
				}
			}
		}
		reboot, powerOff = power("reboot"), power("poweroff")
	}
	// The user's scripts, on the boot USB next to the settings.
	scriptsMgr := scripts.New(filepath.Join(filepath.Dir(*cfgPath), "scripts"), layout.Writable)
	var drivesMgr *drives.Manager   // cloud drives, with a real array only
	var replicaMgr *replica.Manager // backup jobs to another NAS, with a real array only
	var sharesMgr *shares.Manager   // SMB shares, with a real array only
	var appsMgr *apps.Manager       // Docker apps, with a real array only
	var vmsMgr *vms.Manager         // virtual machines, with a real array only
	var netShares func(ctx context.Context, host, user, password string) ([]string, error)
	scrubDefaults := storage.ScrubOptions{Percent: 8, OlderThanDays: 10}
	if b, ok := store.(*snapraid.Backend); ok {
		netShares = b.NetShares
		jobManager = jobs.NewManager(filepath.Join(b.SystemDir(), "jobs.json"), onJob)
		_, _, scrubDefaults = b.Schedule()
		shareCfg := cfg
		if cfg.SharesProblem != nil {
			// The array still starts; shares stay off until the section is fixed.
			slog.Error("shares section of the config is invalid; SMB shares are off", "err", cfg.SharesProblem)
			shareCfg.Shares, shareCfg.ShareUsers = nil, nil
		}
		sharesMgr = shares.New(shareCfg, *cfgPath, layout.Writable, b.PoolMount())
		sharesMgr.DataDisks = b.DataDisks
		drivesMgr = drives.New(filepath.Join(filepath.Dir(*cfgPath), "drives"), layout.Writable)
		drivesMgr.CacheDir = func() string {
			if !isMountPoint(config.CacheMount) {
				return ""
			}
			return filepath.Join(config.CacheMount, "system", "drive-cache")
		}
		drivesMgr.ShareNames = func() (names []string) {
			for _, s := range sharesMgr.List() {
				names = append(names, s.Name)
			}
			return names
		}
		drivesMgr.OnChange = func() {
			if err := sharesMgr.Apply(context.WithoutCancel(ctx)); err != nil {
				slog.Error("SMB shares", "err", err)
			}
		}
		sharesMgr.Drives = drivesMgr.Shares
		go drivesMgr.Watch(ctx)
		engine := apps.NewSocketEngine("/run/docker.sock")
		appsMgr = apps.New(filepath.Join(filepath.Dir(*cfgPath), "apps"), layout.Writable, func() (apps.Paths, error) {
			dr, ad, err := b.AppPaths()
			return apps.Paths{DataRoot: dr, AppData: ad}, err
		}, engine)
		engine.ConfigDir = appsMgr.DockerConfigDir()
		_ = os.Setenv("DOCKER_CONFIG", engine.ConfigDir) // for docker-compose
		appsMgr.Chown = shares.ChownNobodyUsers
		appsMgr.FixOwners = shares.FixRootOwned
		// VM disks next to the apps' data: the SSD cache, or disk1/system.
		vmsMgr = vms.New(filepath.Join(filepath.Dir(*cfgPath), "vms"), layout.Writable, func() (vms.Paths, error) {
			_, ad, err := b.AppPaths()
			d := filepath.Dir(ad)
			return vms.Paths{Domains: filepath.Join(d, "domains"), ISOs: filepath.Join(d, "isos")}, err
		})
		vmsMgr.Chown = shares.ChownNobodyUsers
		vmsMgr.SharesRoot = b.PoolMount() // shares as folders in a VM (virtiofs)
		// A disk may go to a VM (with its controller) only when the NAS has
		// no use for it at all. When in doubt it stays.
		vmsMgr.DiskInUse = func(name string) bool {
			disks, err := b.Disks(ctx)
			if err != nil {
				return true
			}
			for _, d := range disks {
				if filepath.Base(d.Device) == name || d.Name == name {
					return d.System || d.Role != storage.RoleUnassigned || slices.ContainsFunc(d.Partitions, func(p storage.Partition) bool { return len(p.Mountpoints) > 0 })
				}
			}
			return !strings.HasPrefix(name, "loop") // not a disk it knows
		}
		appsMgr.SetConfig(cfg.Apps, *cfgPath)
		appsMgr.DiskAppData = b.DiskAppData
		appsMgr.PoolUp = func() bool { return isMountPoint(b.PoolMount()) }
		appsMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelInfo, title, msg) }
		replicaMgr = replica.New(filepath.Join(filepath.Dir(*cfgPath), "backup-jobs"), layout.Writable, b.PoolMount())
		replicaMgr.PoolUp = func() bool { return isMountPoint(b.PoolMount()) }
		replicaMgr.Chown = shares.ChownNobodyUsers
		replicaMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelError, title, msg) }
		appsMgr.BackupRoot = func() (string, error) {
			if !isMountPoint(b.PoolMount()) {
				return "", errors.New("어레이가 시작되지 않았습니다")
			}
			return filepath.Join(b.PoolMount(), "backups", "appdata"), nil
		}
		appsMgr.TZ = func() string {
			if cfg.System.Timezone != "" {
				return cfg.System.Timezone
			}
			return "UTC"
		}
		appsMgr.SetReserved(reservedPorts(listenPort(cfg.Server.Listen), listenPort(cfg.Server.TLSListen)))
		// Sync/scrub and app maintenance, rebuilt whenever a setting changes.
		sched.Path = filepath.Join(b.SystemDir(), "schedule.json")
		osCheck := osUpdateCheck(ctx, updater, notifier, sched)
		reschedule = func() {
			setSchedules(ctx, sched, jobManager, b, appsMgr, sharesMgr, scriptsMgr, replicaMgr, osCheck, notifier)
		}
		scriptsMgr.OnChange = reschedule
		replicaMgr.OnChange = reschedule
		b.OnSettings = reschedule
		appsMgr.OnSettings = reschedule
		reschedule()
		mainCtx := ctx
		b.AfterStart = func(ctx context.Context) {
			notifier.SetLogPath(filepath.Join(b.SystemDir(), "notifications.json"))
			if err := sharesMgr.Apply(context.WithoutCancel(ctx)); err != nil {
				slog.Error("SMB shares", "err", err)
			}
			drivesMgr.Start(context.WithoutCancel(ctx))
			// Apps after the storage they live on; pulls can take a while.
			go appsMgr.Start(context.WithoutCancel(ctx))
			go vmsMgr.StartAll(context.WithoutCancel(ctx))
			go scriptsMgr.OnArray(context.WithoutCancel(ctx), scripts.ArrayStart)
			go func() { // the disks are awake now; the daily measure follows
				time.Sleep(2 * time.Minute)
				if err := sharesMgr.MeasureUsage(context.WithoutCancel(ctx)); err != nil {
					slog.Warn("share usage", "err", err)
				}
			}()
			go func() { // the daily tasks whose time passed while it was off
				select {
				case <-time.After(10 * time.Minute):
				case <-mainCtx.Done():
					return
				}
				if isMountPoint(b.PoolMount()) { // else after the next start
					sched.CatchUp()
				}
			}()
		}
		b.BeforeStop = func(ctx context.Context) error {
			scriptsMgr.OnArray(ctx, scripts.ArrayStop) // while the disks are still there
			replicaMgr.StopAll()                       // a copy goes on next time
			if err := vmsMgr.StopAll(ctx); err != nil {
				return err
			}
			if err := appsMgr.Stop(ctx); err != nil {
				return fmt.Errorf("앱을 멈추지 못했습니다: %w", err)
			}
			if err := sharesMgr.Stop(ctx); err != nil {
				return err
			}
			drivesMgr.Stop(ctx)
			return nil
		}
		if err := sharesMgr.Apply(ctx); err != nil { // services stay off until the pool is up
			slog.Warn("SMB shares", "err", err)
		}
		if cfg.Storage.SnapRAID.AutostartEnabled() {
			// Mounting can take a while (device timeouts for missing disks);
			// the API serves meanwhile and reports the array as stopped.
			go func() {
				if err := b.Start(ctx); err != nil {
					slog.Error("array did not start", "err", err)
					return // not confirmed: three such boots fall back to the other slot
				}
				blessSoon(ctx, updater)
				resumeRebuild(jobManager, b)
			}()
		}
	}

	// Web UI login: admin password hash and session key next to the config
	// on the boot USB (docs/ko/design-auth.md).
	cfgDir := filepath.Dir(*cfgPath)
	authStore, err := auth.New(filepath.Join(cfgDir, "admin.hash"), filepath.Join(cfgDir, "session.key"))
	if err != nil {
		return err
	}
	if !authStore.HasPassword() {
		slog.Warn("no admin password yet: open the web UI from this network to set one")
	}

	// A copy of the settings at the end of the boot USB, for when a new image
	// is written to it. Not while running on fallback settings.
	if *fallbackPath != "" && source == config.SourceFile {
		save := copySettings(cfgDir)
		defer save() // also the last change before a shutdown
		go func() {
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				save()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}

	// SSH: off unless enabled in the web UI, key-only. Only on the installed
	// OS (it runs with -fallback-config): in development this would stop the
	// developer's own SSH server.
	var sshMgr *sshsvc.Manager
	if *fallbackPath != "" {
		sshMgr = sshsvc.New(cfg, *cfgPath, layout.Writable)
		if err := sshMgr.Apply(ctx); err != nil {
			slog.Warn("SSH", "err", err)
		}
	}

	var sys sysinfo.Provider = sysinfo.Mock{}
	var network *netinfo.Sampler
	if cfg.System.Metrics == "host" {
		sampler := sysinfo.NewSampler()
		go sampler.Run(ctx, 2*time.Second)
		sys = sampler
		network = netinfo.New()
		go network.Run(ctx, 3*time.Second)
	}

	// Network addressing from the settings page (installed OS only).
	var netMgr *netconf.Manager
	if *fallbackPath != "" {
		netMgr = netconf.New(cfg.System.Network, *cfgPath, layout.Writable)
		netMgr.ApplyWake(cfg.System.WakeOnLAN)
		if _, port, err := net.SplitHostPort(cfg.Server.TLSListen); err == nil {
			netMgr.HTTPSPort = port
		}
		netMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelWarning, title, msg) }
	}

	// HTTPS: self-signed certificate on the USB, re-checked every 10 minutes
	// (the address may arrive by DHCP after the daemon starts).
	var certs *tlscert.Store
	if cfg.Server.TLSListen != "" {
		certs = &tlscert.Store{Dir: filepath.Join(cfgDir, "tls")}
		host, _ := os.Hostname()
		if made, err := certs.Ensure(host, tlscert.LocalIPs()); err != nil {
			return fmt.Errorf("TLS certificate: %w", err)
		} else if made {
			slog.Info("created a self-signed TLS certificate", "fingerprint", certs.Info().Fingerprint)
		}
		if sysMgr != nil {
			sysMgr.OnHostname = func(ctx context.Context, name string) {
				if _, err := certs.Ensure(name, tlscert.LocalIPs()); err != nil {
					slog.Warn("TLS certificate after rename", "err", err)
				}
				// Bonjour and WS-Discovery announce the new name.
				_, _ = sysexec.Run(ctx, "systemctl", "try-restart", "avahi-daemon.service", "wsdd2.service")
			}
		}
		if netMgr != nil {
			netMgr.OnActivated = func() {
				host, _ := os.Hostname()
				if _, err := certs.Ensure(host, tlscert.LocalIPs()); err != nil {
					slog.Warn("TLS certificate", "err", err)
				}
			}
		}
		go func() {
			t := time.NewTicker(10 * time.Minute)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					host, _ := os.Hostname()
					if made, err := certs.Ensure(host, tlscert.LocalIPs()); err != nil {
						slog.Warn("TLS certificate", "err", err)
					} else if made {
						slog.Info("renewed the TLS certificate (name, address or expiry)", "fingerprint", certs.Info().Fingerprint)
					}
				}
			}
		}()
	}

	// A domain name with a Let's Encrypt certificate (when set up).
	var domainMgr *domain.Manager
	if certs != nil && *fallbackPath != "" {
		domainMgr = domain.New(certs.Dir, layout.Writable)
		domainMgr.Install, domainMgr.Address = certs.Install, netconf.LANAddress
		certs.Managed = domainMgr.Active
		go domainMgr.Run(ctx)
	}

	// Off and on at set times.
	var powerMgr *power.Manager
	if *fallbackPath != "" {
		powerMgr = power.New(*cfgPath, layout.Writable, cfg.System.PowerSchedule)
		powerMgr.Missed = func(in func(time.Time) bool) (out []string) {
			names := map[string]string{"sync": "패리티 동기화", "scrub": "패리티 검사", "app-backup": "앱 백업"}
			for _, e := range sched.Within(in) {
				if n := names[e.Name]; n != "" {
					out = append(out, n+" "+e.Spec)
				}
			}
			return out
		}
		powerMgr.Busy = func() bool {
			if jobManager == nil {
				return false
			}
			_, running := jobManager.Current()
			return running
		}
		powerMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelWarning, title, msg) }
		powerMgr.Recording = power.Recording
		powerMgr.Shutdown = powerOff
		go powerMgr.Watch(ctx)
	}

	// A UPS on USB is found by itself.
	var upsMgr *ups.Manager
	if *fallbackPath != "" {
		upsMgr = ups.New(*cfgPath, layout.Writable, cfg.System.UPSMinutes)
		upsMgr.Test = os.Getenv("OPENRAID_UPS_TEST")
		upsMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelWarning, title, msg) }
		upsMgr.Shutdown = func() {
			// A running sync or copy is stopped first; both can continue later.
			if jobManager != nil {
				if j, running := jobManager.Current(); running {
					_ = jobManager.Cancel(j.ID)
					done := make(chan struct{})
					go func() { jobManager.Wait(); close(done) }()
					select {
					case <-done:
					case <-time.After(time.Minute):
						slog.Warn("job did not stop before the shutdown", "job", j.Kind)
					}
				}
			}
			powerMgr.BeforeShutdown(false, time.Now())
			powerOff()
		}
		go upsMgr.Watch(ctx)
	}

	// Firewall: LAN only, on the installed OS (in development it would
	// change the developer's machine).
	var accessMgr *access.Manager
	var backupMgr *backup.Manager
	if *fallbackPath != "" {
		backupMgr = &backup.Manager{ConfigPath: *cfgPath, Writable: layout.Writable, Restart: layout.Restart,
			Disks: func() ([]storage.Disk, error) { return store.Disks(ctx) }}
		var err error
		if accessMgr, err = access.New(cfg.Server, *cfgPath, layout.Writable, web); err != nil {
			return fmt.Errorf("server.listen: %w", err)
		}
		accessMgr.Services = func() []access.Service { return reachable(sshMgr, sharesMgr, appsMgr) }
		accessMgr.LoadRules = func(on bool, allow []string, ports firewall.Ports) error {
			return firewall.Apply(context.Background(), sysexec.RunInput, on, allow, ports)
		}
		accessMgr.RulesPresent = func() bool {
			r, err := sysexec.Run(context.Background(), "nft", "list", "table", "inet", firewall.Table)
			return err == nil && r.ExitCode == 0
		}
		accessMgr.Notify = func(title, msg string) { notifier.Notify(notify.LevelWarning, title, msg) }
		accessMgr.OnSaved = func(a access.Settings) {
			if netMgr != nil {
				netMgr.SetHTTPSPort(a.HTTPSPort)
			}
			if appsMgr != nil {
				appsMgr.SetReserved(reservedPorts(a.HTTPPort, a.HTTPSPort))
			}
		}
		accessMgr.Reconcile() // rules before the first connection
		go accessMgr.Run(ctx)
	}

	// Switched off from the web UI: still on again at the scheduled time.
	userOff := powerOff
	if powerMgr != nil {
		userOff = func() {
			powerMgr.BeforeShutdown(true, time.Now())
			powerOff()
		}
	}

	// Sample shares, apps and VMs belong to the sample disks only.
	var samples inventory.Provider = inventory.Empty{}
	if store.Name() == "mock" {
		samples = inventory.NewMock()
	}

	var keepLogs *logkeep.Keeper // installed OS only: a developer's journal is not ours
	if *fallbackPath != "" {
		keepLogs = logs
		go logs.Start(ctx)
	}
	handler := api.New(api.Deps{
		Logins:        logins,
		Logs:          keepLogs,
		Storage:       store,
		Inventory:     samples,
		Sys:           sys,
		WebDir:        cfg.Server.WebDir,
		ConfigSource:  source,
		Jobs:          jobManager,
		ScrubDefaults: scrubDefaults,
		RemoteChanges: cfg.Server.AllowRemoteChanges,
		Shares:        sharesMgr,
		Apps:          appsMgr,
		Scripts:       scriptsMgr,
		Replica:       replicaMgr,
		Drives:        drivesMgr,
		NetShares:     netShares,
		Remember:      snapraid.RememberLogin,
		Netconf:       netMgr,
		Access:        accessMgr,
		Backup:        backupMgr,
		VMs:           vmsMgr,
		Auth:          authStore,
		ConfigWarnings: func() []string {
			if cfg.SharesProblem != nil {
				return []string{"공유 폴더 설정에 오류가 있어 공유가 꺼져 있습니다: " + cfg.SharesProblem.Error()}
			}
			return nil
		}(),
		SSH: sshMgr,
		OnAdminPassword: func(ctx context.Context, user, password string) error {
			if sshMgr == nil {
				return nil
			}
			return sshMgr.SetAdminPassword(ctx, user, password)
		},
		TLS:      certs,
		Domain:   domainMgr,
		UPS:      upsMgr,
		Power:    powerMgr,
		System:   sysMgr,
		Notify:   notifier,
		Network:  network,
		Update:   updater,
		Reboot:   reboot,
		Shutdown: userOff,
		LiveWarnings: func() []string {
			var w []string
			if appsMgr != nil && appsMgr.Problem() != "" {
				w = append(w, appsMgr.Problem())
			}
			if appsMgr != nil {
				w = append(w, appsMgr.TroubleTexts()...)
			}
			if sharesMgr != nil && sharesMgr.Trouble() != "" {
				w = append(w, sharesMgr.Trouble())
			}
			if *fallbackPath == "" {
				return w
			}
			return append(w, bootUSBProblems()...)
		},
	})
	web.Plain, web.Secure = handler, handler
	if certs != nil {
		web.GetCertificate = certs.GetCertificate
		web.Plain = api.RedirectToHTTPS(handler, func() string {
			if accessMgr != nil {
				return accessMgr.HTTPSAddr()
			}
			return cfg.Server.TLSListen
		})
	}

	// Without an array that starts at boot, a running API is the health check.
	if _, isArray := store.(*snapraid.Backend); !isArray || !cfg.Storage.SnapRAID.AutostartEnabled() {
		blessSoon(ctx, updater)
	}

	if b, ok := store.(*snapraid.Backend); ok && *fallbackPath != "" {
		g := &guard{pool: b, shares: sharesMgr, apps: appsMgr, notify: func(l notify.Level, title, msg string) { notifier.Notify(l, title, msg) }, records: power.RecordingIn, now: time.Now}
		go g.run(ctx)
	}
	go watchProblems(ctx, notifier, store, func() []string {
		var out []string
		if cfg.SharesProblem != nil {
			out = append(out, "공유 폴더 설정에 오류가 있어 공유가 꺼져 있습니다: "+cfg.SharesProblem.Error())
		}
		if *fallbackPath != "" {
			out = append(out, bootUSBProblems()...)
		}
		if appsMgr != nil {
			out = append(out, appsMgr.Troubles(ctx)...)
		}
		if sharesMgr != nil && sharesMgr.Trouble() != "" {
			out = append(out, sharesMgr.Trouble())
		}
		return out
	})

	slog.Info("openraidd starting", "backend", store.Name(), "web", cfg.Server.WebDir, "version", version.Version)
	if err := web.Open(false, cfg.Server.Listen); err != nil {
		return err
	}
	if certs != nil {
		if err := web.Open(true, cfg.Server.TLSListen); err != nil {
			return err
		}
	}
	shutdown := web.Shutdown

	select {
	case err := <-web.Failed:
		return err
	case <-restart:
		slog.Info("restarting to switch the storage backend")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = shutdown(shutdownCtx)
		return errRestart
	case <-ctx.Done():
		slog.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return shutdown(shutdownCtx)
	}
}

// copySettings returns a function that updates the settings copy on the boot
// USB when something changed. A problem is logged once.
func copySettings(cfgDir string) func() {
	var mu sync.Mutex
	last := ""
	return func() {
		mu.Lock()
		defer mu.Unlock()
		a, err := usbcopy.Find(filepath.Dir(cfgDir))
		saved := false
		if err == nil {
			saved, err = a.Save(cfgDir)
		}
		switch {
		case err != nil && err.Error() != last:
			last = err.Error()
			slog.Warn("settings copy on the boot USB", "err", err)
		case saved:
			last = ""
			slog.Info("settings copied to the end of the boot USB")
		}
	}
}

// setSchedules (re)builds the scheduled tasks from the current settings:
// sync/scrub as jobs (a scheduled sync goes through the same guard as a
// manual one and is recorded as "refused" when the guard stops it — it
// never forces), the weekly appdata backup (a job) and the daily image
// update check (digests only).
// osUpdateCheck looks for a new OpenRAID version once a day and tells once
// per version (nil without updates: development machines).
func osUpdateCheck(ctx context.Context, u *update.Manager, n *notify.Manager, sched *schedule.Scheduler) *schedule.Entry {
	if u == nil {
		return nil
	}
	return &schedule.Entry{Name: "os-update-check", Spec: "40 4 * * *", CatchUp: true, Run: func() {
		if u.Status().Disabled != "" {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		rel, err := u.Check(ctx)
		if err != nil || rel == nil || !sched.Once("os-update", strconv.FormatInt(rel.Serial, 10)) {
			return
		}
		what := "새 버전"
		if rel.Security {
			what = "보안 업데이트"
		}
		n.Notify(notify.LevelWarning, "OpenRAID "+what+" "+rel.Version, "설정 › 업데이트에서 받아 두고 다시 시작하면 적용됩니다.")
	}}
}

func setSchedules(ctx context.Context, sched *schedule.Scheduler, jm *jobs.Manager, b *snapraid.Backend, am *apps.Manager, sh *shares.Manager, sm *scripts.Manager, rm *replica.Manager, osCheck *schedule.Entry, nt *notify.Manager) {
	run := func(kind string, op func(context.Context, func(storage.Progress)) error) func() {
		return func() {
			_, err := jm.Start(kind, "schedule", func(ctx context.Context, report func(storage.Progress), log func(string)) error {
				return op(ctx, func(p storage.Progress) {
					if p.LogLine != "" {
						log(p.LogLine)
					}
					report(p)
				})
			})
			if err != nil {
				slog.Warn("scheduled task skipped", "task", kind, "err", err)
			}
		}
	}
	syncSpec, scrubSpec, _ := b.Schedule()
	if !b.Protected() {
		// Nothing to sync without a parity disk.
		syncSpec, scrubSpec = schedule.Off, schedule.Off
	}
	entries := []schedule.Entry{
		{Name: "sync", Spec: syncSpec, Run: run("sync", func(ctx context.Context, r func(storage.Progress)) error {
			return b.Sync(ctx, storage.SyncOptions{}, r)
		})},
		{Name: "scrub", Spec: scrubSpec, Run: run("scrub", func(ctx context.Context, r func(storage.Progress)) error {
			_, _, opts := b.Schedule()
			return b.Scrub(ctx, opts, r)
		})},
		{Name: "app-backup", Spec: am.Settings().Backup, Run: func() {
			if len(am.Names()) > 0 {
				run("app-backup", func(ctx context.Context, r func(storage.Progress)) error {
					return am.Backup(ctx, 0, func(line string) { r(storage.Progress{Indefinite: true, Message: line, LogLine: line}) })
				})()
			}
		}},
		// Files deleted over SMB leave the recycle bins after their days.
		{Name: "share-usage", Spec: "30 5 * * *", CatchUp: true, Run: func() {
			if sh == nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
			defer cancel()
			if err := sh.MeasureUsage(ctx); err != nil {
				slog.Warn("share usage", "err", err)
			}
			// The disks are awake now: also hand over what apps made as
			// root, which Windows could not delete.
			if n, err := sh.FixAllOwners(ctx); err != nil {
				slog.Warn("share owners", "fixed", n, "err", err)
			} else if n > 0 {
				slog.Info("share owners fixed", "entries", n)
				if by := strings.Join(am.RootWriters(), ", "); by != "" && nt != nil && sched.Once("root-writers", by) { // once per set of apps, not every day
					nt.Notify(notify.LevelWarning, "앱이 만든 파일의 권한을 고쳤습니다", fmt.Sprintf("공유 폴더에서 Windows 로 지울 수 없던 파일 %d개를 고쳤습니다. 만들었을 수 있는 앱: %s. 앱 편집에서 \"공유 계정으로 실행\"을 켜면 다시 생기지 않습니다.", n, by))
				}
			}
		}},
		{Name: "recycle-clean", Spec: "15 5 * * *", CatchUp: true, Run: func() {
			if sh == nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, time.Hour)
			defer cancel()
			if freed, err := sh.CleanRecycle(ctx); err != nil {
				slog.Warn("recycle bins", "err", err)
			} else if freed > 0 {
				slog.Info("recycle bins emptied", "bytes", freed)
			}
		}},
		{Name: "app-update-check", Spec: am.Settings().UpdateCheck, Run: func() {
			if len(am.Names()) == 0 {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			if err := am.CheckUpdates(ctx); err != nil {
				slog.Warn("app update check", "err", err)
			}
			am.UpdateAll(ctx) // the apps that update by themselves
		}},
	}
	if osCheck != nil {
		entries = append(entries, *osCheck)
	}
	for name, spec := range sm.Scheduled() {
		entries = append(entries, schedule.Entry{Name: "script-" + name, Spec: spec, Run: func() {
			if err := sm.Run(name, "일정"); err != nil {
				slog.Warn("scheduled script", "script", name, "err", err)
			}
		}})
	}
	for name, spec := range rm.Scheduled() {
		entries = append(entries, schedule.Entry{Name: "backup-" + name, Spec: spec, Run: func() {
			if err := rm.Start(name, "일정"); err != nil {
				slog.Warn("scheduled backup job", "job", name, "err", err)
			}
		}})
	}
	if err := sched.Set(entries); err != nil {
		slog.Error("schedules", "err", err)
	}
}

// bootUSBProblems notices a boot USB that was pulled out while running: the
// OS keeps going from RAM, but settings cannot be saved and the next boot
// fails. The label link disappears with the device.
func bootUSBProblems() []string {
	_, err := os.Stat("/dev/disk/by-label/" + discovery.BootLabel)
	if err != nil { // a stick from before the rename (udev also links it as OPENRAID)
		_, err = os.Stat("/dev/disk/by-label/" + discovery.LegacyBootLabel)
	}
	if err != nil {
		return []string{"부팅 USB 를 찾을 수 없습니다 — 설정 변경이 저장되지 않고, 다시 시작하면 부팅되지 않습니다. USB 를 다시 꽂으세요"}
	}
	// Plugged back in: systemd does not remount it by itself (seen in the
	// VM), so settings would still not be saved. Mount it again.
	if !isMountPoint("/boot") {
		if r, err := sysexec.Run(context.Background(), "systemctl", "restart", "boot.mount"); err != nil || r.ExitCode != 0 {
			return []string{"부팅 USB 가 다시 연결됐지만 마운트하지 못했습니다 — 다시 시작하세요"}
		}
		slog.Info("boot USB is back; remounted /boot")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/boot", &st); err == nil && st.Bavail*uint64(st.Bsize) < 32<<20 {
		return []string{"부팅 USB 에 남은 공간이 거의 없습니다 — 설정이 저장되지 않을 수 있습니다. USB 에 직접 넣은 파일이 있으면 지우세요"}
	}
	return nil
}

// isMountPoint compares the device of p with its parent's.
func isMountPoint(p string) bool {
	a, err1 := os.Stat(p)
	b, err2 := os.Stat(filepath.Dir(p))
	if err1 != nil || err2 != nil {
		return false
	}
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	return ok1 && ok2 && sa.Dev != sb.Dev
}

// blessSoon confirms the running A/B slot after a minute of healthy
// running (design-os-image.md §6). An image that never gets here is not
// confirmed and systemd-boot falls back after three boots.
func blessSoon(ctx context.Context, u *update.Manager) {
	if u == nil {
		return
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		if ok, err := u.Bless(); err != nil {
			slog.Warn("confirm boot slot", "err", err)
		} else if ok {
			slog.Info("boot slot confirmed after a healthy start")
		}
	}()
}

// jobLabel names job kinds in notifications.
var jobLabel = map[string]string{
	"sync": "패리티 동기화", "force-sync": "강제 패리티 동기화", "scrub": "패리티 검사", "stop": "어레이 정지",
	"start": "어레이 시작", "import": "어레이 가져오기", "create": "어레이 만들기", "add-disk": "디스크 추가", "shr-mirror": "미러 만들기",
	"replace": "디스크 교체", "rebuild": "디스크 복구", "repair": "손상된 파일 되살리기", "parity-swap": "패리티 옮기기", "copy-in": "파일 가져오기", "net-copy-in": "네트워크로 가져오기",
	"update": "OS 업데이트 준비",
}

// longJobs are worth a "done" message even when they succeed.
var longJobs = map[string]bool{"rebuild": true, "repair": true, "parity-swap": true, "copy-in": true, "net-copy-in": true, "create": true, "replace": true, "update": true}

func notifyJob(n *notify.Manager, j jobs.Job) {
	label := jobLabel[j.Kind]
	if label == "" {
		label = j.Kind
	}
	switch j.State {
	case jobs.Failed:
		n.Notify(notify.LevelError, label+" 실패", j.Error)
	case jobs.Refused:
		n.Notify(notify.LevelWarning, label+" 거부됨 (안전장치)", strings.Join(j.Reasons, " / "))
	case jobs.Succeeded:
		if longJobs[j.Kind] {
			n.Notify(notify.LevelInfo, label+" 완료", label+"을(를) 마쳤습니다.")
		}
	}
}

// watchProblems turns new array/disk problems into notifications. Every
// 2 minutes is cheap: Array() and Disks() use cached status (no disk wakes).
func watchProblems(ctx context.Context, n *notify.Manager, store storage.Backend, extra func() []string) {
	check := func() {
		a, err := store.Array(ctx)
		if err != nil {
			return
		}
		problems := append([]string{}, a.Problems...)
		if disks, err := store.Disks(ctx); err == nil {
			for _, d := range disks {
				if d.SMARTKnown && !d.SMARTOK {
					problems = append(problems, fmt.Sprintf("%s(%s) SMART 경고 — 디스크 고장 징후", d.Name, d.Model))
				}
			}
		}
		problems = append(problems, extra()...)
		level := notify.LevelWarning
		if a.State == storage.ArrayDegraded || (a.State == storage.ArrayStopped && !a.StoppedByUser && a.DataDisks > 0) {
			level = notify.LevelError
		}
		n.Observe(level, problems)
	}
	// Let the array start before the first look (it only records the state).
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}
	check()
	t := time.NewTicker(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

// resumeRebuild continues a disk replacement: after the replace plan
// restarted the daemon (or after any reboot during a rebuild) the slots
// still marked for rebuild are restored from parity as a job.
func resumeRebuild(jm *jobs.Manager, b *snapraid.Backend) {
	pending := b.RebuildPending()
	if len(pending) == 0 {
		return
	}
	if err := b.RebuildReady(); err != nil {
		slog.Warn("disk rebuild pending but not possible now", "slots", pending, "err", err)
		return
	}
	slog.Info("resuming disk rebuild", "slots", pending)
	_, err := jm.Start(snapraid.OpRebuild, "auto", func(ctx context.Context, report func(storage.Progress), log func(string)) error {
		return b.Rebuild(ctx, func(p storage.Progress) {
			if p.LogLine != "" {
				log(p.LogLine)
			}
			report(p)
		})
	})
	if err != nil {
		slog.Warn("rebuild not started", "err", err)
	}
}

// loadConfig picks the config file. With a fallback (installed systems) a
// broken or missing boot-USB config never stops the daemon: it runs on the
// backup or built-in config and reports why through the API.
func loadConfig(path, fallback string) (config.Config, config.Source, error) {
	if fallback != "" {
		cfg, src, err := config.LoadWithFallback(path, fallback)
		if src == "" {
			return cfg, src, err
		}
		if err != nil {
			slog.Warn("not using primary config", "path", path, "using", src, "reason", err)
		}
		return cfg, src, nil
	}
	// Development: a missing file is fine unless -config was given explicitly.
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	cfg, err := config.Load(path, !explicit)
	if err != nil {
		return cfg, "", err
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return cfg, config.SourceDefaults, nil
	}
	return cfg, config.SourceFile, nil
}

func newBackend(ctx context.Context, sc config.StorageConfig) (storage.Backend, error) {
	switch sc.Backend {
	case "mock":
		return mock.New(), nil
	case "host":
		// Real disks, read-only, no array. SMART is cached for 30 s.
		return host.New(30 * time.Second), nil
	case "snapraid":
		b := snapraid.New(*sc.SnapRAID) // started in run(), after the job manager exists
		go b.RefreshLoop(ctx)
		return b, nil
	case "nonraid":
		return nil, fmt.Errorf("storage backend %q is not implemented yet", sc.Backend)
	default:
		return nil, fmt.Errorf("unknown storage backend %q", sc.Backend)
	}
}

func listenPort(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// reservedPorts are the host ports apps may not publish. 80 and 443 are
// free for an app (a reverse proxy) once the web UI uses other ports.
func reservedPorts(http, https int) map[int]string {
	m := map[int]string{22: "SSH", 445: "SMB", 111: "NFS", 2049: "NFS", 20048: "NFS", http: "관리 화면", https: "관리 화면"}
	delete(m, 0)
	return m
}

// reachable lists what the NAS offers on the network besides the web UI;
// the firewall opens the ports of what runs, and only those.
func reachable(ssh *sshsvc.Manager, sh *shares.Manager, am *apps.Manager) []access.Service {
	smb := access.Service{Name: "공유 폴더 (SMB)", Reason: "공유가 없거나 어레이가 멈춤", TCP: []int{445}}
	find := access.Service{Name: "네트워크에서 이 서버 찾기 (Windows·macOS)", Reason: smb.Reason, TCP: []int{5357}, UDP: []int{3702, 5353}}
	if sh != nil {
		if n := sh.Serving(); n > 0 {
			smb.Open, smb.Reason = true, fmt.Sprintf("공유 %d개", n)
			find.Open, find.Reason = true, "공유가 있을 때"
		}
	}
	nfs := access.Service{Name: "공유 폴더 (NFS)", Reason: "NFS 로 연 공유가 없음", TCP: shares.NFSPorts.TCP, UDP: shares.NFSPorts.UDP}
	if sh != nil {
		if n := sh.NFSServing(); n > 0 {
			nfs.Open, nfs.Reason = true, fmt.Sprintf("NFS 공유 %d개", n)
		}
	}
	sshd := access.Service{Name: "SSH", Reason: "설정 › 터미널에서 꺼짐", TCP: []int{22}}
	if ssh != nil && ssh.Listening() {
		sshd.Open, sshd.Reason = true, "설정 › 터미널에서 켜짐"
	}
	out := []access.Service{smb, nfs, find,
		{Name: "이름으로 찾기 (LLMNR)", Reason: "항상", TCP: []int{5355}, UDP: []int{5355}, Open: true}, sshd}
	if am != nil {
		for _, x := range am.Exposed() {
			why := "앱 포트 (컨테이너로 전달)"
			if x.Host {
				why = "host 네트워크 앱"
			}
			out = append(out, access.Service{Name: x.App, Reason: why, TCP: x.TCP, UDP: x.UDP, Open: true, Forwarded: !x.Host})
		}
	}
	return out
}

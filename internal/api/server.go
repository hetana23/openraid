// Package api exposes the REST API used by the web UI, the CLI and
// third-party automation. All clients go through the same endpoints.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/access"
	"github.com/openraid/openraid/internal/apps"
	"github.com/openraid/openraid/internal/auth"
	"github.com/openraid/openraid/internal/backup"
	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/domain"
	"github.com/openraid/openraid/internal/drives"
	"github.com/openraid/openraid/internal/inventory"
	"github.com/openraid/openraid/internal/jobs"
	"github.com/openraid/openraid/internal/logkeep"
	"github.com/openraid/openraid/internal/netconf"
	"github.com/openraid/openraid/internal/netinfo"
	"github.com/openraid/openraid/internal/notify"
	"github.com/openraid/openraid/internal/plan"
	"github.com/openraid/openraid/internal/power"
	"github.com/openraid/openraid/internal/replica"
	"github.com/openraid/openraid/internal/scripts"
	"github.com/openraid/openraid/internal/shares"
	"github.com/openraid/openraid/internal/shr"
	"github.com/openraid/openraid/internal/sshsvc"
	"github.com/openraid/openraid/internal/storage"
	"github.com/openraid/openraid/internal/sysconf"
	"github.com/openraid/openraid/internal/sysexec"
	"github.com/openraid/openraid/internal/sysinfo"
	"github.com/openraid/openraid/internal/tlscert"
	"github.com/openraid/openraid/internal/update"
	"github.com/openraid/openraid/internal/ups"
	"github.com/openraid/openraid/internal/version"
	"github.com/openraid/openraid/internal/vms"
)

// Deps are the services the API exposes.
type Deps struct {
	Storage   storage.Backend
	Inventory inventory.Provider
	Sys       sysinfo.Provider // may be nil (metrics reported as zero)
	WebDir    string           // built web UI; empty disables static serving
	// ConfigSource says which config file the daemon is running on, so the
	// UI can warn when the boot USB's settings could not be used.
	ConfigSource config.Source
	// Jobs runs long storage operations; nil disables /api/v1/jobs.
	Jobs *jobs.Manager
	// Plans holds previewed operations; created automatically when nil.
	Plans *plan.Store
	// ScrubDefaults are used when a scrub request leaves fields empty.
	ScrubDefaults storage.ScrubOptions
	// RemoteChanges allows state-changing requests from other machines.
	// Until the web UI has a login (roadmap), only loopback clients may
	// change anything (design-snapraid-backend.md §9, Q5).
	RemoteChanges bool
	// Shares manages SMB shares; nil serves the mock inventory's list.
	Shares *shares.Manager
	// Apps manages Docker apps; nil serves the mock inventory.
	Apps *apps.Manager
	// VMs runs virtual machines; nil serves the mock inventory.
	VMs *vms.Manager
	// Scripts runs the user's scripts; nil without a boot USB.
	Scripts *scripts.Manager
	// Replica runs backup jobs to another NAS; nil without a boot USB.
	Replica *replica.Manager
	Drives  *drives.Manager // cloud drives
	// NetShares lists another computer's SMB shares and Remember keeps its
	// login for a network import (snapraid backend; nil: not offered).
	NetShares func(ctx context.Context, host, user, password string) ([]string, error)
	Remember  func(user, password string) string
	// Backup saves and restores the settings; nil on development machines.
	Backup *backup.Manager
	// Access is the firewall and the web UI ports; nil on development machines.
	Access *access.Manager
	// Netconf changes network addressing; nil on development machines.
	Netconf *netconf.Manager
	// Auth is the web UI login. Nil (tests, development) keeps the old
	// rule: reads open, writes only from this machine.
	Auth *auth.Store
	// Logins remembers who signed in; created when nil.
	Logins *auth.Logins
	// Logs keeps warnings across restarts; nil on development machines.
	Logs *logkeep.Keeper
	// SSH switches the SSH server; nil hides the settings.
	SSH *sshsvc.Manager
	// TLS is the web UI certificate (shown on the system page); may be nil.
	TLS *tlscert.Store
	// Domain is the NAS's name and Let's Encrypt certificate; nil hides it.
	Domain *domain.Manager
	// UPS on USB; nil on development machines.
	UPS *ups.Manager
	// Power turns the machine off and on at set times; may be nil.
	Power *power.Manager
	// System edits host name, time zone and NTP; nil hides the settings.
	System *sysconf.Manager
	// Notify records and sends notifications; nil serves the mock list.
	Notify *notify.Manager
	// Network lists the real interfaces; nil serves the mock list.
	Network *netinfo.Sampler
	// Update installs new OS images into the spare A/B slot; may be nil.
	Update *update.Manager
	// Reboot restarts the machine; nil disables the endpoint.
	Reboot func()
	// Shutdown powers the machine off (after stopping the array); nil
	// disables the endpoint.
	Shutdown func()
	// ConfigWarnings are config problems that did not stop the daemon
	// (e.g. an invalid shares section), shown on the dashboard.
	ConfigWarnings []string
	// LiveWarnings are checked on every request (e.g. boot USB pulled out).
	LiveWarnings func() []string
	// OnAdminPassword is told every new admin password (the SSH admin
	// account uses the same one). May be nil.
	OnAdminPassword func(ctx context.Context, user, password string) error
}

// Server serves /api/v1 and, optionally, the built web UI.
type Server struct {
	store     storage.Backend
	inv       inventory.Provider
	sys       sysinfo.Provider
	started   time.Time
	cfgSrc    config.Source
	jobs      *jobs.Manager
	plans     *plan.Store
	scrub     storage.ScrubOptions
	remote    bool
	shares    *shares.Manager
	apps      *apps.Manager
	scripts   *scripts.Manager
	replica   *replica.Manager
	drives    *drives.Manager
	netShares func(ctx context.Context, host, user, password string) ([]string, error)
	remember  func(user, password string) string
	netconf   *netconf.Manager
	access    *access.Manager
	backup    *backup.Manager
	vms       *vms.Manager
	auth      *auth.Store
	limiter   *auth.Limiter
	logins    *auth.Logins
	logs      *logkeep.Keeper
	ssh       *sshsvc.Manager

	onAdminPassword func(ctx context.Context, user, password string) error
	cfgWarnings     []string
	liveWarnings    func() []string
	tls             *tlscert.Store
	domain          *domain.Manager
	ups             *ups.Manager
	powerSchedule   *power.Manager
	sysconf         *sysconf.Manager
	notify          *notify.Manager
	network         *netinfo.Sampler
	update          *update.Manager
	reboot          func()
	shutdown        func()
	webDir          string
	mux             *http.ServeMux
}

// New builds the HTTP handler. WebDir may be empty or missing; the API still
// works and "/" then returns 404.
func New(d Deps) *Server {
	s := &Server{
		store: d.Storage, inv: d.Inventory, sys: d.Sys,
		started: time.Now(), cfgSrc: d.ConfigSource, webDir: d.WebDir, mux: http.NewServeMux(),
		jobs: d.Jobs, plans: d.Plans, scrub: d.ScrubDefaults, remote: d.RemoteChanges, shares: d.Shares, apps: d.Apps, netconf: d.Netconf, access: d.Access, backup: d.Backup, vms: d.VMs, scripts: d.Scripts, replica: d.Replica, drives: d.Drives, netShares: d.NetShares, remember: d.Remember,
		auth: d.Auth, limiter: auth.NewLimiter(), ssh: d.SSH, onAdminPassword: d.OnAdminPassword, cfgWarnings: d.ConfigWarnings, liveWarnings: d.LiveWarnings, tls: d.TLS, domain: d.Domain, ups: d.UPS, powerSchedule: d.Power, sysconf: d.System, notify: d.Notify, network: d.Network, update: d.Update, reboot: d.Reboot, shutdown: d.Shutdown,
	}
	s.logins, s.logs = d.Logins, d.Logs
	if s.logins == nil {
		s.logins = auth.NewLogins("")
	}
	if s.plans == nil {
		s.plans = plan.NewStore()
	}
	if s.scrub.Percent == 0 {
		s.scrub = storage.ScrubOptions{Percent: 8, OlderThanDays: 10}
	}
	s.mux.HandleFunc("GET /api/v1/health", s.health)
	s.mux.HandleFunc("GET /api/v1/system", s.system)
	s.mux.HandleFunc("GET /api/v1/disks", s.disks)
	s.mux.HandleFunc("GET /api/v1/array", s.array)
	s.routeShares()
	s.routeAuth()
	s.routeSSH()
	s.routeTLS()
	s.routeDomain()
	s.routeUPS()
	s.routePowerSchedule()
	s.routeSysconf()
	s.routeNotify()
	s.routeUpdate()
	s.routeApps()
	s.routeStorageSettings()
	s.routeNetconf()
	s.routeSecurity()
	s.routeBackup()
	s.routeLogs()
	s.routeVMs()
	s.routeScripts()
	s.routeReplica()
	s.routeDrives()
	s.routeNetImport()
	s.mux.HandleFunc("GET /api/v1/network", func(w http.ResponseWriter, r *http.Request) {
		if s.network != nil {
			list(s.network.Interfaces)(w, r)
			return
		}
		list(s.inv.Interfaces)(w, r)
	})
	s.mux.HandleFunc("POST /api/v1/storage/refresh", s.refreshStorage)
	s.mux.HandleFunc("POST /api/v1/storage/sync", s.startSync)
	s.mux.HandleFunc("POST /api/v1/storage/scrub", s.startScrub)
	s.mux.HandleFunc("POST /api/v1/storage/plans", s.createPlan)
	s.mux.HandleFunc("GET /api/v1/storage/plans/{id}", s.getPlan)
	s.mux.HandleFunc("POST /api/v1/storage/plans/{id}/apply", s.applyPlan)
	s.mux.HandleFunc("GET /api/v1/storage/import-sources", s.importSources)
	s.mux.HandleFunc("POST /api/v1/storage/shr-try", s.tryShr)
	s.mux.HandleFunc("GET /api/v1/jobs", s.listJobs)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.getJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.cancelJob)
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "unknown API endpoint")
	})
	s.mux.HandleFunc("/", s.web)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if !s.guard(w, r) {
		return
	}
	s.mux.ServeHTTP(w, r)
	if s.access != nil && isWrite(r) {
		s.access.Kick() // a service may have been switched on or off
	}
	slog.Debug("request", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start))
}

func (s *Server) warnings() []string {
	w := append([]string{}, s.cfgWarnings...)
	if s.liveWarnings != nil {
		w = append(w, s.liveWarnings()...)
	}
	return w
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version.Version,
		"started": s.started.Unix()}) // the web UI sees a restart by it
}

// SystemInfo is returned by GET /api/v1/system.
type SystemInfo struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Commit       string `json:"commit"`
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	DaemonUptime int64  `json:"daemonUptimeSeconds"`
	ConfigSource string `json:"configSource"` // file | backup | builtin | defaults
	// ConfigWarnings: config problems that did not stop the daemon.
	ConfigWarnings []string `json:"configWarnings"`
	Writable       bool     `json:"writable"` // whether this client may change anything
	Backend        string   `json:"backend"`
	sysinfo.Snapshot
}

func (s *Server) system(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	var snap sysinfo.Snapshot
	if s.sys != nil {
		snap = s.sys.Get()
	}
	writeJSON(w, http.StatusOK, SystemInfo{
		Name:           version.Name,
		Version:        version.Version,
		Commit:         version.Commit,
		Hostname:       host,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		DaemonUptime:   int64(time.Since(s.started).Seconds()),
		ConfigSource:   string(s.cfgSrc),
		ConfigWarnings: s.warnings(),
		Writable:       s.trusted(r) || s.loggedIn(r),
		Backend:        s.store.Name(),
		Snapshot:       snap,
	})
}

func (s *Server) disks(w http.ResponseWriter, r *http.Request) {
	d, err := s.store.Disks(r.Context())
	if err != nil {
		slog.Error("list disks", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list disks")
		return
	}
	d = slices.Clone(d) // the backend may keep its slice
	for i := range d {
		d[i].Contents = storage.Contents(d[i])
	}
	writeJSON(w, http.StatusOK, d)
}

// importSources lists foreign RAID disk sets (Synology) that the copy-in
// operation can read. Reading md superblocks does not change the disks.
func (s *Server) importSources(w http.ResponseWriter, r *http.Request) {
	out := struct {
		RAID []storage.RAIDSource `json:"raid"`
	}{RAID: []storage.RAIDSource{}}
	if l, ok := s.store.(storage.ImportSourceLister); ok {
		src, err := l.RAIDSources(r.Context())
		if err != nil {
			slog.Error("import sources", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to look for RAID disks")
			return
		}
		out.RAID = append(out.RAID, src...)
	}
	writeJSON(w, http.StatusOK, out)
}

// tryShr checks whether a Synology disk can be used as it is. The disk is
// not changed (internal/shr).
func (s *Server) tryShr(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if s.jobs == nil {
		writeError(w, http.StatusNotImplemented, "jobs are not available")
		return
	}
	disks, err := s.store.Disks(r.Context())
	if err != nil {
		slog.Error("list disks", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list disks")
		return
	}
	i := slices.IndexFunc(disks, func(d storage.Disk) bool { return d.ID == body.ID })
	if i < 0 {
		writeError(w, http.StatusNotFound, "no such disk")
		return
	}
	d := disks[i]
	if _, err := shr.DataPartition(d); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.runJob(w, "shr-try", func(ctx context.Context, report func(storage.Progress)) error {
		_, err := shr.Try(ctx, sysexec.Run, d, report)
		return err
	})
}

func (s *Server) array(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.Array(r.Context())
	if err != nil {
		slog.Error("array status", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to read array status")
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func isWrite(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead
}

func (s *Server) maintainer(w http.ResponseWriter) (storage.Maintainer, bool) {
	m, ok := s.store.(storage.Maintainer)
	if !ok || s.jobs == nil {
		writeError(w, http.StatusNotImplemented, "this storage backend has no parity maintenance")
		return nil, false
	}
	return m, true
}

// runJob wraps a maintenance call as a job: progress goes to the job,
// status lines to its log.
func (s *Server) runJob(w http.ResponseWriter, kind string, op func(ctx context.Context, report func(storage.Progress)) error) {
	j, err := s.jobs.Start(kind, "manual", func(ctx context.Context, report func(storage.Progress), log func(string)) error {
		return op(ctx, func(p storage.Progress) {
			if p.LogLine != "" {
				log(p.LogLine)
			}
			report(p)
		})
	})
	if errors.Is(err, jobs.ErrBusy) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, j)
}

func (s *Server) startSync(w http.ResponseWriter, r *http.Request) {
	m, ok := s.maintainer(w)
	if !ok {
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if body.Force {
		// Forcing past the guard needs a preview and an explicit confirmation.
		writeError(w, http.StatusBadRequest, `a forced sync must go through a plan: POST /api/v1/storage/plans {"op":"force-sync"}`)
		return
	}
	s.runJob(w, "sync", func(ctx context.Context, report func(storage.Progress)) error {
		return m.Sync(ctx, storage.SyncOptions{}, report)
	})
}

func (s *Server) startScrub(w http.ResponseWriter, r *http.Request) {
	m, ok := s.maintainer(w)
	if !ok {
		return
	}
	opts := s.scrub
	if st, ok := s.store.(storage.SettingsStore); ok { // the settings page changes these live
		set := st.Settings()
		opts = storage.ScrubOptions{Percent: set.ScrubPercent, OlderThanDays: set.ScrubOlderThanDays}
	}
	if r.ContentLength != 0 {
		var body struct {
			Percent       *int `json:"percent"`
			OlderThanDays *int `json:"olderThanDays"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if body.Percent != nil {
			opts.Percent = *body.Percent
		}
		if body.OlderThanDays != nil {
			opts.OlderThanDays = *body.OlderThanDays
		}
	}
	if opts.Percent < 1 || opts.Percent > 100 || opts.OlderThanDays < 0 {
		writeError(w, http.StatusBadRequest, "percent must be 1–100 and olderThanDays ≥ 0")
		return
	}
	s.runJob(w, "scrub", func(ctx context.Context, report func(storage.Progress)) error {
		return m.Scrub(ctx, opts, report)
	})
}

func (s *Server) planner(w http.ResponseWriter) (storage.Planner, bool) {
	p, ok := s.store.(storage.Planner)
	if !ok || s.jobs == nil {
		writeError(w, http.StatusNotImplemented, "this storage backend has no planned operations")
		return nil, false
	}
	return p, true
}

// createPlan previews an operation. Nothing changes.
func (s *Server) createPlan(w http.ResponseWriter, r *http.Request) {
	pl, ok := s.planner(w)
	if !ok {
		return
	}
	var body struct {
		Op     string          `json:"op"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil || body.Op == "" {
		writeError(w, http.StatusBadRequest, `body must be {"op": "...", "params": {...}}`)
		return
	}
	if j, running := s.jobs.Current(); running {
		writeError(w, http.StatusConflict, fmt.Sprintf("%s 작업이 실행 중입니다 — 끝난 뒤 다시 시도하세요", j.Kind))
		return
	}
	p, err := pl.PlanOp(r.Context(), body.Op, body.Params)
	var refused *storage.RefusedError
	switch {
	case errors.Is(err, storage.ErrUnknownOp):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.As(err, &refused):
		writeError(w, http.StatusConflict, refused.Reason)
		return
	case err != nil:
		slog.Error("plan", "op", body.Op, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	p.Params = body.Params
	// Every operation that erases disks shows what is on them.
	if len(p.Destroys) > 0 {
		disks, err := s.store.Disks(r.Context())
		if err != nil {
			slog.Error("plan: list disks", "op", body.Op, "err", err)
			writeError(w, http.StatusInternalServerError, "failed to list disks")
			return
		}
		for i := range p.Destroys {
			for _, d := range disks {
				if d.ID == p.Destroys[i].ID {
					p.Destroys[i].Contents = storage.Contents(d)
				}
			}
		}
	}
	writeJSON(w, http.StatusCreated, s.plans.Put(p))
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) {
	p, err := s.plans.Get(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// applyPlan runs a previewed plan after checking expiry, the erase
// acknowledgement and that the disks have not changed since the preview.
func (s *Server) applyPlan(w http.ResponseWriter, r *http.Request) {
	pl, ok := s.planner(w)
	if !ok {
		return
	}
	var body struct {
		Acknowledged bool `json:"acknowledged"` // required when the plan erases disks
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	id := r.PathValue("id")
	p, err := s.plans.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err := plan.CheckAck(p, body.Acknowledged); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	fp, err := pl.Fingerprint(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if fp != p.Fingerprint {
		_, _ = s.plans.Take(id, true) // a stale plan is never valid again
		writeError(w, http.StatusConflict, storage.ErrStale.Error()+" — 미리보기를 다시 만드세요")
		return
	}
	if _, running := s.jobs.Current(); running {
		writeError(w, http.StatusConflict, "다른 작업이 실행 중입니다")
		return
	}
	p, err = s.plans.Take(id, body.Acknowledged)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.runJob(w, p.Op, func(ctx context.Context, report func(storage.Progress)) error {
		return pl.ApplyOp(ctx, p, report)
	})
}

func (s *Server) listJobs(w http.ResponseWriter, _ *http.Request) {
	if s.jobs == nil {
		writeJSON(w, http.StatusOK, []jobs.Job{})
		return
	}
	writeJSON(w, http.StatusOK, s.jobs.List())
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	if s.jobs == nil {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	j, err := s.jobs.Get(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	if s.jobs == nil {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	switch err := s.jobs.Cancel(r.PathValue("id")); {
	case errors.Is(err, jobs.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such job")
	case errors.Is(err, jobs.ErrNotRunning):
		writeError(w, http.StatusConflict, "job is not running")
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// Refresher is implemented by backends whose status is expensive to read
// (it may wake spun-down disks), so it is only refreshed on request.
type Refresher interface {
	Refresh(ctx context.Context) error
}

func (s *Server) refreshStorage(w http.ResponseWriter, r *http.Request) {
	rf, ok := s.store.(Refresher)
	if !ok {
		writeError(w, http.StatusNotImplemented, "this storage backend has nothing to refresh")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if err := rf.Refresh(ctx); err != nil {
		slog.Error("storage refresh", "err", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// list adapts a context-taking lister into a JSON handler.
func list[T any](fn func(context.Context) ([]T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items, err := fn(r.Context())
		if err != nil {
			slog.Error("list", "path", r.URL.Path, "err", err)
			writeError(w, http.StatusInternalServerError, "failed to list items")
			return
		}
		writeJSON(w, http.StatusOK, items)
	}
}

// web serves the static SPA. Unknown paths fall back to 200.html (the
// adapter-static fallback) so client-side routes like /storage survive reload.
func (s *Server) web(w http.ResponseWriter, r *http.Request) {
	if s.webDir == "" {
		http.NotFound(w, r)
		return
	}
	root := os.DirFS(s.webDir)
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if st, err := fs.Stat(root, name); err != nil || st.IsDir() {
		name = "200.html"
	}
	if _, err := fs.Stat(root, name); err != nil {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.webDir, filepath.FromSlash(name)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("encode response", "err", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	if strings.Contains(msg, "no space left on device") {
		where := "디스크"
		if strings.Contains(msg, "/boot/") {
			where = "부팅 USB"
		}
		msg = where + "에 남은 공간이 없어 저장하지 못했습니다. 전에 저장된 내용은 그대로입니다 (" + msg + ")"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// Package update installs new OS images into the spare A/B slot of the boot
// USB — docs/ko/design-os-image.md §6.
//
// A release is a signed index (index.json + index.json.sig, ed25519) that
// lists the slot files with their SHA-256. Staging writes them into the slot
// that is not running and adds a boot entry with three tries
// (openraid-b+3.conf) and a higher "version": systemd-boot boots the newest
// version first and, after three failed boots, falls back to the other slot.
// Once openraidd is healthy on the new slot it confirms ("blesses") the
// entry by dropping the try counter.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openraid/openraid/internal/storage"
)

// slotFiles are copied into a slot, in this order.
var slotFiles = []string{"vmlinuz", "initrd.img", "rootfs.squashfs"}

// Release is one entry of the signed index.
type Release struct {
	Version  string          `json:"version"`
	Serial   int64           `json:"serial"` // increases with every build; decides "newer"
	Date     time.Time       `json:"date"`
	Notes    string          `json:"notes"`
	Security bool            `json:"security"`
	Files    map[string]File `json:"files"` // vmlinuz, initrd.img, rootfs.squashfs
}

// File is one slot file.
type File struct {
	URL    string `json:"url"` // relative to the index, or absolute
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Index is the signed list of releases.
type Index struct {
	Releases []Release `json:"releases"`
}

// SlotInfo describes one slot.
type SlotInfo struct {
	Slot    string `json:"slot"` // a | b
	Version string `json:"version"`
	Serial  int64  `json:"serial"`
	// State: good (confirmed), trying (N boots left), bad (did not come up
	// in bootTries boots: systemd-boot fell back), rolledback (set aside by a
	// rollback, not broken), none (no boot entry)
	State     string `json:"state"`
	TriesLeft int    `json:"triesLeft"`
}

// Status is what the update card shows.
type Status struct {
	Running   SlotInfo   `json:"running"`
	Other     *SlotInfo  `json:"other"` // nil when the spare slot is empty
	Source    string     `json:"source"`
	Disabled  string     `json:"disabled"` // why updates cannot run ("" = they can)
	CheckedAt *time.Time `json:"checkedAt"`
	CheckErr  string     `json:"checkError"`
	Available *Release   `json:"available"` // newer than running
	Staged    bool       `json:"staged"`    // the spare slot holds Available and will boot next
	// Space on the boot USB: an update needs room for one image besides
	// the running one (the spare slot is replaced). SpaceWarning says when
	// the next one may not fit.
	BootFree     int64  `json:"bootFree"`
	BootTotal    int64  `json:"bootTotal"`
	SpaceWarning string `json:"spaceWarning,omitempty"`
}

// Manager runs checks, staging, confirmation and rollback.
type Manager struct {
	BootDir string // /boot (the USB)
	KeysDir string // /usr/share/openraid/update-keys
	Release string // /usr/lib/openraid/release.json (this image)
	Cmdline string // /proc/cmdline
	Source  string // index URL (http, https or file)
	HTTP    *http.Client
	Now     func() time.Time
	// Space reports free and total bytes of the boot USB (statfs).
	Space func(dir string) (free, total int64, err error)

	mu        sync.Mutex
	checkedAt *time.Time
	checkErr  string
	available *Release
}

// New returns a manager with the system paths.
func New(source string) *Manager {
	return &Manager{BootDir: "/boot", KeysDir: "/usr/share/openraid/update-keys",
		Release: "/usr/lib/openraid/release.json", Cmdline: "/proc/cmdline",
		Source: source, HTTP: &http.Client{Timeout: 10 * time.Minute}, Now: time.Now, Space: statfs}
}

var entryRE = regexp.MustCompile(`^(openraid|freeraid)-([ab])(?:\+(\d+)(?:-(\d+))?)?\.conf$`)

// prefix is the boot entries' name and sort key: "openraid", or "freeraid"
// on a stick made before the rename. A stick keeps its own: systemd-boot
// sorts by sort-key first, so mixed names would boot the wrong slot, and an
// older version in the other slot only knows its own entries.
func (m *Manager) prefix() string {
	for _, e := range m.entries() {
		if e.prefix == "freeraid" {
			return e.prefix
		}
	}
	return "openraid"
}

// bootTries is how often a new slot may fail to boot before systemd-boot
// falls back to the other one.
const bootTries = 3

func (m *Manager) entriesDir() string { return filepath.Join(m.BootDir, "loader", "entries") }
func (m *Manager) slotDir(s string) string {
	return filepath.Join(m.BootDir, "images", s)
}

// runningSlot reads live-media-path=/images/<slot> from the kernel command line.
func (m *Manager) runningSlot() (string, error) {
	b, err := os.ReadFile(m.Cmdline)
	if err != nil {
		return "", err
	}
	for _, f := range strings.Fields(string(b)) {
		if v, ok := strings.CutPrefix(f, "live-media-path=/images/"); ok && (v == "a" || v == "b") {
			return v, nil
		}
	}
	return "", errors.New("not booted from an A/B slot (no live-media-path=/images/a|b)")
}

func other(s string) string {
	if s == "a" {
		return "b"
	}
	return "a"
}

type entry struct {
	file        string
	prefix      string
	slot        string
	tries, done int
	counted     bool
}

func (m *Manager) entries() []entry {
	files, _ := os.ReadDir(m.entriesDir())
	var out []entry
	for _, f := range files {
		g := entryRE.FindStringSubmatch(f.Name())
		if g == nil {
			continue
		}
		e := entry{file: f.Name(), prefix: g[1], slot: g[2], counted: g[3] != ""}
		e.tries, _ = strconv.Atoi(g[3])
		e.done, _ = strconv.Atoi(g[4])
		out = append(out, e)
	}
	return out
}

func (m *Manager) slotInfo(s string) *SlotInfo {
	v, err := os.ReadFile(filepath.Join(m.slotDir(s), "VERSION"))
	if err != nil {
		return nil
	}
	si := &SlotInfo{Slot: s, Version: strings.TrimSpace(string(v)), State: "none"}
	if b, err := os.ReadFile(filepath.Join(m.slotDir(s), "SERIAL")); err == nil {
		si.Serial, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	for _, e := range m.entries() {
		if e.slot != s {
			continue
		}
		switch {
		case !e.counted:
			si.State = "good"
		case e.tries > 0:
			si.State, si.TriesLeft = "trying", e.tries
		case e.done < bootTries:
			// Rollback writes +0-1; systemd-boot only reaches +0-<bootTries>
			// after every try failed.
			si.State = "rolledback"
		default:
			si.State = "bad"
		}
	}
	return si
}

func (m *Manager) keys() ([]ed25519.PublicKey, string) {
	keys, err := LoadKeys(m.KeysDir)
	switch {
	case err != nil:
		return nil, err.Error()
	case len(keys) == 0:
		return nil, "이 이미지에는 업데이트 서명 키가 없습니다 (배포용 키는 공개 릴리스 때 정함)"
	}
	return keys, ""
}

// Status reports the slots and the last check.
func (m *Manager) Status() Status {
	st := Status{Source: m.Source}
	run, err := m.runningSlot()
	if err != nil {
		st.Disabled = err.Error()
	} else {
		if si := m.slotInfo(run); si != nil {
			st.Running = *si
		}
		st.Other = m.slotInfo(other(run))
	}
	if st.Disabled == "" {
		if _, why := m.keys(); why != "" {
			st.Disabled = why
		} else if m.Source == "" {
			st.Disabled = "업데이트 주소가 설정되지 않았습니다"
		}
	}
	m.mu.Lock()
	st.CheckedAt, st.CheckErr, st.Available = m.checkedAt, m.checkErr, m.available
	m.mu.Unlock()
	if st.Available != nil && st.Other != nil && st.Other.Serial == st.Available.Serial && st.Other.State == "trying" {
		st.Staged = true
	}
	if free, total, err := m.Space(m.BootDir); err == nil && st.Disabled == "" {
		st.BootFree, st.BootTotal = free, total
		run, _ := m.runningSlot()
		// The next image is about as big as this one, with some growth.
		need := dirSize(m.slotDir(run)) * 11 / 10
		if st.Available != nil {
			need = st.Available.size()
		}
		room := free + dirSize(m.slotDir(other(run)))
		// Staged: the update already has its place.
		if need += 1 << 20; room < need && !st.Staged {
			st.SpaceWarning = fmt.Sprintf("부팅 USB 에 업데이트를 넣을 자리가 모자랄 수 있습니다: 필요 %s, 쓸 수 있는 공간 %s (예비 슬롯 포함). 부팅 파티션이 더 큰 USB 로 바꾸세요", mib(need), mib(room))
		}
	}
	return st
}

// size is the release's slot files' total size.
func (r Release) size() int64 {
	var n int64
	for _, f := range r.Files {
		n += f.Size
	}
	return n
}

func mib(n int64) string { return fmt.Sprintf("%d MB", n>>20) }

// dirSize adds up the regular files directly in dir.
func dirSize(dir string) int64 {
	es, _ := os.ReadDir(dir)
	var n int64
	for _, e := range es {
		if i, err := e.Info(); err == nil && i.Mode().IsRegular() {
			n += i.Size()
		}
	}
	return n
}

func statfs(dir string) (free, total int64, err error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, 0, err
	}
	return int64(s.Bavail) * s.Bsize, int64(s.Blocks) * s.Bsize, nil
}

// open reads a URL relative to the index (http, https, file).
func (m *Manager) open(ctx context.Context, ref string) (io.ReadCloser, error) {
	base, err := url.Parse(m.Source)
	if err != nil {
		return nil, err
	}
	u, err := base.Parse(ref)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "file":
		return os.Open(u.Path)
	case "http", "https":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := m.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("%s: HTTP %d", u.Redacted(), resp.StatusCode)
		}
		return resp.Body, nil
	}
	return nil, fmt.Errorf("unsupported update source %q", u.Scheme)
}

func (m *Manager) readAll(ctx context.Context, ref string, limit int64) ([]byte, error) {
	r, err := m.open(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, limit))
}

// Check fetches and verifies the index and remembers the newest release
// that is newer than the running image.
func (m *Manager) Check(ctx context.Context) (*Release, error) {
	rel, err := m.check(ctx)
	now := m.Now()
	m.mu.Lock()
	m.checkedAt, m.available, m.checkErr = &now, rel, ""
	if err != nil {
		m.checkErr = err.Error()
	}
	m.mu.Unlock()
	return rel, err
}

func (m *Manager) check(ctx context.Context) (*Release, error) {
	keys, why := m.keys()
	if why != "" {
		return nil, errors.New(why)
	}
	if m.Source == "" {
		return nil, errors.New("업데이트 주소가 설정되지 않았습니다")
	}
	idx, err := m.readAll(ctx, path.Base(m.indexPath()), 1<<20)
	if err != nil {
		return nil, fmt.Errorf("업데이트 목록을 받지 못했습니다: %w", err)
	}
	sig, err := m.readAll(ctx, path.Base(m.indexPath())+".sig", 4096)
	if err != nil {
		return nil, fmt.Errorf("업데이트 서명을 받지 못했습니다: %w", err)
	}
	if !Verify(keys, idx, string(sig)) {
		return nil, errors.New("업데이트 목록의 서명이 맞지 않습니다 — 받지 않습니다")
	}
	var ix Index
	if err := json.Unmarshal(idx, &ix); err != nil {
		return nil, fmt.Errorf("업데이트 목록을 읽을 수 없습니다: %w", err)
	}
	cur := m.currentSerial()
	var best *Release
	for i := range ix.Releases {
		r := &ix.Releases[i]
		if r.Serial > cur && (best == nil || r.Serial > best.Serial) {
			best = r
		}
	}
	return best, nil
}

func (m *Manager) indexPath() string {
	u, err := url.Parse(m.Source)
	if err != nil {
		return m.Source
	}
	return u.Path
}

func (m *Manager) currentSerial() int64 {
	var r struct {
		Serial int64 `json:"serial"`
	}
	b, _ := os.ReadFile(m.Release)
	_ = json.Unmarshal(b, &r)
	return r.Serial
}

// Stage writes the release into the spare slot and makes it the next boot.
// The slot is not bootable while it is written: its entry is removed first
// and only written back after every file is verified.
func (m *Manager) Stage(ctx context.Context, rel Release, report func(storage.Progress)) error {
	// Stage runs as the "update" job; the job manager already refuses to
	// start it while another job runs (checking here saw the update job
	// itself — seen in the VM).
	run, err := m.runningSlot()
	if err != nil {
		return err
	}
	target := other(run)
	for _, n := range slotFiles {
		if f, ok := rel.Files[n]; !ok || len(f.SHA256) != 64 {
			return fmt.Errorf("release %s has no valid %s entry", rel.Version, n)
		}
	}
	// Refused before anything changes when the image cannot fit even in
	// place of the spare slot's.
	need := rel.size() + 1<<20
	if free, _, err := m.Space(m.BootDir); err == nil && free+dirSize(m.slotDir(target))+dirSize(m.slotDir(target)+".new") < need {
		return fmt.Errorf("부팅 USB 공간이 모자랍니다: 필요 %s, 쓸 수 있는 공간 %s (예비 슬롯 포함). 부팅 파티션이 더 큰 USB 로 바꾸세요", mib(need), mib(free+dirSize(m.slotDir(target))))
	}
	// 1. The spare slot stops being bootable.
	for _, e := range m.entries() {
		if e.slot == target {
			if err := os.Remove(filepath.Join(m.entriesDir(), e.file)); err != nil {
				return err
			}
		}
	}
	syncFS(m.BootDir)

	// 2. Room for the new image: the boot partition holds two images, so
	// the spare slot's old one (no longer bootable) goes first when both
	// would not fit. Refused before anything is downloaded.
	tmp := m.slotDir(target) + ".new"
	_ = os.RemoveAll(tmp)
	if free, _, err := m.Space(m.BootDir); err == nil && free < need {
		if err := os.RemoveAll(m.slotDir(target)); err != nil {
			return err
		}
		syncFS(m.BootDir)
	}

	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	var total, done int64
	for _, n := range slotFiles {
		total += rel.Files[n].Size
	}
	start := m.Now()
	for _, n := range slotFiles {
		f := rel.Files[n]
		if err := m.fetch(ctx, f, filepath.Join(tmp, n), func(k int64) {
			done += k
			p := storage.Progress{BytesDone: uint64(done), Message: fmt.Sprintf("%s 받는 중", n)}
			if total > 0 {
				p.Percent = float64(done) * 100 / float64(total)
			}
			if el := m.Now().Sub(start).Seconds(); el > 0 {
				p.BytesPerS = uint64(float64(done) / el)
			}
			report(p)
		}); err != nil {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	for name, v := range map[string]string{"VERSION": rel.Version, "SERIAL": strconv.FormatInt(rel.Serial, 10)} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(v+"\n"), 0o644); err != nil {
			return err
		}
	}
	syncFS(m.BootDir)

	// 3. Swap the directory in, then add the boot entry with three tries.
	if err := os.RemoveAll(m.slotDir(target)); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.slotDir(target)); err != nil {
		return err
	}
	syncFS(m.BootDir)
	opts, err := m.optionsFor(run, target)
	if err != nil {
		return err
	}
	px := m.prefix()
	ent := fmt.Sprintf("title    OpenRAID %s (%s)\nsort-key %s\nversion  %d\nlinux    /images/%s/vmlinuz\ninitrd   /images/%s/initrd.img\noptions  %s\n",
		rel.Version, strings.ToUpper(target), px, rel.Serial, target, target, opts)
	if err := writeSynced(filepath.Join(m.entriesDir(), fmt.Sprintf("%s-%s+%d.conf", px, target, bootTries)), []byte(ent)); err != nil {
		return err
	}
	syncFS(m.BootDir)
	report(storage.Progress{Percent: 100, Message: "업데이트 준비 완료 — 재부팅하면 적용됩니다", LogLine: "staged " + rel.Version + " in slot " + target})
	return nil
}

// optionsFor copies the running entry's kernel options, pointing them at
// the target slot (custom options such as isolcpus carry over).
func (m *Manager) optionsFor(run, target string) (string, error) {
	for _, e := range m.entries() {
		if e.slot != run {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.entriesDir(), e.file))
		if err != nil {
			return "", err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "options"); ok {
				v = strings.ReplaceAll(strings.TrimSpace(v), "live-media-path=/images/"+run, "live-media-path=/images/"+target)
				// A bare "toram" copies the whole USB to RAM, both slots
				// included; only the root filesystem is needed.
				f := strings.Fields(v)
				for i := range f {
					if f[i] == "toram" {
						f[i] = "toram=rootfs.squashfs"
					}
				}
				return strings.Join(f, " "), nil
			}
		}
	}
	return "", errors.New("running boot entry not found")
}

func (m *Manager) fetch(ctx context.Context, f File, dst string, progress func(int64)) error {
	r, err := m.open(ctx, f.URL)
	if err != nil {
		return err
	}
	defer r.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	buf := make([]byte, 4<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			out.Close()
			return err
		}
		k, rerr := r.Read(buf)
		if k > 0 {
			if _, err := out.Write(buf[:k]); err != nil {
				out.Close()
				return err
			}
			h.Write(buf[:k])
			n += int64(k)
			progress(int64(k))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if f.Size > 0 && n != f.Size {
		return fmt.Errorf("size %d, expected %d", n, f.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(f.SHA256) {
		return errors.New("SHA-256 mismatch — download damaged or tampered with")
	}
	return nil
}

// Bless confirms the running slot after a healthy start: its entry loses
// the try counter, so systemd-boot keeps booting it.
func (m *Manager) Bless() (bool, error) {
	run, err := m.runningSlot()
	if err != nil {
		return false, err
	}
	for _, e := range m.entries() {
		if e.slot == run && e.counted {
			if err := os.Rename(filepath.Join(m.entriesDir(), e.file), filepath.Join(m.entriesDir(), e.prefix+"-"+run+".conf")); err != nil {
				return false, err
			}
			syncFS(m.BootDir)
			return true, nil
		}
	}
	return false, nil
}

// Rollback makes the other slot boot next: the running entry is marked bad
// (sorted last by systemd-boot) and the other one confirmed.
func (m *Manager) Rollback() error {
	run, err := m.runningSlot()
	if err != nil {
		return err
	}
	o := other(run)
	if m.slotInfo(o) == nil {
		return errors.New("되돌릴 이전 버전이 없습니다")
	}
	es := m.entries()
	if !slices.ContainsFunc(es, func(e entry) bool { return e.slot == o }) {
		return errors.New("이전 버전의 부팅 항목이 없습니다")
	}
	for _, e := range es {
		var name string
		switch e.slot {
		case run:
			name = e.prefix + "-" + run + "+0-1.conf"
		case o:
			name = e.prefix + "-" + o + ".conf"
		}
		if name != e.file {
			if err := os.Rename(filepath.Join(m.entriesDir(), e.file), filepath.Join(m.entriesDir(), name)); err != nil {
				return err
			}
		}
	}
	syncFS(m.BootDir)
	return nil
}

// Unstage removes a staged (not yet booted) release's boot entry.
func (m *Manager) Unstage() error {
	run, err := m.runningSlot()
	if err != nil {
		return err
	}
	for _, e := range m.entries() {
		if e.slot == other(run) && e.counted && e.done == 0 {
			if err := os.Remove(filepath.Join(m.entriesDir(), e.file)); err != nil {
				return err
			}
		}
	}
	syncFS(m.BootDir)
	return nil
}

func writeSynced(p string, data []byte) error {
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

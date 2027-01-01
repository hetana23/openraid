// Package vms runs virtual machines with QEMU/KVM — docs/ko/design-vms.md.
//
// There is no libvirt: every VM is one transient systemd unit, controlled
// through its QMP socket. The units do not depend on openraidd, so VMs keep
// running while it restarts. Definitions are small YAML files on the boot
// USB; disks, UEFI variables and TPM state live on the SSD cache (or
// disk1/system, outside parity) — never on the mergerfs pool.
package vms

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/sysexec"
)

// VM is a definition (/boot/config/vms/<name>.yaml).
type VM struct {
	Name     string `yaml:"name" json:"name"`
	OS       string `yaml:"os" json:"os"` // linux | windows
	CPUs     int    `yaml:"cpus" json:"cpus"`
	MemoryMB int    `yaml:"memory_mb" json:"memoryMB"`
	DiskGB   int    `yaml:"disk_gb" json:"diskGB"`
	ISO      string `yaml:"iso,omitempty" json:"iso"` // file name in the isos folder
	// Autostart with the array.
	Autostart bool   `yaml:"autostart,omitempty" json:"autostart"`
	MAC       string `yaml:"mac" json:"mac"`
	// Virtio disk and network. Windows has no drivers for them, so it gets
	// them only when a virtio-win ISO was there at creation.
	Virtio bool `yaml:"virtio" json:"virtio"`
	// Performance: own CPU cores and locked memory.
	Performance bool `yaml:"performance,omitempty" json:"performance"`
	// Network is a LAN bridge (netconf): the VM gets its address from the
	// router. Empty: the VMs' own network behind the NAS.
	Network string `yaml:"network,omitempty" json:"network"`
	// Real devices given to the VM (devices.go).
	PCI []string `yaml:"pci,omitempty" json:"pci"` // 0000:01:00.0
	USB []string `yaml:"usb,omitempty" json:"usb"` // 046d:c52b

	// Details (hw.go). Empty means the default for the OS, as before they
	// existed, so older definitions run unchanged.
	Description string `yaml:"description,omitempty" json:"description"`
	Template    string `yaml:"template,omitempty" json:"template"` // windows11, ubuntu, … (the form's starting point)
	CPUMode     string `yaml:"cpu_mode,omitempty" json:"cpuMode"`  // host | emulated
	// Pin: host CPU threads chosen by hand, one per vCPU.
	Pin           []int  `yaml:"pin,omitempty" json:"pin"`
	Machine       string `yaml:"machine,omitempty" json:"machine"`              // q35 | i440fx
	Firmware      string `yaml:"firmware,omitempty" json:"firmware"`            // uefi | bios
	SecureBoot    *bool  `yaml:"secure_boot,omitempty" json:"secureBoot"`       // UEFI only
	TPM           *bool  `yaml:"tpm,omitempty" json:"tpm"`                      // UEFI only
	HyperV        *bool  `yaml:"hyperv,omitempty" json:"hyperv"`                // Windows hints
	USBController string `yaml:"usb_controller,omitempty" json:"usbController"` // xhci | ehci | nec
	Video         string `yaml:"video,omitempty" json:"video"`                  // virtio | vga | vmware | cirrus | none
	Sound         string `yaml:"sound,omitempty" json:"sound"`                  // ich9 | ac97 | none
	DiskBus       string `yaml:"disk_bus,omitempty" json:"diskBus"`             // virtio | scsi | sata | usb
	DiskFormat    string `yaml:"disk_format,omitempty" json:"diskFormat"`       // raw | qcow2 (at creation)
	Disks         []Disk `yaml:"disks,omitempty" json:"disks"`                  // more disks
	ISOBus        string `yaml:"iso_bus,omitempty" json:"isoBus"`               // sata | usb
	// DriverISO: a second CD (virtio-win). Empty: the newest virtio-win
	// for Windows; "none": no second CD.
	DriverISO string `yaml:"driver_iso,omitempty" json:"driverISO"`
	// InjectDrivers: Windows Setup finds the VirtIO drivers by itself
	// (inject.go). On for new Windows VMs; empty: off, as before it existed.
	InjectDrivers *bool  `yaml:"inject_drivers,omitempty" json:"injectDrivers"`
	BootFrom      string `yaml:"boot_from,omitempty" json:"bootFrom"` // disk | cd
	NetModel      string `yaml:"net_model,omitempty" json:"netModel"` // virtio | virtio-net | e1000e | e1000 | rtl8139 | vmxnet3
	NICs          []NIC  `yaml:"nics,omitempty" json:"nics"`          // more network cards
	// Shares: NAS shares the VM sees as folders (virtiofs, tag = share name).
	Shares []string `yaml:"shares,omitempty" json:"shares"`
}

// Status is a VM as the API lists it.
type Status struct {
	VM
	State    string `json:"state"` // running | paused | stopped | stopping
	VCPUs    int    `json:"vcpus"` // dashboard shape
	MemBytes uint64 `json:"memBytes"`
	Error    string `json:"error,omitempty"`
}

// Paths on the storage that is up now.
type Paths struct {
	Domains string // <vm>/disk.raw, vars.fd, tpm/
	ISOs    string
}

// RefusedError is a request that cannot be done as asked.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(f string, a ...any) error { return &RefusedError{Reason: fmt.Sprintf(f, a...)} }

// ErrNotFound: no such VM.
var ErrNotFound = errors.New("no such VM")

var (
	lanRE  = regexp.MustCompile(`^lan[0-9a-f]{6}$`)
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	isoRE  = regexp.MustCompile(`^[^/\\,\x00-\x1f]{1,120}\.iso$`) // a comma would split QEMU options
)

// Manager manages the VMs.
type Manager struct {
	Dir      string // /boot/config/vms
	RunDir   string // /run/openraid/vms: sockets
	Writable bool
	Locate   func() (Paths, error) // error: the storage is not up
	Run      sysexec.Runner
	// QMP runs one command: its name, or a whole JSON message.
	QMP    func(ctx context.Context, socket, command string) (map[string]any, error)
	Chown  func(path string) error // nobody:users, who QEMU runs as
	HasKVM func() bool
	Free   func() uint64 // available memory in bytes
	CPUs   int           // logical CPUs of the machine
	Sys    string        // /sys
	Dev    string        // /dev
	UdevDB string        // /run/udev/data
	// UdevRules is for rules that last until the next boot.
	UdevRules string
	// DiskInUse: the NAS uses (or may need) this disk (sda, nvme0n1).
	DiskInUse func(name string) bool
	StopWait  time.Duration // before a VM that ignores the power button is cut off
	// SharesRoot is where the NAS shares are (/mnt/user); empty: none.
	SharesRoot string

	screenMu sync.Mutex // one screen picture at a time (screen.go)
	mu       sync.Mutex
	stopping map[string]bool
	errs     map[string]string
}

// New returns a manager with the system defaults.
func New(dir string, writable bool, locate func() (Paths, error)) *Manager {
	return &Manager{Dir: dir, RunDir: "/run/openraid/vms", Writable: writable, Locate: locate, Run: sysexec.Run, QMP: qmp,
		HasKVM: func() bool { _, err := os.Stat("/dev/kvm"); return err == nil }, Free: memAvailable, CPUs: numCPU(),
		Sys: "/sys", Dev: "/dev", UdevDB: "/run/udev/data", UdevRules: "/run/udev/rules.d", StopWait: 90 * time.Second, stopping: map[string]bool{}, errs: map[string]string{}}
}

func (m *Manager) file(name string) string { return filepath.Join(m.Dir, name+".yaml") }
func (m *Manager) run(name string) string  { return filepath.Join(m.RunDir, name) }
func unit(name string) string              { return "openraid-vm-" + name + ".service" }

// Get reads one definition.
func (m *Manager) Get(name string) (VM, error) {
	if !nameRE.MatchString(name) {
		return VM{}, ErrNotFound
	}
	b, err := os.ReadFile(m.file(name))
	if err != nil {
		return VM{}, ErrNotFound
	}
	var v VM
	if err := yaml.Unmarshal(b, &v); err != nil {
		return VM{}, fmt.Errorf("vms/%s.yaml: %w", name, err)
	}
	v.Name = name
	return v, nil
}

func (m *Manager) all() []VM {
	files, _ := filepath.Glob(filepath.Join(m.Dir, "*.yaml"))
	slices.Sort(files)
	var out []VM
	for _, f := range files {
		if v, err := m.Get(strings.TrimSuffix(filepath.Base(f), ".yaml")); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func (m *Manager) state(ctx context.Context, name string) string {
	r, err := m.QMP(ctx, filepath.Join(m.run(name), "qmp.sock"), "query-status")
	if err != nil {
		return "stopped"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch s, _ := r["status"].(string); {
	case m.stopping[name]:
		return "stopping"
	case s == "paused" || s == "io-error":
		return "paused"
	}
	return "running"
}

// List returns the VMs.
func (m *Manager) List(ctx context.Context) []Status {
	out := []Status{}
	for _, v := range m.all() {
		s := Status{VM: v, State: m.state(ctx, v.Name), VCPUs: v.CPUs, MemBytes: uint64(v.MemoryMB) << 20}
		m.mu.Lock()
		s.Error = m.errs[v.Name]
		m.mu.Unlock()
		if s.State == "paused" && s.Error == "" {
			s.Error = "디스크에 쓰지 못해 멈췄습니다 (VM 디스크가 있는 곳의 공간 부족일 수 있음). 공간을 비운 뒤 \"계속\"을 누르면 하던 데서 이어 갑니다"
		}
		out = append(out, s)
	}
	return out
}

// ISOPath is where an uploaded image goes.
func (m *Manager) ISOPath(name string) (string, error) {
	if !isoRE.MatchString(name) || strings.HasPrefix(name, ".") {
		return "", refuse("ISO 파일(.iso)만 올릴 수 있고, 이름에 쉼표나 / 는 쓸 수 없습니다")
	}
	p, err := m.Locate()
	if err != nil {
		return "", refuse("%s", err)
	}
	if err := m.mkdir(p.ISOs); err != nil {
		return "", err
	}
	return filepath.Join(p.ISOs, name), nil
}

// mkdir makes a folder owned by nobody:users.
func (m *Manager) mkdir(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o775)
	return m.own(dir)
}

func (m *Manager) own(p string) error {
	if m.Chown == nil {
		return nil
	}
	return m.Chown(p)
}

func (m *Manager) check(vp *VM, p Paths) error {
	if len(vp.Pin) > 0 {
		vp.CPUs = len(vp.Pin)
	}
	v := *vp
	switch {
	case !nameRE.MatchString(v.Name):
		return refuse("이름은 영문 소문자·숫자·- 로 31자까지입니다")
	case v.OS != "linux" && v.OS != "windows":
		return refuse("운영체제 종류를 고르세요")
	case v.CPUs < 1 || v.CPUs > m.CPUs:
		return refuse("CPU 는 1~%d개입니다", m.CPUs)
	case v.MemoryMB < 256 || v.MemoryMB > 1<<20:
		return refuse("메모리는 256MB 이상이어야 합니다")
	case v.DiskGB < 1 || v.DiskGB > 64<<10:
		return refuse("디스크는 1GB 이상이어야 합니다")
	}
	if v.Network != "" && !lanRE.MatchString(v.Network) {
		return refuse("네트워크를 다시 고르세요")
	}
	for _, id := range v.PCI {
		if !pciRE.MatchString(id) {
			return refuse("장치를 다시 고르세요")
		}
	}
	for _, id := range v.USB {
		if !usbRE.MatchString(id) {
			return refuse("장치를 다시 고르세요")
		}
	}
	if v.ISO != "" {
		if !isoRE.MatchString(v.ISO) {
			return refuse("ISO 파일 이름이 올바르지 않습니다")
		}
		if _, err := os.Stat(filepath.Join(p.ISOs, v.ISO)); err != nil {
			return refuse("ISO 파일 %s 가 없습니다", v.ISO)
		}
	}
	if err := m.checkDetail(&v, p); err != nil {
		return err
	}
	*vp = v
	return nil
}

func (m *Manager) ready() (Paths, error) {
	if !m.Writable {
		return Paths{}, refuse("설정이 부팅 USB에 저장되지 않는 상태라 바꿀 수 없습니다")
	}
	p, err := m.Locate()
	if err != nil {
		return p, refuse("%s", err)
	}
	return p, nil
}

func (m *Manager) save(v VM) error {
	b, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.Dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(m.file(v.Name)+".new", b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(m.file(v.Name)+".new", m.file(v.Name)); err != nil {
		return err
	}
	config.SyncFS(m.Dir)
	return nil
}

// virtioISO is the newest virtio-win driver image ("" if none).
func virtioISO(isos string) string {
	f, _ := filepath.Glob(filepath.Join(isos, "virtio-win*.iso"))
	if len(f) == 0 {
		return ""
	}
	slices.Sort(f)
	return f[len(f)-1]
}

// Create makes the VM's disk and saves the definition.
func (m *Manager) Create(v VM) error {
	p, err := m.ready()
	if err != nil {
		return err
	}
	v.Virtio = v.OS == "linux" || virtioISO(p.ISOs) != "" // before the defaults that follow from it
	if v.windows() && v.InjectDrivers == nil {
		on := true
		v.InjectDrivers = &on
	}
	if err := m.check(&v, p); err != nil {
		return err
	}
	if err := m.checkDevices(&v); err != nil {
		return err
	}
	if _, err := m.Get(v.Name); err == nil {
		return refuse("VM %s 가 이미 있습니다", v.Name)
	}
	dir := filepath.Join(p.Domains, v.Name)
	if _, err := os.Stat(filepath.Join(dir, v.primary())); err == nil {
		return refuse("예전 VM %s 의 디스크가 남아 있습니다 (%s) — 다른 이름을 쓰거나 그 폴더를 옮기세요", v.Name, dir)
	}
	if err := m.checkDisks(v); err != nil {
		return err
	}
	if v.MAC == "" {
		v.MAC = newMAC()
	}
	for i := range v.Disks {
		v.Disks[i].File = "" // the server names them
	}
	if err := m.mkdir(p.Domains); err != nil {
		return err
	}
	if err := m.mkdir(dir); err != nil {
		return err
	}
	noCOW(dir) // btrfs: copy-on-write fragments disk images badly
	err = m.makeImage(context.Background(), filepath.Join(dir, v.primary()), v.DiskGB)
	if err == nil {
		err = m.makeDisks(context.Background(), &v, dir)
	}
	if err == nil {
		err = m.save(v)
	}
	if err != nil { // leave no half-made VM behind
		for _, f := range v.files() {
			if f != "vars.fd" && f != "tpm" {
				_ = os.Remove(filepath.Join(dir, f))
			}
		}
		_ = os.Remove(dir) // only if empty
	}
	return err
}

// makeDisk creates a sparse file: space is used as the VM writes.
func (m *Manager) makeDisk(path string, gb int) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o660)
	if err != nil {
		return err
	}
	err = errors.Join(f.Truncate(int64(gb)<<30), f.Close())
	return errors.Join(err, m.own(path))
}

// Update changes a stopped VM. The disk can grow, never shrink.
func (m *Manager) Update(ctx context.Context, v VM) error {
	p, err := m.ready()
	if err != nil {
		return err
	}
	old, err := m.Get(v.Name)
	if err != nil {
		return err
	}
	if m.state(ctx, v.Name) != "stopped" {
		return refuse("VM 을 끈 뒤에 바꿀 수 있습니다")
	}
	v.Virtio, v.OS, v.DiskFormat = old.Virtio, old.OS, old.DiskFormat
	if v.MAC == "" {
		v.MAC = old.MAC
	}
	if v.Disks, err = mergeDisks(old.Disks, v.Disks); err != nil {
		return err
	}
	if err := m.check(&v, p); err != nil {
		return err
	}
	if err := m.checkDevices(&v); err != nil {
		return err
	}
	if err := m.checkDisks(v); err != nil {
		return err
	}
	if v.DiskGB < old.DiskGB {
		return refuse("디스크는 줄일 수 없습니다 (지금 %dGB)", old.DiskGB)
	}
	dir := filepath.Join(p.Domains, v.Name)
	if v.DiskGB > old.DiskGB {
		if err := m.growImage(ctx, filepath.Join(dir, v.primary()), v.DiskGB); err != nil {
			return err
		}
	}
	for _, d := range v.Disks {
		if j := slices.IndexFunc(old.Disks, func(o Disk) bool { return o.File == d.File }); d.File != "" && j >= 0 && d.SizeGB > old.Disks[j].SizeGB {
			if err := m.growImage(ctx, filepath.Join(dir, d.File), d.SizeGB); err != nil {
				return err
			}
		}
	}
	if err := m.makeDisks(ctx, &v, dir); err != nil {
		return err
	}
	m.release(slices.DeleteFunc(old.PCI, func(d string) bool { return slices.Contains(v.PCI, d) }))
	return m.save(v)
}

// Delete removes a stopped VM, its disk only when asked.
func (m *Manager) Delete(ctx context.Context, name string, disk bool) error {
	p, err := m.ready()
	if err != nil {
		return err
	}
	old, err := m.Get(name)
	if err != nil {
		return err
	}
	if m.state(ctx, name) != "stopped" {
		return refuse("VM 을 끈 뒤에 지울 수 있습니다")
	}
	if disk {
		if err := os.RemoveAll(filepath.Join(p.Domains, name)); err != nil {
			return err
		}
	}
	if err := os.Remove(m.file(name)); err != nil {
		return err
	}
	m.release(old.PCI)
	for i := range old.nics() {
		_, _ = m.Run(ctx, "ip", "link", "delete", tapOf(name, i)) // absent if it never ran
	}
	_ = os.Remove(filepath.Join(m.UdevRules, "90-openraid-vmdisk-"+name+".rules"))
	config.SyncFS(m.Dir)
	m.setErr(name, nil)
	return nil
}

func (m *Manager) setErr(name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.errs, name)
	if err != nil {
		m.errs[name] = err.Error()
	}
}

// Start boots a VM.
func (m *Manager) Start(ctx context.Context, name string) (err error) {
	v, err := m.Get(name)
	if err != nil {
		return err
	}
	var note error // what did not work in a VM that runs all the same
	defer func() { m.setErr(name, cmp.Or(err, note)) }()
	p, err := m.Locate()
	if err != nil {
		return refuse("%s", err)
	}
	switch m.state(ctx, name) {
	case "stopped":
	case "paused": // QEMU stops a guest whose disk has no room; it goes on where it was
		_, err := m.QMP(ctx, filepath.Join(m.run(name), "qmp.sock"), "cont")
		return err
	default:
		return nil
	}
	if !m.HasKVM() {
		return refuse("이 PC 에서 가상화를 쓸 수 없습니다 — BIOS 설정에서 가상화(Intel VT-x 또는 AMD SVM)를 켜세요")
	}
	if err := m.check(&v, p); err != nil {
		return err
	}
	if err := m.checkDevices(&v); err != nil {
		return err
	}
	// The NAS itself needs some: without it the kernel would kill processes.
	const reserve = 512 << 20
	if need, free := uint64(v.MemoryMB)<<20, m.Free(); need+reserve > free {
		return refuse("메모리가 부족합니다: VM 에 %dMB 가 필요한데 쓸 수 있는 메모리는 %dMB 입니다 (NAS 용 512MB 제외)", v.MemoryMB, (max(free, reserve)-reserve)>>20)
	}
	if err := m.checkDisks(v); err != nil {
		return err
	}
	if err := m.checkShares(v); err != nil {
		return err
	}
	var cpus, host []int
	if len(v.Pin) > 0 {
		cpus = v.Pin
		for _, c := range cores(m.Sys) {
			for _, t := range c {
				if !slices.Contains(cpus, t) {
					host = append(host, t)
				}
			}
		}
	} else if v.Performance {
		if cpus, host, err = m.choose(ctx, v); err != nil {
			return err
		}
	}
	dir, rd := filepath.Join(p.Domains, name), m.run(name)
	if err := os.RemoveAll(rd); err != nil { // stale sockets
		return err
	}
	if err := m.mkdir(rd); err != nil {
		return err
	}
	if err := m.firmware(v, dir); err != nil {
		return err
	}
	note = m.addDrivers(&v, p.ISOs, rd)
	if err := m.network(ctx, v); err != nil {
		return err
	}
	if err := m.attach(ctx, v); err != nil {
		return err
	}
	if err := m.diskRule(ctx, v); err != nil {
		return err
	}
	if err := m.startShares(ctx, v); err != nil {
		return err
	}
	if v.tpm() { // Windows 11 asks for one
		if err := m.mkdir(filepath.Join(dir, "tpm")); err != nil {
			return err
		}
		if err := m.spawn(ctx, "openraid-vmtpm-"+name+".service", "swtpm", "socket", "--tpm2", "--terminate",
			"--tpmstate", "dir="+filepath.Join(dir, "tpm"), "--ctrl", "type=unixio,path="+filepath.Join(rd, "tpm.sock")); err != nil {
			return err
		}
		waitFor(filepath.Join(rd, "tpm.sock"))
	}
	if err := m.spawn(ctx, unit(name), "qemu-system-x86_64", m.args(v, p)...); err != nil {
		return err
	}
	if m.waitUp(ctx, name, time.Minute) {
		if len(cpus) > 0 {
			if err := m.pin(ctx, name, cpus, host); err != nil {
				slog.Warn("VM runs without its own CPU cores", "vm", name, "err", err)
			}
		}
		return nil
	}
	r, _ := m.Run(ctx, "journalctl", "-u", unit(name), "-n", "4", "-o", "cat", "--no-pager")
	_, _ = m.Run(ctx, "systemctl", "stop", unit(name))
	return fmt.Errorf("VM 이 시작되지 않았습니다: %s", strings.TrimSpace(string(r.Output)))
}

// spawn runs a program as its own unit, as nobody with access to KVM.
func (m *Manager) spawn(ctx context.Context, unit, prog string, args ...string) error {
	a := append([]string{"--quiet", "--collect", "--unit=" + unit, "-p", "User=nobody", "-p", "Group=users", "-p", "SupplementaryGroups=kvm",
		"-p", "UMask=0007", "-p", "NoNewPrivileges=yes", "-p", "LimitMEMLOCK=infinity", "--", prog}, args...)
	r, err := m.Run(ctx, "systemd-run", a...)
	if err == nil && r.ExitCode != 0 {
		err = fmt.Errorf("%s: %s", prog, strings.TrimSpace(string(r.Output)))
	}
	return err
}

func waitFor(p string) {
	for range 50 {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Stop presses the power button; force cuts the power.
func (m *Manager) Stop(ctx context.Context, name string, force bool) error {
	if _, err := m.Get(name); err != nil {
		return err
	}
	if m.state(ctx, name) == "stopped" {
		return nil
	}
	if force {
		_, err := m.QMP(ctx, filepath.Join(m.run(name), "qmp.sock"), "quit")
		return err
	}
	_, err := m.QMP(ctx, filepath.Join(m.run(name), "qmp.sock"), "system_powerdown")
	return err
}

// StartAll starts the autostart VMs (after the array). Once: openraidd
// restarting must not boot a VM the user has shut down since.
func (m *Manager) StartAll(ctx context.Context) {
	mark := filepath.Join(m.RunDir, ".started")
	if _, err := os.Stat(mark); err == nil {
		return
	}
	_ = m.mkdir(m.RunDir)
	_ = os.WriteFile(mark, nil, 0o600)
	for _, v := range m.all() {
		if v.Autostart {
			if err := m.Start(ctx, v.Name); err != nil {
				slog.Error("VM autostart", "vm", v.Name, "err", err)
			}
		}
	}
}

// StopAll shuts every VM down before the array stops: the power button,
// then — for one that does not react in time — the plug.
func (m *Manager) StopAll(ctx context.Context) error {
	_ = os.Remove(filepath.Join(m.RunDir, ".started"))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for _, v := range m.all() {
		if m.state(ctx, v.Name) == "stopped" {
			continue
		}
		wg.Go(func() {
			m.mu.Lock()
			m.stopping[v.Name] = true
			m.mu.Unlock()
			defer func() {
				m.mu.Lock()
				delete(m.stopping, v.Name)
				m.mu.Unlock()
			}()
			_ = m.Stop(ctx, v.Name, false)
			for end := time.Now().Add(m.StopWait); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(200 * time.Millisecond) {
				if m.state(ctx, v.Name) == "stopped" {
					return
				}
			}
			slog.Warn("VM did not shut down in time; power cut", "vm", v.Name)
			if r, err := m.Run(context.WithoutCancel(ctx), "systemctl", "stop", unit(v.Name)); err != nil || r.ExitCode != 0 {
				mu.Lock()
				errs = append(errs, fmt.Errorf("VM %s 를 끄지 못했습니다", v.Name))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Console is the VM's VNC socket.
func (m *Manager) Console(name string) (string, error) {
	if _, err := m.Get(name); err != nil {
		return "", err
	}
	return filepath.Join(m.run(name), "vnc.sock"), nil
}

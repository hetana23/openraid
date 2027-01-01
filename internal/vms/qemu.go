package vms

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Bridge is the VMs' own network: they reach the LAN and the internet
// through the NAS (NAT), addresses come from systemd-networkd.
const (
	Bridge     = "vmbr0"
	bridgeAddr = "10.213.77.1/24"
)

// OVMF files in the image.
const ovmf = "/usr/share/OVMF/"

// firmware gives a VM its own UEFI variables on first start. Windows gets
// (with Secure Boot) Microsoft's keys.
func (m *Manager) firmware(v VM, dir string) error {
	dst := filepath.Join(dir, "vars.fd")
	if _, err := os.Stat(dst); err == nil || !v.uefi() {
		return nil
	}
	src := ovmf + "OVMF_VARS_4M.fd"
	if v.secureBoot() {
		src = ovmf + "OVMF_VARS_4M.ms.fd"
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, b, 0o660); err != nil {
		return err
	}
	return m.own(dst)
}

// tap is the VM's network interface on the host (15 characters at most).
func tap(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("vm%08x", h.Sum32())
}

// network adds a port on its bridge for every network card of the VM.
func (m *Manager) network(ctx context.Context, v VM) error {
	for i, n := range v.nics() {
		if err := m.port(ctx, n.Network, tapOf(v.Name, i)); err != nil {
			return err
		}
	}
	return nil
}

// port makes sure the bridge exists and adds port t to it.
func (m *Manager) port(ctx context.Context, network, t string) error {
	const dir = "/run/systemd/network"
	bridge := Bridge
	if network != "" {
		bridge = network
		if _, err := os.Stat("/sys/class/net/" + bridge); err != nil {
			return refuse("VM 이 쓰던 랜 연결이 꺼져 있습니다 — 설정 › 네트워크에서 켜거나 VM 의 네트워크를 바꾸세요")
		}
	} else if _, err := os.Stat("/sys/class/net/" + Bridge); err != nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for f, c := range map[string]string{
			"30-" + Bridge + ".netdev": "[NetDev]\nName=" + Bridge + "\nKind=bridge\n",
			"30-" + Bridge + ".network": "[Match]\nName=" + Bridge + "\n\n[Network]\nAddress=" + bridgeAddr +
				"\nDHCPServer=yes\nIPMasquerade=ipv4\nConfigureWithoutCarrier=yes\nLinkLocalAddressing=no\nIPv6AcceptRA=no\n\n[Link]\nRequiredForOnline=no\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
				return err
			}
		}
		if r, err := m.Run(ctx, "networkctl", "reload"); err != nil || r.ExitCode != 0 {
			return fmt.Errorf("VM network: %v %s", err, r.Output)
		}
		waitFor("/sys/class/net/" + Bridge)
	}
	if _, err := os.Stat("/sys/class/net/" + t); err != nil {
		if r, err := m.Run(ctx, "ip", "tuntap", "add", "dev", t, "mode", "tap", "user", "nobody"); err != nil || r.ExitCode != 0 {
			return fmt.Errorf("VM network port: %v %s", err, r.Output)
		}
	}
	if r, err := m.Run(ctx, "ip", "link", "set", t, "master", bridge, "up"); err != nil || r.ExitCode != 0 {
		return fmt.Errorf("VM network port: %v %s", err, r.Output)
	}
	return nil
}

// args is the QEMU command line. File names cannot contain a comma
// (checked), so no option value can smuggle in another option.
func (m *Manager) args(v VM, p Paths) []string {
	dir, rd := filepath.Join(p.Domains, v.Name), m.run(v.Name)
	pc := v.i440fx()
	machine := "q35"
	if pc {
		machine = "pc"
	}
	machine += ",accel=kvm,vmport=off"
	if v.secureBoot() {
		machine += ",smm=on"
	}
	if len(v.Shares) > 0 { // virtiofs needs memory QEMU can share
		machine += ",memory-backend=mem0"
	}
	cpu := "host"
	if v.CPUMode == "emulated" {
		cpu = "qemu64"
	}
	if v.hyperV() {
		// Hyper-V hints: Windows idles and keeps time much better with them.
		cpu += ",hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_vpindex,hv_runtime,hv_synic,hv_stimer,hv_time,hv_frequencies"
	}
	rtc := "base=utc"
	if v.windows() {
		rtc = "base=localtime"
	}
	a := []string{
		"-name", v.Name, "-nodefaults", "-no-user-config",
		"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny",
		"-machine", machine, "-cpu", cpu,
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", v.CPUs, v.CPUs),
		"-m", strconv.Itoa(v.MemoryMB), "-rtc", rtc,
	}
	if len(v.Shares) > 0 {
		a = append(a, "-object", fmt.Sprintf("memory-backend-memfd,id=mem0,size=%dM,share=on", v.MemoryMB))
	}
	if v.uefi() {
		code := "OVMF_CODE_4M.fd"
		if v.secureBoot() {
			code = "OVMF_CODE_4M.secboot.fd"
			a = append(a, "-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		a = append(a,
			"-drive", "if=pflash,unit=0,format=raw,readonly=on,file="+ovmf+code,
			"-drive", "if=pflash,unit=1,format=raw,file="+filepath.Join(dir, "vars.fd"))
	} // else SeaBIOS, QEMU's own
	// Disk I/O in its own thread.
	a = append(a, "-object", "iothread,id=io0")
	switch v.USBController {
	case "ehci": // USB 2.0 with USB 1.1 companions, as on Intel boards
		a = append(a, "-device", "ich9-usb-ehci1,id=usb,addr=0x1d.7",
			"-device", "ich9-usb-uhci1,masterbus=usb.0,firstport=0,addr=0x1d.0,multifunction=on",
			"-device", "ich9-usb-uhci2,masterbus=usb.0,firstport=2,addr=0x1d.1",
			"-device", "ich9-usb-uhci3,masterbus=usb.0,firstport=4,addr=0x1d.2")
	case "nec":
		a = append(a, "-device", "nec-usb-xhci,id=usb")
	default:
		a = append(a, "-device", "qemu-xhci,id=usb")
	}
	a = append(a, "-device", "usb-tablet,bus=usb.0",
		"-vnc", "unix:"+filepath.Join(rd, "vnc.sock"),
		"-qmp", "unix:"+filepath.Join(rd, "qmp.sock")+",server=on,wait=off")
	if v.Performance || len(v.Pin) > 0 { // memory ready at start and never swapped
		a = append(a, "-overcommit", "mem-lock=on")
	}
	if v.tpm() {
		tpm := "tpm-crb"
		if pc {
			tpm = "tpm-tis"
		}
		a = append(a, "-chardev", "socket,id=tpm,path="+filepath.Join(rd, "tpm.sock"), "-tpmdev", "emulator,id=tpm0,chardev=tpm", "-device", tpm+",tpmdev=tpm0")
	}
	if dev := videos[v.video()]; dev != "" {
		a = append(a, "-device", dev)
	}
	if !v.windows() {
		a = append(a, "-device", "virtio-rng-pci")
	}
	switch v.Sound {
	case "ich9":
		a = append(a, "-audiodev", "none,id=snd0", "-device", "ich9-intel-hda", "-device", "hda-duplex,audiodev=snd0")
	case "ac97":
		a = append(a, "-audiodev", "none,id=snd0", "-device", "AC97,audiodev=snd0")
	}

	// q35's SATA controller has six ports (ide.0-5) of one device each,
	// i440fx two IDE channels of two: QEMU does not pick a free one.
	port := 0
	sata := func() string {
		port++
		if pc {
			return fmt.Sprintf("bus=ide.%d,unit=%d", (port-1)/2, (port-1)%2)
		}
		return fmt.Sprintf("bus=ide.%d", port-1)
	}
	scsi := false
	usbStick := 0
	attach := func(node, bus string, boot int) {
		bi := ""
		if boot > 0 {
			bi = fmt.Sprintf(",bootindex=%d", boot)
		}
		switch bus {
		case "virtio":
			a = append(a, "-device", "virtio-blk-pci,drive="+node+",iothread=io0"+bi)
		case "scsi":
			if !scsi {
				scsi = true
				a = append(a, "-device", "virtio-scsi-pci,id=scsi0,iothread=io0")
			}
			a = append(a, "-device", "scsi-hd,bus=scsi0.0,drive="+node+bi)
		case "usb":
			usbStick++
			a = append(a, "-device", "usb-storage,bus=usb.0,drive="+node+bi)
		default:
			a = append(a, "-device", "ide-hd,drive="+node+","+sata()+bi)
		}
	}
	// Deleted space goes back to the SSD; direct I/O.
	image := func(node, path string, whole bool) string {
		format := "raw"
		if strings.HasSuffix(path, ".qcow2") {
			format = "qcow2"
		}
		file := "file.driver=file"
		if whole {
			file = "file.driver=host_device"
		}
		return "driver=" + format + ",node-name=" + node + ",discard=unmap,detect-zeroes=unmap,cache.direct=on," + file + ",file.aio=native,file.filename=" + path
	}
	diskBoot, cdBoot := 1, 2
	if v.BootFrom == "cd" && v.ISO != "" {
		diskBoot, cdBoot = 2, 1
	}
	a = append(a, "-blockdev", image("disk0", filepath.Join(dir, v.primary()), false))
	attach("disk0", v.diskBus(), diskBoot)
	for i, d := range v.Disks {
		node := fmt.Sprintf("disk%d", i+1)
		path := filepath.Join(dir, d.File)
		if d.Device != "" {
			path = filepath.Join(m.Dev, "disk/by-id", d.Device)
		}
		a = append(a, "-blockdev", image(node, path, d.Device != ""))
		attach(node, d.Bus, 0)
	}

	for i, n := range v.nics() {
		net := fmt.Sprintf("tap,id=net%d,script=no,downscript=no,ifname=%s", i, tapOf(v.Name, i))
		if n.Model == "virtio" {
			net += ",vhost=on"
		}
		a = append(a, "-netdev", net, "-device", fmt.Sprintf("%s,netdev=net%d,mac=%s", nicKinds[n.Model], i, n.MAC))
	}
	a = append(a, deviceArgs(v)...)
	// CDs after the disk: an installed system starts, an empty disk is
	// skipped (unless asked to start from the CD).
	for i, path := range v.cds(p.ISOs) {
		boot := 0
		if i == 0 && v.ISO != "" {
			boot = cdBoot
		} else {
			boot = cdBoot + 1 + i
		}
		a = append(a, "-drive", fmt.Sprintf("if=none,id=cd%d,media=cdrom,readonly=on,format=raw,file=%s", i, path))
		if v.ISOBus == "usb" {
			a = append(a, "-device", fmt.Sprintf("usb-bot,id=ucd%d,bus=usb.0", i), "-device", fmt.Sprintf("scsi-cd,bus=ucd%d.0,drive=cd%d,bootindex=%d", i, i, boot))
		} else {
			a = append(a, "-device", fmt.Sprintf("ide-cd,drive=cd%d,%s,bootindex=%d", i, sata(), boot))
		}
	}
	if v.injects(p.ISOs) { // never booted from; USB when SATA is full
		a = append(a, "-drive", "if=none,id=drv,media=cdrom,readonly=on,format=raw,file="+filepath.Join(rd, driverCD))
		if port < v.sataPorts() {
			a = append(a, "-device", "ide-cd,drive=drv,"+sata())
		} else {
			a = append(a, "-device", "usb-bot,id=udrv,bus=usb.0", "-device", "scsi-cd,bus=udrv.0,drive=drv")
		}
	}
	for i := range v.Shares {
		a = append(a, "-chardev", fmt.Sprintf("socket,id=fs%d,path=%s", i, filepath.Join(rd, fmt.Sprintf("fs%d.sock", i))),
			"-device", fmt.Sprintf("vhost-user-fs-pci,chardev=fs%d,tag=%s", i, v.Shares[i]))
	}
	return a
}

// qmp runs one command on a VM's control socket: a name, or a whole JSON
// message when it has arguments.
func qmp(ctx context.Context, socket, command string) (map[string]any, error) {
	d := net.Dialer{Timeout: time.Second}
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(c)
	if _, err := r.ReadBytes('\n'); err != nil { // greeting
		return nil, err
	}
	var out map[string]any
	for _, cmd := range []string{"qmp_capabilities", command} {
		if !strings.HasPrefix(cmd, "{") {
			cmd = fmt.Sprintf("{\"execute\":%q}", cmd)
		}
		if _, err := fmt.Fprintln(c, cmd); err != nil {
			return nil, err
		}
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				if command == "quit" && errors.Is(err, io.EOF) {
					return nil, nil
				}
				return nil, err
			}
			var m struct {
				Return any
				Error  *struct{ Desc string }
				Event  string
			}
			if err := json.Unmarshal(line, &m); err != nil {
				return nil, err
			}
			if m.Error != nil {
				return nil, errors.New(m.Error.Desc)
			}
			if m.Event == "" {
				if l, ok := m.Return.([]any); ok {
					out = map[string]any{"list": l}
				} else {
					out, _ = m.Return.(map[string]any)
				}
				break
			}
		}
	}
	return out, nil
}

func memAvailable() uint64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "MemAvailable:" {
			kb, _ := strconv.ParseUint(f[1], 10, 64)
			return kb << 10
		}
	}
	return 0
}

func numCPU() int { return runtime.NumCPU() }

// noCOW turns copy-on-write off for new files in dir (btrfs; elsewhere the
// flag is refused, which is fine).
func noCOW(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	const fsNoCOW = 0x00800000
	if fl, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS); err == nil {
		_ = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, fl|fsNoCOW)
	}
}

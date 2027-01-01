package vms

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openraid/openraid/internal/isofs"
)

// Windows Setup has no VirtIO drivers: without help it shows no disk to
// install on, and the installed Windows has no network. Setup loads every
// driver it finds in a folder named $WinPEDriver$ at the top of any drive
// and installs it in the new Windows too. So a VM that is being installed
// gets one more small CD with just those drivers, taken from the virtio-win
// CD at each start. It answers none of Setup's questions, and an answer
// file on the user's own ISO keeps working.

// The drivers Setup needs: disks and network. The rest (guest tools) comes
// from the virtio-win CD afterwards.
var setupDrivers = []string{"viostor", "vioscsi", "NetKVM"}

const driverCD = "drivers.iso"

// driverFolders are virtio-win's folder names for the Windows being
// installed: the first that exists is taken, for servers all of them
// (Setup picks by Windows version).
func (v VM) driverFolders() (names []string, all bool) {
	switch v.Template {
	case "windows10":
		return []string{"w10"}, false
	case "windows-server":
		return []string{"2k25", "2k22", "2k19"}, true
	}
	return []string{"w11", "w10"}, false
}

// driverSource is the virtio-win image the drivers come from ("" if none).
func (v VM) driverSource(isos string) string {
	if v.DriverISO != "" && v.DriverISO != "none" {
		return filepath.Join(isos, v.DriverISO)
	}
	if s := virtioISO(isos); !strings.Contains(s, ",") {
		return s
	}
	return ""
}

// injects: this VM gets the driver CD. Only with an installer in the drive
// and something that needs the drivers.
func (v VM) injects(isos string) bool {
	if !v.windows() || !orDefault(v.InjectDrivers, false) || v.ISO == "" || v.driverSource(isos) == "" {
		return false
	}
	needs := func(bus string) bool { return bus == "virtio" || bus == "scsi" }
	return needs(v.diskBus()) ||
		slices.ContainsFunc(v.Disks, func(d Disk) bool { return needs(d.Bus) }) ||
		slices.ContainsFunc(v.nics(), func(n NIC) bool { return strings.HasPrefix(n.Model, "virtio") })
}

// addDrivers makes the driver CD if v gets one. Without it the VM starts
// all the same, and the user hears why.
func (m *Manager) addDrivers(v *VM, isos, rd string) error {
	if !v.injects(isos) {
		return nil
	}
	err := m.makeDriverCD(*v, isos, filepath.Join(rd, driverCD))
	if err == nil {
		return nil
	}
	slog.Warn("VM starts without the driver CD", "vm", v.Name, "err", err)
	off := false
	v.InjectDrivers = &off
	return errors.New("드라이버 ISO 에서 Windows 용 VirtIO 드라이버를 꺼내지 못했습니다 — 설치 중 디스크가 안 보이면 화면 위의 안내대로 드라이버를 직접 고르세요")
}

// makeDriverCD writes the driver CD for v to path.
func (m *Manager) makeDriverCD(v VM, isos, path string) error {
	f, err := os.Open(v.driverSource(isos))
	if err != nil {
		return err
	}
	defer f.Close()
	im, err := isofs.Open(f)
	if err != nil {
		return err
	}
	folders, all := v.driverFolders()
	files := map[string][]byte{}
	for _, drv := range setupDrivers {
		found := false
		for _, w := range folders {
			dir := drv + "/" + w + "/amd64"
			es, err := im.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range es {
				if ext := strings.ToLower(filepath.Ext(e.Name)); e.Dir || ext == ".pdb" || ext == ".md" {
					continue // debug symbols are most of the size
				}
				b, err := im.ReadFile(dir+"/"+e.Name, 16<<20)
				if err != nil {
					return err
				}
				files["$WinPEDriver$/"+drv+"-"+w+"/"+e.Name] = b
			}
			found = true
			if !all {
				break
			}
		}
		if !found {
			return fmt.Errorf("%s: no %s driver for this Windows", filepath.Base(f.Name()), drv)
		}
	}
	b, err := isofs.Build("OPENRAID_DRV", files)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o640); err != nil {
		return err
	}
	return m.own(path)
}

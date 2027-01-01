package vms

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openraid/openraid/internal/isofs"
)

// fakeVirtioWin writes a small image laid out like the virtio-win CD.
func fakeVirtioWin(t *testing.T, path string, folders ...string) {
	t.Helper()
	files := map[string][]byte{}
	for _, d := range setupDrivers {
		for _, w := range folders {
			for _, f := range []string{"inf", "sys", "cat", "pdb"} {
				files[d+"/"+w+"/amd64/"+strings.ToLower(d)+"."+f] = []byte(d + w + f)
			}
		}
	}
	b, err := isofs.Build("virtio-win", files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func hasDriverCD(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return strings.HasSuffix(a, "/"+driverCD) })
}

func TestInjectDrivers(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.p.ISOs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"win.iso", "other.iso"} {
		if err := os.WriteFile(filepath.Join(e.p.ISOs, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeVirtioWin(t, filepath.Join(e.p.ISOs, "virtio-win-1.iso"), "w10", "w11", "2k22", "2k25")
	win := VM{Name: "win", OS: "windows", Template: "windows11", CPUs: 2, MemoryMB: 2048, DiskGB: 20, ISO: "win.iso"}
	if err := e.m.Create(win); err != nil {
		t.Fatal(err)
	}
	v, _ := e.m.Get("win")
	if !orDefault(v.InjectDrivers, false) || !hasDriverCD(e.m.args(v, e.p)) {
		t.Fatal("a new Windows VM has no driver CD")
	}

	// What is on it.
	content := func(v VM) []string {
		t.Helper()
		f := filepath.Join(t.TempDir(), "d.iso")
		if err := e.m.makeDriverCD(v, e.p.ISOs, f); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(f)
		im, err := isofs.Open(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		es, err := im.ReadDir("_WINPEDRIVER_")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range es {
			fs, _ := im.ReadDir("_WINPEDRIVER_/" + d.Name)
			if len(fs) != 3 {
				t.Errorf("%s: %d files, want inf, sys, cat", d.Name, len(fs))
			}
			out = append(out, d.Name)
		}
		return out
	}
	if got := strings.Join(content(v), " "); got != "NETKVM_W11 VIOSCSI_W11 VIOSTOR_W11" {
		t.Errorf("Windows 11: %s", got)
	}
	v.Template = "windows10"
	if got := strings.Join(content(v), " "); got != "NETKVM_W10 VIOSCSI_W10 VIOSTOR_W10" {
		t.Errorf("Windows 10: %s", got)
	}
	v.Template = "windows-server"
	if got := content(v); len(got) != 6 {
		t.Errorf("server: %v", got)
	}

	// When there is none.
	off := false
	for what, change := range map[string]func(*VM){
		"switched off":     func(v *VM) { v.InjectDrivers = &off },
		"an older VM":      func(v *VM) { v.InjectDrivers = nil },
		"no installer":     func(v *VM) { v.ISO = "" },
		"Linux":            func(v *VM) { v.OS = "linux" },
		"nothing needs it": func(v *VM) { v.DiskBus, v.NetModel = "sata", "e1000e" },
	} {
		x := v
		change(&x)
		if hasDriverCD(e.m.args(x, e.p)) {
			t.Errorf("%s: got a driver CD", what)
		}
	}

	// SATA full: on USB.
	v.Disks = nil
	for range 4 {
		v.Disks = append(v.Disks, Disk{File: "d.raw", SizeGB: 1, Bus: "sata"})
	}
	if args := strings.Join(e.m.args(v, e.p), " "); !strings.Contains(args, "bus=udrv.0,drive=drv") || strings.Contains(args, "ide.6") {
		t.Errorf("SATA full: %s", args)
	}
}

// A driver CD without the drivers must not keep the VM from starting.
func TestInjectBadSource(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.p.ISOs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"win.iso", "virtio-win-1.iso"} {
		if err := os.WriteFile(filepath.Join(e.p.ISOs, f), []byte("not an image"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	on := true
	v := VM{Name: "win", OS: "windows", Virtio: true, ISO: "win.iso", InjectDrivers: &on}
	if !hasDriverCD(e.m.args(v, e.p)) {
		t.Fatal("no driver CD to begin with")
	}
	if err := e.m.addDrivers(&v, e.p.ISOs, t.TempDir()); err == nil || !strings.Contains(err.Error(), "드라이버") {
		t.Errorf("the user is not told: %v", err)
	}
	if hasDriverCD(e.m.args(v, e.p)) {
		t.Error("QEMU was given a CD that does not exist")
	}
}

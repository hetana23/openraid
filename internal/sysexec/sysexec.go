// Package sysexec is the only way OpenRAID runs system commands that change
// or inspect storage (docs/ko/design-snapraid-backend.md §8). Commands not on
// the allow list cannot be run at all, which keeps a bug or a bad request from
// reaching tools like mkfs before the plan/confirm flow exists.
package sysexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// allowed lists the executables openraidd may run. The destructive ones
// (wipefs, sgdisk, mkfs.*) are only reached through a confirmed plan
// (create array), which checks the target disks twice before use.
var allowed = map[string]bool{
	"snapraid":   true,
	"systemctl":  true,
	"udevadm":    true,
	"wipefs":     true,
	"sgdisk":     true,
	"mkfs.xfs":   true,
	"mkfs.ext4":  true,
	"mkfs.btrfs": true,
	// copy-in: copies from a read-only mounted source into the pool.
	"rsync": true,
	"du":    true,
	"btrfs": true, // damage counters and file names only
	// copy-in from Synology/mdadm disks: read-only assembly and activation
	// only (--readonly, LVM metadata_read_only) — see snapraid/raid.go.
	"mdadm":    true,
	"blkid":    true,
	"pvs":      true,
	"lvs":      true,
	"vgchange": true,
	// Trying a Synology disk: read-only loop device and an overlay in RAM
	// (internal/shr).
	"losetup": true,
	"dmsetup": true,
	// SMB shares: accounts for share users (no login shell) and their
	// Samba passwords (given on stdin only, see RunInput).
	"useradd":   true,
	"userdel":   true,
	"smbpasswd": true,
	// The admin's system account (SSH, sudo): its password is set from the
	// web UI password, on stdin only.
	"chpasswd": true,
	"usermod":  true,
	// Firewall rules (LAN only), loaded from stdin.
	"nft": true,
	// Clock status for the system page.
	"timedatectl": true,
	// Docker apps: Compose v2 (standalone) runs each app's project.
	"docker-compose": true,
	// HDD idle (spin down) timer.
	"hdparm": true,
	// Network settings: networkd reload/reconfigure, and a ping to see
	// whether a chosen static address is already taken.
	"networkctl": true,
	// VMs: QEMU and the software TPM run as their own units (VM names and
	// file names are checked), network ports, and QEMU's message when a VM
	// does not start.
	"systemd-run": true,
	"modprobe":    true, // vfio-pci, when a VM gets a PCI device
	"ip":          true,
	"journalctl":  true,
	"ping":        true,
	// VM snapshots and clones: cp --reflink of the VM's files.
	"cp": true,
	// VM disks in qcow2 format: create and grow (file names are checked).
	"qemu-img": true,
	// NFS shares: re-read /etc/exports.d.
	"exportfs": true,
	// Network import: the old NAS's share list (password in a 0600 file).
	"smbclient": true,
	// Backup jobs: the target share, mounted while a job runs
	// (internal/replica; credentials in a 0600 file).
	"mount.cifs": true,
	"umount":     true,
	// Cloud drives: list a server's top folder, encode a password (on
	// stdin). The mounts run as their own units (internal/drives).
	"rclone": true,
}

// Result is a finished command.
type Result struct {
	Output   []byte // stdout and stderr combined, as a person would see them
	ExitCode int
}

// Text is the output without the warnings LVM prints before its answer (an
// old Synology volume group: "WARNING: PV ... is using an old PV header").
func (r Result) Text() string {
	var keep []string
	for _, l := range strings.Split(string(r.Output), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "WARNING:") {
			keep = append(keep, l)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// Runner runs a command. Tests substitute a fake.
type Runner func(ctx context.Context, name string, args ...string) (Result, error)

// ErrNotAllowed is returned for executables outside the allow list.
var ErrNotAllowed = errors.New("command not allowed")

// Run executes an allowed command. A non-zero exit status is not an error
// (SnapRAID uses exit codes to report findings); err is set only when the
// command could not run or was cancelled.
func Run(ctx context.Context, name string, args ...string) (Result, error) {
	return RunInput(ctx, nil, name, args...)
}

// RunInput is Run with data on stdin — for secrets (passwords) that must
// never appear on a command line or in a log.
func RunInput(ctx context.Context, input []byte, name string, args ...string) (Result, error) {
	if !allowed[name] {
		return Result{}, fmt.Errorf("%w: %s", ErrNotAllowed, name)
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		return Result{Output: out.Bytes(), ExitCode: exitErr.ExitCode()}, nil
	}
	if err != nil {
		return Result{Output: out.Bytes(), ExitCode: -1}, fmt.Errorf("%s: %w", name, err)
	}
	return Result{Output: out.Bytes()}, nil
}

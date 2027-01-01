[한국어](ROADMAP.md) | **English**

# Roadmap

As of 2027-01-01. "Done" means verified in the test VM unless noted;
**(real NAS)** means it was also seen working on a real machine. Details are in
the [design documents](ko/) (Korean), the work log is [handoff.md](ko/handoff.md)
(Korean).

## Storage

- [x] Disk discovery, SMART, boot disk detection (real NAS)
- [x] SnapRAID + mergerfs array: create, import without formatting, start with one disk
- [x] Scheduled sync and scrub, with a guard that stops when too much changed
- [x] Preview → confirm → apply: shows the disks to be erased and checks again right before erasing
- [x] Add data/parity disks, replace a failed disk with automatic rebuild, move parity to a bigger disk
- [x] Bring damaged files back from parity
- [x] Disk spin-down settings
- [x] SSD cache pool: one SSD (real NAS), two-SSD btrfs mirror, wear warnings, TRIM
- [x] A dead pool is mounted again automatically
- [ ] Periodic scrub of btrfs data disks, long SMART tests
- [ ] Swap a healthy disk for a bigger one (copy instead of rebuild from parity)
- [ ] Remove a data disk
- [ ] Replace a disk of the cache mirror in the UI, mover (cache → array)
- [ ] Realtime parity (NonRAID)
- [ ] Disk detail page; hide `.snapraid.content.lock` at the top of the pool

## Migration

- [x] Read-only, resumable copy from NTFS, exFAT, FAT, ext4, xfs and btrfs disks
- [x] Read-only copy from Synology SHR/Basic and mdadm disk sets
- [x] Keep using a Synology SHR set: one disk (real NAS), two disks
- [x] Mirror an SHR disk to a second one; replace or re-add a side
- [x] Copy from a running NAS over the network (SMB) — a real copy is still to be tried

## Shares and backups

- [x] SMB shares and users, access rights, network discovery (real NAS)
- [x] Recycle bin, usage per share, automatic fix of file owners
- [x] NFS (v3)
- [x] Time Machine — not tried with a Mac yet
- [x] Scheduled backup jobs to and from another NAS
- [x] File sharing that stopped is started again automatically
- [ ] SFTP for share users (on hold)

## Docker apps

- [x] One Compose file per app, checks for port conflicts and risky settings (real NAS)
- [x] App store, form, Unraid template import (running apps: real NAS)
- [x] Update check, progress, rollback on failure (real NAS)
- [x] Apps behind a VPN app, on the NAS's own network, or with their own address
- [x] Scheduled backup and restore of app folders, move to the SSD, web terminal
- [x] Sorting the app list
- [ ] Docker as a separate download instead of part of the OS image

## VMs

- [x] QEMU/KVM without libvirt, web console, NAT and LAN bridge
- [x] CPU pinning, TPM, shared folders (virtiofs), snapshots, clones
- [x] PCI/USB devices — not tried with a real graphics card yet
- [ ] Scheduled VM backups, templates, evdev

## System

- [x] Boots from USB and runs from RAM, settings stay on the USB (real NAS)
- [x] Signed A/B updates, online update, automatic and manual rollback (real NAS)
- [x] Web login, recovery key, HTTPS, LAN-only firewall, SSH (real NAS)
- [x] Domain name with a Let's Encrypt certificate — not tried with a real DuckDNS/Cloudflare account yet
- [x] Network settings that revert unless confirmed, joined network ports (either cable may be unplugged)
- [x] Scheduled power off and on (real NAS), waiting for recordings and downloads
- [x] UPS (tested with a simulated one), Wake-on-LAN, user scripts, log viewer, settings backup and restore
- [x] Notifications: email, Telegram, Discord, webhook — real delivery through each service still to be tried
- [x] A hung daemon is restarted; hardware watchdog (on the real NAS only seen switched on)
- [x] Reproducible image builds, compared weekly in CI
- [ ] Security updates without a reboot, daily automatic builds
- [ ] Secure Boot
- [ ] Link aggregation (802.3ad), reverse proxy

## Before the first release

- [ ] Real-hardware checklist ([design-os-image.md](ko/design-os-image.md) §9.2, Korean)
- [ ] English web UI
- [ ] Issue templates, project website
- [ ] English versions of the design documents
- [ ] The release itself (last)

## Decided against

- VLAN, several admin accounts, two-factor login

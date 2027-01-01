[한국어](ARCHITECTURE.md) | **English**

# Architecture

```
 Web UI (SvelteKit)     CLI (openraid)     your scripts
          └──────────────────┼──────────────────┘
                     REST API (/api/v1)
                             │
                 openraidd (single Go binary)
   ┌──────────┬──────────────┼─────────────┬───────────┐
 storage    shares          apps          VMs        system
 backends   Samba/NFS   Docker Compose  QEMU/KVM   notify/update
 ├ mock
 ├ host (no array)
 ├ snapraid (+ mergerfs)
 └ nonraid (planned)
                             │
                     /boot/config  ← all settings
```

## Principles

1. **One daemon, one API.** `openraidd` owns all system state. The UI and CLI are
   thin clients; nothing talks to system tools behind the API's back.
2. **Pluggable storage.** `storage.Backend` hides the parity technology. The UI
   only knows disks, roles, states and an array summary.
3. **Settings are files on the boot USB.** Desired state lives in
   `/boot/config`: `openraid.yaml` for the system, one folder per app, one file
   per VM. The daemon applies it; the OS image itself stays read-only.
4. **No Node.js on the NAS.** The UI is built to static files and served by
   `openraidd`.
5. **Safety over convenience.** Destructive operations are modeled as
   *plan → preview → confirm → apply*, so the UI can always show what will happen.
6. **Light and fast.** Every package in the image and every running service has to
   earn its place: services start only when a feature is in use (SMB with shares,
   SSH when enabled), the daemon is a single static binary, the UI is static
   files, and expensive work (SMART, SnapRAID status, disk scans) is cached so
   UI polls never wake disks or block. New features are checked against image
   size, RAM use and boot time.
7. **Recover without help.** The daemon repairs a dead pool and stopped file
   sharing, systemd restarts a hung daemon, and the hardware watchdog restarts a
   machine that hangs. Apps and VMs keep running while the daemon restarts.

## The system it runs on

- Debian 13 base, built reproducibly (mkosi), boots from USB into RAM.
- One FAT32 partition on the USB holds the boot files and `/boot/config`.
- Two system images (A/B) with signed updates and automatic fallback.

Design documents (Korean): [OS image and RAM boot](ko/design-os-image.md),
[SnapRAID + mergerfs backend](ko/design-snapraid-backend.md),
[Docker](ko/design-docker.md), [VMs](ko/design-vms.md), [shares](ko/design-shares.md),
[SSD cache pool](ko/design-cache-pool.md), [migration](ko/design-migration.md).

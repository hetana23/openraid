[한국어](README.md) | **English**

# OpenRAID

An open-source NAS operating system for mixed-size disks with parity protection,
Docker apps and VMs — managed from a web browser.

> **Status: early development, no release yet.** One home NAS runs it every day;
> everything else has been tested in a virtual machine only (see
> [What has been tested where](#what-has-been-tested-where)). Do not use it for
> data you have no other copy of. The web UI is in Korean for now.

![Dashboard with sample data](docs/screenshot-dashboard.png)

## What it does today

- **Storage:** SnapRAID snapshot parity + mergerfs pool. Create an array or
  import existing disks without formatting, start with a single disk, add
  data/parity disks, replace a failed disk (automatic rebuild), move parity
  to a bigger disk, bring damaged files back from parity, scheduled sync/scrub
  with a safety guard.
- **Coming from another NAS:** keep using a one- or two-disk Synology SHR set
  as it is, and mirror it to a second disk. Or copy files in, read-only, from
  NTFS/exFAT/ext4/xfs/btrfs disks, from Synology SHR/Basic disk sets, or over
  the network from a running NAS.
- **Shares:** SMB with share users, recycle bin, Time Machine and optional NFS;
  LAN-only, discoverable from Windows and macOS. Files that apps leave behind
  with the wrong owner are fixed every day.
- **SSD cache pool:** one SSD or a two-SSD btrfs mirror at `/mnt/cache` for
  app/VM data and fast shares, SSD wear and writes-per-day with warnings,
  weekly TRIM.
- **Docker apps:** app store, a simple form, a pasted Compose file or an Unraid
  template; checked for port conflicts and risky settings. Updates show their
  progress and roll back when the new version does not start. Web terminal,
  logs, scheduled backup and restore of app folders. The engine runs only while
  apps exist.
- **VMs:** QEMU/KVM with a web console, LAN bridge, snapshots and clones,
  shared folders, TPM, CPU pinning, PCI/USB devices.
- **Backups:** copy pool folders to or from another NAS over SMB on a schedule;
  settings backup and restore in one file.
- **System:** runs from RAM off a USB stick, signed A/B updates with automatic
  fallback and rollback, web login with a recovery key, HTTPS (own certificate
  or Let's Encrypt), LAN-only firewall, SSH, UPS, scheduled power off and on
  that waits for recordings and downloads, user scripts, notifications (email,
  Telegram, Discord, webhook).
- **Looks after itself:** a dead pool, file sharing that stopped or a hung
  daemon is brought back automatically, and the hardware watchdog restarts a
  machine that hangs completely.

**Not there yet:** realtime parity (NonRAID), scheduled VM backups, periodic
scrub of btrfs data disks, Secure Boot, an English web UI.

## What has been tested where

| | Real NAS | VM only |
|---|---|---|
| System | boot from USB, A/B and online updates, rollback, scheduled power, watchdog switched on | watchdog restart after a hang, UPS (simulated), joined network ports |
| Storage | one Synology SHR disk kept in use, one-SSD cache pool | SnapRAID parity, rebuild, parity swap, import, mirror, two-SSD pool |
| Shares and apps | SMB, Docker apps and their updates | NFS, backup jobs |
| VMs | creating and editing | running guests day to day, PCI/USB devices (no real GPU yet) |

Not tried with the real counterpart yet: Time Machine from a Mac, copying from a
running NAS, notifications through each service.

More than 60 faults (pulled disks, power cuts, full disks, crashed services …)
are provoked on purpose in the VM: [docs/ko/fault-tests.md](docs/ko/fault-tests.md) (Korean).

## Goals

- **Mix any disks.** Different sizes, add one at a time, each disk keeps its own
  filesystem, so losing more disks than you have parity never loses *everything*.
- **Choose your parity.** Scheduled snapshots (SnapRAID) today, realtime (NonRAID) planned.
- **Light and fast.** A small image that runs from RAM, one static Go daemon and a
  static web UI — no heavy runtimes, no background services that are not in use.
  Quick to boot, quick to respond, comfortable on modest hardware.
- **Safe by default.** Every destructive action shows a preview of exactly what
  will change (which disks are erased) and asks you to confirm it.
- **Config as code.** Settings are readable files on the boot USB that you can version and move.
- **API first.** The web UI, the `openraid` CLI and your scripts use the same REST API.
- **Truly free.** AGPL-3.0. No accounts, no subscriptions, no feature gates.

## Repository layout

```
cmd/openraidd/      system daemon: REST API + serves the web UI
cmd/openraid/       command-line client
cmd/frsign/         update signing keys and signatures
internal/api/       HTTP handlers (/api/v1/...)
internal/storage/   storage backends: snapraid/, host/ (no array), mock/
internal/apps/      Docker apps
internal/vms/       virtual machines
internal/shr/       Synology SHR disks
internal/…          config, auth, shares, notify, update, power, replica, …
web/                SvelteKit web UI (built to static files)
image/              Debian OS image (mkosi) and USB boot layout
scripts/            USB image, release, create-usb.sh, VM tests (scripts/vm/)
docs/               architecture, roadmap, development; design docs (Korean) in docs/ko/
```

Installing on a real machine: [docs/en/install.md](docs/en/install.md).
What is done and what is next: [docs/ROADMAP.en.md](docs/ROADMAP.en.md).
Contributing: [CONTRIBUTING.en.md](CONTRIBUTING.en.md).
How it is built: [docs/ARCHITECTURE.en.md](docs/ARCHITECTURE.en.md).

## Quick start (development)

Requires Go 1.26+ and Node.js 22+. See [docs/DEVELOPMENT.en.md](docs/DEVELOPMENT.en.md).

```bash
make run          # build UI + binaries, start daemon with mock disks
# open http://localhost:8080
./bin/openraid status
./bin/openraid disks
```

## License

[AGPL-3.0](LICENSE)

[한국어](CONTRIBUTING.md) | **English**

# Contributing to OpenRAID

Thanks for helping. OpenRAID stores people's data, so a few rules matter more
than usual. Please read them before sending a change.

## Ground rules

1. **Never risk data silently.** Anything that formats, erases, rebuilds or
   writes parity goes through *plan → preview → confirm → apply*
   (`storage.Planner`). The preview lists exactly which disks are erased; the
   apply step re-checks the disks right before touching them.
2. **The daemon only runs allow-listed tools** (`internal/sysexec`). Adding a
   command there needs a reason in the code comment. Secrets (passwords) go
   on stdin, never on a command line or in a log.
3. **Settings live on the boot USB** (`/boot/config`), the OS runs from RAM.
   Write to the USB rarely and safely (temp file, fsync, rename). Data that
   changes often belongs on the array or the cache pool — and never in
   SnapRAID parity if it changes after a sync.
4. **Novices first.** Confirmations must not require expert knowledge (no
   typing serial numbers). Explain consequences in plain words.
5. **Light and fast.** Every package in the image and every running service
   has to earn its place. Services start only when a feature is in use.
6. **Be honest about testing.** Results from the Hyper-V/QEMU test VM are
   labelled "VM". Real-hardware behaviour (SMART, spin-down, USB sticks,
   real LANs) is listed separately until someone has checked it.

## Getting started

See [docs/DEVELOPMENT.en.md](docs/DEVELOPMENT.en.md) for the toolchain. In short:

```bash
make dev-api      # Go daemon with mock disks on :8080
make dev-web      # web UI with hot reload on :5173
make test         # go vet, go test, svelte-check, vitest
```

## Tests

- **Unit tests** (`go test ./...`, `npm run check` and `npm test` in `web/`) must pass. New
  behaviour comes with a test; bugs found in a VM get a regression test.
- **VM end-to-end tests** live in `scripts/vm/e2e-*.sh`. They drive a test VM
  (`scripts/vm/vmlib.sh`, Hyper-V on Windows today) and print what they
  check. They destroy the VM's test disks. Build a development image first:
  `make image-dev usb-img vhdx`.
- Development images (`make image-dev`) have a console login and trust the
  developer's update-signing key. Never ship one.

## Changes

- Keep commits focused; the message explains *why*.
- Design decisions are written down in `docs/ko/design-*.md` (Korean for now;
  English versions are planned). Update the design document and the roadmap
  together with the code.
- Documents are Korean by default, with the English version in a separate file
  (`README.md` and `README.en.md`, `docs/ko/install.md` and
  `docs/en/install.md`). Change both. If you write only one of the two
  languages, say so in the pull request.
- User-facing text is Korean first (English later via i18n).
- The project is licensed under **AGPL-3.0**. By contributing you agree that
  your contribution is released under the same license.

## Reporting problems

When something goes wrong on a real machine, the most useful report has the
hardware (board, disks, USB stick), what you did, what you expected, the
dashboard's problem list, and `journalctl -u openraidd -b`.

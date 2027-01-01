[한국어](DEVELOPMENT.md) | **English**

# Development guide

> **Handoff log (required reading, keep it updated):** [docs/ko/handoff.md](ko/handoff.md) (Korean) —
> what was done, what the user asked for and decided, and what is next. Update it with every piece of work.

## Environment

Develop inside **WSL2 (Ubuntu)** or any Linux machine. Keep the repository on the
Linux filesystem (e.g. `~/projects/openraid`), not under `/mnt/c`, or builds get
much slower.

| Tool | Version | Used for |
|---|---|---|
| Go | 1.26+ | daemon and CLI |
| Node.js + npm | 22+ | web UI |
| mkosi, qemu-img, mtools | — | building the OS image (`make image-dev usb-img vhdx`) |
| Hyper-V (Windows host) | — | the test VM that the `scripts/vm/` end-to-end tests drive |

If Go is installed in `~/.local/go`, add it to your shell:

```bash
export PATH="$HOME/.local/go/bin:$HOME/go/bin:$PATH"
```

## Everyday workflow

Two terminals, hot reload for the UI:

```bash
make dev-api      # terminal 1: Go daemon on :8080 with mock disks
make dev-web      # terminal 2: Vite dev server on :5173, proxies /api to :8080
```

Open http://localhost:5173.

Production-like run (daemon serves the built UI itself):

```bash
make run          # http://localhost:8080
```

Against this machine's real disks (read-only, nothing is written):

```bash
make run-host     # storage.backend: host, real CPU/memory metrics
```

All disks show as unassigned and the disk holding the OS is marked as a
system disk. SMART health needs `smartctl` (package `smartmontools`) and
usually root; without it the health column shows "Unknown". Apps and VMs
are sample data here; network information is real.

## Checks

```bash
make test         # go vet, go test, svelte-check, vitest
```

CI runs the same checks on every push and pull request. Once a week it also
builds the OS image twice and compares the results.

The end-to-end tests need the test VM and **erase the VM's test disks**:

```bash
make image-dev usb-img vhdx            # development image for the VM
make test-vm TESTS="shares auth"       # only some; without TESTS all of them
```

Development images have a console login. Never install one on a real machine;
images for real PCs come from `make release-img`.

## The mock backend

`internal/storage/mock` simulates one 8 TB parity disk, three data disks
(8/4/6 TB, one with a SMART warning and one spun down) and an NVMe cache.
Everything in the UI and API can be built against it without real disks.
The real SnapRAID backend implements the same `storage.Backend` interface and is
tested in the VM; a NonRAID one is planned.

## Adding an API endpoint

1. Add the data to the package it belongs to (`internal/apps`, `internal/shares`, …).
2. Register the route in `internal/api/` and add a test.
3. Mirror the response type in `web/src/lib/api.ts`.
4. Call it from a page. Data several components show live goes through
   `web/src/lib/live.svelte.ts`, which polls it once for all of them.

## Conventions

- Commit messages and code comments in English. Documents are Korean by default
  with a separate English file. Issues in either language.
- `gofmt` for Go; tabs for TS/Svelte (see `.editorconfig`).
- Imports from `web/src/lib` use the `#lib/...` alias **with** the `.ts` extension
  (e.g. `#lib/api.ts`), as required by SvelteKit 3's TypeScript setup.

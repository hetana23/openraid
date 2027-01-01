[한국어](../ko/install.md) | **English**

# Installing on a real PC

> Still in development, no release yet. The only real machine running it is one
> home NAS, so your mainboard or network card may be the first of its kind. Do
> not start with disks that hold data you have no other copy of.
> ([What has been tested where](../../README.en.md#what-has-been-tested-where))
>
> The web UI is in Korean for now; Korean labels are given in brackets below.

## What you need

- An x86-64 PC that boots with UEFI, 4 GB of RAM or more
- A USB stick of 4 GB or more (boot and settings; the OS is loaded into RAM at
  boot, so the stick is hardly used afterwards)
- At least one HDD or SSD for data
- Another PC on the same network (for the web UI)

## 1. Make the USB stick

Build the image: `make release-img` → `dist/openraid-<version>.img` (it stops if
the image contains the development login). This is not an ISO but a file written
to the stick as it is, because the settings are kept on the same stick.

- **Linux:** `sudo scripts/create-usb.sh` lists the USB disks, shows a preview
  and writes after you confirm. It refuses the system disk, mounted disks and
  disks that are not USB. If the stick already is an OpenRAID stick, its
  settings (`config/`) are backed up first.
- **Windows / macOS:** write `openraid-<version>.img` to the stick with
  [balenaEtcher](https://etcher.balena.io/) (or Rufus in "DD image" mode).
  Once there are GitHub releases, download `openraid-<version>.img.xz` (files
  above 2 GB cannot be uploaded there). Both programs take it without unpacking.
  `openraid-<version>.img.sha256` is the checksum of the unpacked image.
- **Writing a new version to the same stick** keeps the admin account and the
  settings: they come back at the first boot. To start from scratch, use "Erase
  all settings" in the menu on the monitor. Erase the whole stick before giving
  it away (a quick format leaves the settings on it).

## 2. Boot

1. Make the USB stick the first boot device in the BIOS/UEFI setup. Secure Boot
   is not supported yet: turn it off.
2. With a monitor connected you see the address: `Web UI: https://192.168.x.x/`
   - Menu on the same screen: 1 fixed IP · 2 new admin password · 3 shell ·
     4 restart · 5 shut down · 6 automatic network (DHCP) · 7 firewall off for a
     while · 8 reset the web ports · 9 erase all settings (files stay)
3. Without a monitor, look for a device named `openraid` in your router's pages.

## 3. First setup in the web UI

1. Open `https://<address>/` in a browser on another PC. It warns about the
   certificate at first (the NAS made it itself); continue.
2. **Create the admin account** (password of 8 characters or more). Write down
   the **recovery key**: it is shown only once. Whoever connects first creates
   the account, so do this right after installing. It works only from the same
   local network.
3. Create an array on the **Disks** (디스크) page, or import existing disks.
4. Create users and shared folders on the **Shares** (공유폴더) page, then open
   `\\<address>\<share>` in Windows Explorer.

## Accounts

| Account | Default |
|---|---|
| Web UI admin | None: created at the first visit. If you forget the password, use the recovery key under "비밀번호를 잊었어요" on the login page |
| Linux root | **Cannot log in** (locked). `3 Shell` in the menu on the monitor gives a command line (asks for the admin password once there is an admin account) |
| SSH | Off. Turn it on under Settings › Terminal (설정 › 터미널), with the admin password or public keys |
| Share (SMB) users | None: created on the Shares page |

Development images (`make image-dev`) have the console login `root / openraid`
and show "DEVELOPMENT IMAGE" on the console. Do not use them for a real install.

## When the boot USB stick fails

Your files are still on the disks. If you downloaded the settings beforehand
under **Settings › Backup and restore** (설정 › 백업·복원):

1. Make a new stick as for a first install, boot it and create the admin account.
2. With all array disks connected, choose the backup file under **Settings ›
   Backup and restore** and restore it.
3. After a few seconds the array and the shares are back. No disk is formatted.

Fixed IP, firewall and web UI ports have to be set again.

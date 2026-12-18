# The QEMU driver

`--driver qemu`

The QEMU driver runs builds inside a full virtual machine using QEMU's
system emulation. It uses a two-VM topology: a relay VM (Alpine Linux)
provides the network bridge, and a build VM (your target OS) connects only
through the relay. Network isolation is topological — the build VM's sole
network path passes through the relay.

The driver is the program `warden-driver-qemu`, which `warden` runs through
the driver contract. `warden` finds it on `PATH`, else beside itself, and
then runs it in place of the copy linked into `warden`, which is frozen;
`warden driver list` shows which runs
([Where a driver comes from](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/drivers.md#where-a-driver-comes-from)).
[Installation](installation.md) builds it with `warden` beside it.

## Requirements

- `qemu-system-aarch64` and `qemu-img`
- Works on arm64 hosts: macOS (HVF acceleration), Linux (KVM), or any host
  with TCG emulation (slow). x86_64 guests are not supported yet: the VMs use
  the arm64 `virt` machine type.

## Installation

macOS:
```sh
brew install qemu
```

Linux (Debian/Ubuntu):
```sh
apt install qemu-system-arm qemu-utils
```

Linux (Fedora/RHEL):
```sh
dnf install qemu-system-aarch64 qemu-img
```

## Setup

Build the relay VM's assets (kernel + initramfs) and the build VM's
direct-boot initramfs, in this repository:
```sh
make assets
```

It builds the relay VM from buildwarden's `tools/relay-vm` at the kit pin, in
a scratch copy (`.tmp/relay-vm`), then the build VM's initramfs from
`tools/build-vm`, which takes its kernel modules from that build's cache
(`RELAY_CACHE`, by default `.tmp/relay-vm/.cache`). It puts them in `dist/`
beside `warden-driver-qemu`, under the names the driver looks for:
`relay-vm-vmlinuz`, `relay-vm-initramfs.cpio.gz`, `build-vm-vmlinuz` (the
same kernel), `build-vm-initramfs.cpio.gz` and its link-channel stamp. The
driver finds them beside itself, else in a buildwarden source tree above it.

The relay's DNS resolvers go in its claim: `[vm] dns` when set, else the
host's `/etc/resolv.conf` (the primary resolvers macOS writes there, or a
Linux host's), leaving out loopback and link-local servers (they would be the
relay VM's own), QEMU user-mode NAT's `10.0.2.0/24` and the build link. With
none left the build is refused before any VM boots, naming each server, with
the fix (an off-host DNS server, or `[vm] dns`). The relay initramfs needs no
rebuild for this.

## Cloud Images

The QEMU driver uses QCOW2 cloud images as the build environment. Supported
FROM image names that auto-resolve to cloud images:

| FROM value | Image |
|---|---|
| `alpine` | Alpine latest |
| `alpine:3.21` | Alpine 3.21 |
| `ubuntu` | Ubuntu latest LTS |
| `ubuntu:24.04` | Ubuntu 24.04 |
| `debian` | Debian stable |
| `debian:bookworm` | Debian Bookworm |

Images are cached in `~/.cache/warden/images/` after first download.

## Examples

Build with an explicit image path:
```sh
warden build --driver qemu --image ~/.cache/warden/images/alpine.qcow2 .
```

Build using a Dockerfile with FROM auto-resolution:
```sh
warden build --driver qemu examples/Dockerfile.apk
```

The Dockerfile's `FROM alpine:3.21` line resolves to the cached Alpine QCOW2
image automatically.

## Windows guests

```sh
warden image prepare --driver qemu --os windows --source Win11_Arm64.iso
```

Windows images are made in two stages. The install stage runs an unattended
install from the ISO with no network and ends in `sysprep /generalize`, leaving
a generalized base like Microsoft's evaluation VHDs; it is redone only with
`--force` or a new ISO. The prepare stage then boots an overlay of that base
once with no network through OOBE and the same tuning as Hyper-V, registers
the `warden-run` startup task, and powers off; builds boot a throwaway child of
that layer as SYSTEM. With no `--source`, `image prepare` only re-prepares,
and builds start that in the background once the layer is
`[driver] image_refresh_after` old, or `[driver.qemu] image_refresh_after`
for this driver alone (see the
[Hyper-V section](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/drivers.md#hyper-v-driver)
for the evaluation grace rules, which are the same, and the same report of a
re-prepare that cannot start). The background re-prepare is
`warden-driver-qemu image-prepare`, with its log in
`~/.cache/warden/images/prepare-windows-<arch>.log` and its result in
`prepare-windows-<arch>.result.json` beside it.
[`tools/win-image-prep`](../tools/win-image-prep/README.md) notes how the
install media are prepared.

## Watching a build VM

Two environment variables, for debugging, let you watch the build VM (not the
relay VM), the only way to see a Windows guest, which writes nothing to the
serial console:

- `WARDEN_QEMU_BUILD_VNC`: a VNC display, given to QEMU's `-vnc`, such as
  `127.0.0.1:1` or `unix:vnc.sock`, with QEMU's options after a comma
  (`unix:vnc.sock,lossy=on`).
- `WARDEN_QEMU_BUILD_MONITOR`: the path of a unix socket QEMU's HMP monitor
  listens on (`-monitor unix:<path>,server,nowait`).

A relative socket path in either is relative to the directory `warden` runs
in, which the driver shares: the driver makes it absolute against that
directory before it reaches QEMU, which runs in the build's work directory.
That absolute path must fit a unix socket path, at most 103 bytes on macOS and
107 on Linux, and hold no comma, which QEMU reads as the start of its options.
QEMU refuses a path that does not fit and the build VM never starts, but the
driver does not notice: QEMU's error (`UNIX socket path '...' is too long`, or
an option it cannot parse) is shown only when `warden` runs with `-v`
(`--verbose`), and otherwise nothing is printed and the build waits until
`--timeout` expires or it is interrupted (Ctrl-C). Give a shorter absolute
path, such as one under `/tmp`.

## Cleaning up

`warden clean --driver qemu` reaps each dead build of the driver: its run
process, when it is still the build's, its QEMUs and its work directory, each
reported on a line of its own (`Removing the build's QEMU, process <pid>
(<executable>)`, `Removing <dir>`). A directory a `--keep-vms` build left is
not a dead build's and is kept. On Windows, which is not a host the driver
supports, builds run but a killed build cannot be reaped: the driver does not
look processes up there, and `warden clean` exits 1 for it.

## How it works

`warden` runs `describe`, then a probe of `run`, then `run` in its own
process group. `doctor`, `image-prepare`, `image-list` and `image-verify`
are the driver's commands; the driver lists no `setup` and no `clean`.

```
run (warden-driver-qemu, one process per build):
    request := the start message, start.vm, and image_refresh_after and
        image_min_grace from the driver's settings
    Preflight: qemu-system-<host arch> and qemu-img on PATH, a build link no host
        interface holds, the relay's resolvers
    save state {run: pid, start time, executable; tmp_root}
        (no run where the driver does not look processes up: Windows)
    work dir := <tmp_root>/warden-qemu-<build id>-XXXX
    resolve the build VM: direct boot (assets beside the driver), a cloud image or
        --image with an overlay and a CIDATA seed, or a Windows layer (a due refresh
        starts the detached image-prepare below)
    relay initrd := relay base initramfs + the relay beside the driver, in the work dir
    each QEMU runs in the work dir, in its own process group, with its pid file there
        (<work dir>/relay.pid, build.pid), and names the stream socket between them
        as vlan.sock, relative to the work dir: a unix socket path is short
    start the relay QEMU, serving vlan.sock; claim it at its loopback-forwarded port
    start the build QEMU on vlan.sock; started; wait for stop or end of input
    stop both QEMUs (SIGTERM, then kill after 5 s); remove the work dir unless kept

reap <build id> (state file):
    no state -> removed 0
    run process alive with the recorded start time and executable -> SIGKILL, wait
    each qemu-system-* process whose command line names <tmp_root>/warden-qemu-<id>-
        -> SIGKILL, wait
    each <tmp_root>/warden-qemu-<id>-* -> remove

refresh, from run, when the prepared Windows layer is due and its lock is free:
    write <cache>/images/prepare-windows-<arch>.request.json
    start <own executable> image-prepare, detached, request on stdin,
        result to prepare-windows-<arch>.result.json, output to prepare-windows-<arch>.log
    report it on progress; the build continues on the current layer
```

A kill in `reap` waits up to 10 seconds for the process to be gone; what it
could not look at, kill or remove is exit 1, naming it, with the fix. When
`warden` dies, the end of the driver's input starts the teardown, which stops
both QEMUs. When the driver dies or hangs, the QEMUs live on in their own
process groups until `warden` reaps, or the next `warden clean` does.

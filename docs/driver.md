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
- A macOS or Linux host: on Windows the driver refuses builds and `doctor`
  ([The build link](#the-build-link)); use the hyperv driver there.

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

A `FROM` whose argument starts with `.` or `/` is a host path, not an image
name: `/work/base.qcow2`, `./base.qcow2`, `../base.qcow2` and `.base.qcow2`
alike, a relative one taken against the directory `warden` runs in. It means
exactly what `--image` with that path means, and is judged and refused the
same way, naming `(FROM)` where `--image`'s refusal names `(--image)`
([The build link](#the-build-link)). A file in the current directory is
`./<file>`: a bare name (`FROM base.qcow2`) is never a path, and one that
names no catalog image boots as if there were no `FROM`. `--image` beside a
host-path `FROM` is refused, since both would name the build's image;
`--image` beside a catalog `FROM` wins.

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

`WARDEN_QEMU_BUILD_VNC` and `WARDEN_QEMU_BUILD_MONITOR`, which once gave the
build VM a VNC display and a QEMU monitor, are refused: each is an endpoint
on the host that acts on the build VM, which any process of the user could
reach, so a build with either set (and not empty) is refused before anything
is created ([The build link](#the-build-link)).

## The build link

A build's only network path is its build link to its own relay (DRV-79). In
this driver every configuration keeps it by construction (DRV-80): nothing of
the build's paths is made by the host or the operator, outlives the build or
holds an endpoint of the host. So no configuration has a part, there is no
per-build check, and `warden doctor` checks no part and needs no privilege.

- **Direct boot, a cached catalog image and a Windows prepared layer.** The
  build VM's one NIC is one end of a socket pair the driver makes for the
  build. The pair has no name; both ends are close-on-exec, the build's relay
  QEMU inherits one and the build QEMU the other, each by descriptor, and the
  driver closes each once its QEMU has started. No other process can connect
  to the link or inherit either end, and nothing of it is left after the
  build.
- **`--image <file>` and a host-path `FROM`.** The same link, once the driver
  has judged the image's backing chain, element by element and before
  anything opens it: each element a plain local file (no `nbd:`, `http:`,
  `json:` or other protocol, no device), in qcow2 or raw format as the
  element above it names it (one with no named format, which QEMU would
  probe, is refused), with no external data file, and outside every qemu
  build's work directory (`warden-qemu-<id>-*`, symbolic links resolved);
  the image itself qcow2. It is then only read, as a cached image is: it
  reaches no endpoint and holds nothing of another build. Its content is the
  operator's, or for a `FROM` the Containerfile author's, who can choose any
  file the user can read as a raw element of its chain: an accepted risk, as
  with `--image`.

What the guarantee names, for this driver (DRV-83):

- **The host** is the machine the driver runs on: every address it holds and
  every process on it, other builds' relay QEMUs' forwarded claim ports on
  its loopback among them.
- **Another build** is another qemu build's two VMs and its work directory,
  whether it runs alongside, ran before or was kept (`--keep-vms`).
- **The build VM's paths**: its only network path is its NIC, the socket pair
  to its relay VM; its disks are its own overlay over a base no build writes,
  and its own seed; its serial console is output the driver only reads. Its
  devices are those disks, that NIC and an entropy source: no display,
  monitor, shared folder or host socket.

Refused before anything is created, with exit 1 and a fixable error:

- `WARDEN_QEMU_BUILD_VNC` or `WARDEN_QEMU_BUILD_MONITOR` set: `WARDEN_QEMU_BUILD_VNC
  is set: a VNC display reaches into the build VM from the host, which the
  build link does not allow`, `fix: unset WARDEN_QEMU_BUILD_VNC`.
- An image whose chain the judge refuses, `build image <path> (--image):
  <cause>`, where the cause is `"<name>", the backing file of <element>, is
  not a plain file on this host`, `<element> is in vmdk format, and only
  qcow2 and raw are accepted`, `<element> has no format that <parent> names
  for it, so QEMU would probe it`, `<element> has an external data file
  (<path>)` or `<element> is in a qemu build's work directory (<dir>)`, with
  `fix: pass a single local file, which qemu-img convert -O qcow2 <path> <new
  file> makes` (outside any work directory, for the last); a missing file,
  `build image <path> (--image): no such file`, `fix: correct the path (a
  relative path is taken against the directory warden runs in)`; a file that
  is not qcow2, `build image <path> (--image): not a qcow2 image`, `fix:
  qemu-img convert -O qcow2 <path> <new file>`. A host-path `FROM` reads the
  same with `(FROM)`.
- `--image` with a host-path `FROM`: `--image <a> and the Containerfile's
  FROM <b> both name the build's image`, `fix: drop --image, or the host path
  from the FROM line`.
- A Windows host, in `run`, its probe and `doctor`: `the qemu driver runs
  builds on macOS and Linux only: on Windows it cannot give the build VM its
  link to the relay as an inherited socket`, `fix: use the hyperv driver on
  Windows (--driver hyperv)`.

The relay's limit. The relay VM's upstream is QEMU's user network, on which
`10.0.2.2` is the host's loopback, and a relay refuses only its own build
link. So through its relay a build reaches the host's loopback services, its
LAN and `169.254.169.254`, each recorded in the ledger: that is the relay's
reach, not the build link's (bounding it is `relay-refuses-self-dial`).
Another build's relay, at its forwarded claim port on the host's loopback,
answers nothing once that build is claimed; in the moment before its claim,
its claim listener answers and asks for its token.

Validated natively on macOS with `make build-link` in this repository, after
`make build` and `make assets`, without root: DRV-83's cases in four
configurations (`direct`, `cached` from `alpine:3.21`, `image` with
`--image`, and `from-path` with a host-path `FROM`), and each refusal above.
It prints one line per case, configuration and target, `<case id>
<configuration> <what> : <result>`, and one per refusal, `refuse <what> :
<result>`; it exits 0 when no line fails, 1 when one does, 2 when it cannot
start; its evidence, under `dist/build-link-evidence/<UTC time>/` or
`BUILD_LINK_OUT`, names the host's macOS and QEMU versions and the images
used. It is not yet validated on a Linux host or with a Windows guest.

## Cleaning up

`warden clean --driver qemu` reaps each dead build of the driver: its run
process, when it is still the build's, its QEMUs and its work directory, each
reported on a line of its own (`Removing the build's QEMU, process <pid>
(<executable>)`, `Removing <dir>`). A directory a `--keep-vms` build left is
not a dead build's and is kept. On Windows, which is not a host the driver
supports, it refuses builds, and `warden clean` exits 1 for it: the driver
does not look processes up there.

## How it works

`warden` runs `describe`, then a probe of `run`, then `run` in its own
process group. `doctor`, `image-prepare`, `image-list` and `image-verify`
are the driver's commands; the driver lists no `setup` and no `clean`.

```
run (warden-driver-qemu, one process per build):
    request := the start message, start.vm, and image_refresh_after and
        image_min_grace from the driver's settings
    Preflight, in the probe too, each a refusal before anything is created
        (warden's probe carries no FROM, so a FROM is judged in run alone):
        on Windows -> refuse
        WARDEN_QEMU_BUILD_VNC or WARDEN_QEMU_BUILD_MONITOR set -> refuse
        --image and a host-path FROM (its argument starts with . or /) -> refuse
        the image is --image, else a host-path FROM:
            missing, or not qcow2 -> refuse
            for each element of its backing chain, top first, opening only that file:
                refuse a protocol or a non-file, a format but qcow2 or raw (or none
                    named), a data file, a qemu build's work directory (symlinks
                    resolved)
                next: its backing file in its named format; a relative name is
                    appended to the element's path up to its last /, uncleaned,
                    as QEMU does, so a .. after a linked directory resolves as
                    the kernel resolves it
        else a FROM that is not a host path is resolved as a catalog name
        qemu-system-<host arch> and qemu-img on PATH, a build link no host
        interface holds, the relay's resolvers
    save state {run: pid, start time, executable; tmp_root}
    work dir := <tmp_root>/warden-qemu-<build id>-XXXX
    resolve the build VM: direct boot (assets beside the driver), a cloud image or
        --image with an overlay and a CIDATA seed, or a Windows layer (a due refresh
        starts the detached image-prepare below)
    relay initrd := relay base initramfs + the relay beside the driver, in the work dir
    the link := a socket pair, both ends close-on-exec, with no name
    each QEMU runs in the work dir, in its own process group, with its pid file there
        (<work dir>/relay.pid, build.pid), and inherits its end of the link at fd 3,
        its NIC's stream backend
    start the relay QEMU with its end; close that end; claim it at its
        loopback-forwarded port
    start the build QEMU with the build's end; close that end; started; wait for
        stop or end of input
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

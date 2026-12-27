# The QEMU driver

`--driver qemu`

The QEMU driver runs builds inside a full virtual machine using QEMU's
system emulation. It uses a two-VM topology: a relay VM, the minimal Linux VM
of a [relay release](#the-relay), and a build VM (your target OS) that
connects only through the relay. Network isolation is topological — the build VM's sole
network path passes through the relay.

The driver is the program `warden-driver-qemu`, which `warden` runs through
the driver contract. `warden` finds it on `PATH`, else beside itself, and
then runs it in place of the old copy compiled into `warden`, which is frozen;
`warden driver list` shows which runs
([Where a driver comes from](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/drivers.md#where-a-driver-comes-from)).
[Installation](installation.md) takes it from a release, or builds it with
`warden` beside it. It is one file: what it puts into a build VM is embedded in it when it is built
([Setup](#setup)), so it can be copied anywhere by itself.

## Requirements

- An arm64 Mac (HVF acceleration), or an x86-64 or arm64 Linux host (KVM).
  The VMs have the host's architecture: QEMU's `virt` machine on arm64, `q35`
  on x86-64. Intel Macs are not supported.
- `qemu-system-aarch64` or `qemu-system-x86_64`, the host's, and `qemu-img`.
- On Linux, `/dev/kvm` that your user can read and write (the `kvm` group). A
  host with none runs the VMs under QEMU's own emulation, slowly, with a
  warning; one that is there and cannot be opened is refused.
- For builds from a disk image (a `FROM`, `--image`), UEFI firmware: on macOS
  it comes with QEMU; on Linux it is OVMF on x86-64 and AAVMF on arm64, each a
  package below. A direct-boot build and the relay VM need none.
- `warden` later than 0.7.0-dev.8: that one and any older one refuse the
  driver, whose `describe` states its host, its guests and the programs above
  in fields they do not know. `make build` builds one at the kit pin.
- A macOS or Linux host: on Windows the driver refuses builds and `doctor`
  ([The build link](#the-build-link)); use the hyperv driver there.

## Installation

macOS:
```sh
brew install qemu
```

Linux (Debian/Ubuntu):
```sh
apt install qemu-system-x86 qemu-utils ovmf               # x86-64
apt install qemu-system-arm qemu-utils qemu-efi-aarch64   # arm64
```

Linux (Fedora/RHEL):
```sh
dnf install qemu-system-x86 qemu-img edk2-ovmf            # x86-64
dnf install qemu-system-aarch64 qemu-img edk2-aarch64     # arm64
```

## Setup

Take the driver from a [release](installation.md#from-a-release), or build it in
this repository:
```sh
make build
```

`make build` makes the driver's five guest files, for the architecture the driver is
built for, and embeds them in `dist/warden-driver-qemu`:

- `warden-io` for Linux guests and for Windows guests, from the kit pin;
- the direct-boot build VM's kernel and initramfs, and the initramfs's
  link-channel stamp. [`tools/build-vm`](../tools/build-vm/) makes them from
  Alpine's `linux-virt` kernel and busybox, each downloaded once at a version
  and a SHA-256 pinned there per architecture.

`make assets` makes the five files alone. The driver takes them from itself
and looks nowhere else: not beside itself, in a cache or in a source tree. One
built without them, by a plain `go build`, refuses every build and `doctor`:

```
[warden] ERROR: this warden-driver-qemu was built without its guest files
  To fix: build it with 'make build' in buildwarden-driver-qemu, which embeds them
```

There is nothing to build for the relay: the driver takes
[a release of it](#the-relay).

A direct-boot build boots copies of the kernel and initramfs that the driver
writes into the build's work directory, which go with it. So `warden inspect
--verify-disks` shows both as `[missing]` after the build, unless it ran with
`--keep-vms`. That is no failure: the ledger holds their digests, and
`warden image verify` does not list them.

The relay's DNS resolvers go in its claim: `[vm] dns` when set, else the
host's `/etc/resolv.conf` (the primary resolvers macOS writes there, or a
Linux host's), leaving out loopback and link-local servers (they would be the
relay VM's own), QEMU user-mode NAT's `10.0.2.0/24` and the build link. With
none left the build is refused before any VM boots, naming each server, with
the fix (an off-host DNS server, or `[vm] dns`).

## The relay

The relay VM is the `linux-vm/v1` entry of a
[buildwarden-relay](https://github.com/buildwarden/buildwarden-relay) release:
a kernel and an initramfs whose one service is the relay. The driver runs one
release unless you name another, `v1.0.0-dev.1`, which it downloads once into
`~/.cache/warden` and says so:

```
[warden] Downloading relay 1.0.0-dev.1 from https://github.com/buildwarden/buildwarden-relay/releases/download/v1.0.0-dev.1/
```

These keys, in `[driver.qemu]` for this driver alone or in `[driver]` for
every driver that reads them, choose the relay and the size of its VM
([Configuration](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md)
has what each accepts):

| Key | Default | Accepts |
|---|---|---|
| `relay_source` | The release above | An `https` URL or a path of a release |
| `relay_shapes` | `["linux-vm/v1"]` | `linux-vm/v1`, the one entry this driver runs |
| `relay_verify` | `none` | `none`, `manifest`, or `sha256:<hex>` of the release's manifest |
| `relay_memory_mb` | What the release states: 512 in the one above | From that figure to the host's memory |
| `relay_cpus` | 4, or half the host's CPUs, rounded up, whichever is lower | 1 to 32 |

```toml
[driver.qemu]
relay_source = "/srv/relay/v1.0.0-dev.1"
relay_verify = "manifest"
relay_memory_mb = 1024
relay_cpus = 2
```

A source that cannot be read, a check that fails and a size out of its range
are each an error before any VM starts: no other source is tried, and no size
is raised or lowered to fit. `relay_cpus` may be more than the host has; QEMU
runs it. `warden doctor --driver qemu` checks the keys without downloading, so
what depends on the release, `relay_memory_mb`'s least value among it, is
checked by the build. To use a release with no network, download its files
into a directory and name it as `relay_source`.

The files are copied into the build's work directory before they are checked,
and QEMU boots the copies.

This release also takes `[relay] trailing_download_timeout_seconds`, how long
the relay waits, when a build completes, for downloads still running
([Configuration](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md#downloads-still-running-when-a-build-completes-relay-trailing_download_timeout_seconds)).
With an older one in `relay_source`, a build that sets it stops at the claim.

**`relay.log`**, in the build's output directory, is the relay VM's console:
its kernel's lines, the relay's own, and what its QEMU wrote to standard
error. `-v` shows it as it comes. The build's claim token, which the kernel
prints with its command line, is written as `<claim token>`.

A relay VM that stops before it is claimed ends the build at once, with the
last lines of its console:

```
[warden] ERROR: the relay exited before it was claimed: the relay VM stopped (it powered off): <the console's last lines>; its console is in <output>/relay.log
```

`(QEMU exit status 1)` in place of `(it powered off)` is a QEMU that refused
to start or failed; its own message is among the lines.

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

Also refused before any VM boots:

- `/dev/kvm is not usable by this user: <error>`, `fix: add your user to the
  kvm group (sudo usermod -aG kvm $USER) and log in again`.
- For a disk image, `no UEFI firmware for <arch> found (looked for <paths>)`,
  with the package to install.

**What a build reaches through its relay** is the relay's reach, not the
build link's. The relay VM's upstream is QEMU's user network, on which
`10.0.2.2` is the host's loopback. The relay answers `502` for loopback,
private and link-local addresses and the cloud metadata addresses, so a build
does not reach the host's loopback, another build's forwarded claim port
there, the LAN or `169.254.169.254`; nor any IPv6 address, which the relay VM
has none of. Each attempt is in the ledger.

- **Your host's own public address is reached.** An address of the host that
  is not private (a server's public IPv4, or a VPN's address in
  `100.64.0.0/10`) is an upstream like any other: a build reaches what the
  host listens on there, from inside the host's firewall, and the ledger
  records it. Bind a service that no build may reach to the host's loopback.
- **`[vm] upstream_allow`** lets builds reach the private addresses it lists
  ([Configuration](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md#private-addresses-a-build-may-reach-vm-upstream_allow)).
  List a service's own address. `10.0.2.2` opens every service on the host's
  loopback, whatever its port.

Validated natively on macOS with `make build-link` in this repository, after
`make build`, without root: DRV-83's cases in four
configurations (`direct`, `cached` from `alpine:3.21`, `image` with
`--image`, and `from-path` with a host-path `FROM`), what the relay carries
with `upstream_allow = ["10.0.2.2"]` (`upstream-allow`), and each refusal of
the build link above. A host's address that is not private has a line that
says it is carried and recorded.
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
        no guest files embedded -> refuse
        qemu-system-<host arch> and qemu-img on PATH, /dev/kvm usable when there
        is one, a build link no host interface holds, the relay's resolvers
        the relay's five keys, and its VM's size but what depends on the release;
            nothing is downloaded
    save state {run: pid, start time, executable; tmp_root}
    work dir := <tmp_root>/warden-qemu-<build id>-XXXX
    resolve the build VM, its guest files the embedded ones:
        direct boot: the initramfs's stamp is not this kit's channel -> refuse;
            kernel, initramfs -> <work dir>/build-vm-vmlinuz,
            build-vm-initramfs.cpio.gz, hashed for the claim on every build
        a cloud image or --image: an overlay, a CIDATA seed with the Linux
            warden-io and the host's UEFI firmware (none found -> refuse)
        a Windows layer: an overlay and a seed with the Windows warden-io (a due
            refresh starts the detached image-prepare below)
    relay := the linux-vm/v1 entry of relay_source, copied into the work dir and
        checked as relay_verify says
    size := the relay VM's memory and CPUs, from the keys and the release -> or refuse
    the link := a socket pair, both ends close-on-exec, with no name
    each QEMU runs in the work dir, in its own process group, with its pid file there
        (<work dir>/relay.pid, build.pid), and inherits its end of the link at fd 3,
        its NIC's stream backend
    start the relay QEMU with its end: the release's kernel and initramfs, the
        command line console=<tty> panic=-1 warden.claim_token=<token>, -no-reboot;
        its console, token replaced, -> <output>/relay.log
    close that end; claim it at its loopback-forwarded port; a relay QEMU that ends
        before the claim returns -> report it, with its console's last lines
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

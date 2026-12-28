# Installation

The driver is one file, which a [release](#from-a-release) has ready for each
host, or which is [built from this repository](#from-source). Either way it
needs QEMU on the host.

## QEMU driver

On an arm64 Mac, or an x86-64 or arm64 Linux host, it requires
`qemu-system-{arch}` and `qemu-img`, and on Linux UEFI firmware for builds from
a disk image ([Requirements](driver.md#requirements)):

```sh
# macOS (arm64)
brew install qemu

# Linux (Debian/Ubuntu), x86-64
apt install qemu-system-x86 qemu-utils ovmf

# Linux (Debian/Ubuntu), arm64
apt install qemu-system-arm qemu-utils qemu-efi-aarch64

# Linux: your user must be able to open /dev/kvm
sudo usermod -aG kvm $USER       # then log in again
```

## From a release

It needs `warden` later than v0.7.0-dev.9, and no Go. For a build to take an
image by name (`--image ubuntu:24.04`), it needs `warden` later than
v0.7.0-dev.10: with an older one a build takes a file only, and a name ends in
`no such file` ([Cloud Images](driver.md#cloud-images)). Take your host's file from
the [releases](https://github.com/buildwarden/buildwarden-driver-qemu/releases),
and its registry entry, which has the file's digest:

| Host | `host` below |
|---|---|
| macOS on Apple silicon | `darwin-arm64` |
| Linux on x86-64 | `linux-amd64` |
| Linux on arm64 | `linux-arm64` |

```sh
version=v1.0.0-dev.1
host=darwin-arm64
base=https://github.com/buildwarden/buildwarden-driver-qemu/releases/download/$version
curl -fLO $base/warden-driver-qemu-$host
curl -fLO $base/registry-entry-qemu-$host.json
grep "sha256:$(shasum -a 256 warden-driver-qemu-$host | cut -d' ' -f1)\"" registry-entry-qemu-$host.json
```

The last line prints the entry's `location` when the file has the digest there,
and nothing when it has not (`sha256sum` does as well as `shasum -a 256`). The
digest shows that the file is the one released, not who made it: nothing is
signed. Then save the file as `warden-driver-qemu` beside `warden`, or in a
directory on `PATH`:

```sh
chmod +x warden-driver-qemu-$host
mv warden-driver-qemu-$host "$(dirname "$(command -v warden)")/warden-driver-qemu"
warden driver list               # qemu: this file, not "linked", warden's old copy
warden doctor --driver qemu
```

A Mac refuses to run the file when a browser downloaded it, as it is not
notarized. One that `curl` downloaded runs.

No build has been run on an arm64 Linux host: that file passed the driver
contract's static checks on one, and nothing more.

## From source

This builds the driver with `warden` beside it, both at the kit pin: the
version of `github.com/buildwarden/buildwarden` that `go.mod` requires.

Building needs Go (the version `go.mod` names), `curl`, `cpio`, `gzip`, `tar`
and `sha256sum` or `shasum`, and the first time the network: `make build`
downloads the build VM's kernel and busybox once.

### First-time QEMU Setup

```sh
make build                       # dist/: the driver, with its guest files, and warden
dist/warden doctor --driver qemu
dist/warden driver list          # qemu: beside warden
```

`dist/warden` finds `dist/warden-driver-qemu` beside itself and runs it. The
driver is one file, about 43 MB for x86-64 Linux and 39 MB for an arm64 Mac:
to install it elsewhere, copy it beside another `warden` or into a directory on
`PATH`. It says that its version is `dev`; `make build VERSION=<version>` gives it
another. `GOOS` and `GOARCH` build it for another host.

## The relay

The relay is not built: the first build downloads the driver's relay release
into `~/.cache/warden`. For a host with no way to it, see `relay_source` in
[The relay](driver.md#the-relay).

## Upgrading

A build refuses a direct-boot initramfs whose link-channel stamp is missing
or stale, and `warden doctor --driver qemu` reports it, naming the rebuild:
`make build in buildwarden-driver-qemu`.

A driver from before it was one file read `build-vm-*` and `warden-io-*` beside
itself in `dist/`. Nothing reads them now, and they can be removed; `warden
image verify` then names each of the kernel and initramfs it had recorded
`missing` once.

A driver from before it ran a relay release left `relay-vm-vmlinuz`,
`relay-vm-initramfs.cpio.gz` and `warden-relay-linux-*` in `dist/`: nothing
reads them, and they can be removed.

`warden` also has an old copy of the qemu driver compiled into it, which is
frozen and gets no changes. It runs that copy only when it finds no
`warden-driver-qemu`, and the copy boots VMs on arm64 hosts only. Put this
repository's driver beside `warden`, or on `PATH`, to run it instead.

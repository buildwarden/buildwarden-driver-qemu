# Installation

The driver is built from this repository with `warden` beside it, both at
the kit pin: the version of `github.com/buildwarden/buildwarden` that
`go.mod` requires.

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

Building needs Go (the version `go.mod` names), and the boot assets need
`curl`, `cpio`, `gzip`, `tar` and `sha256sum` or `shasum`.

## First-time QEMU Setup

```sh
make build                       # dist/: the driver, warden, the guest binaries
make assets                      # dist/: the build VM's kernel and initramfs
dist/warden doctor --driver qemu
dist/warden driver list          # qemu: beside warden
```

`dist/warden` finds `dist/warden-driver-qemu` beside itself and runs it, and
the driver finds its boot assets and guest binaries beside itself. To install
them elsewhere, copy the whole of `dist/` together.

The relay is not built: the first build downloads the driver's relay release
into `~/.cache/warden`. For a host with no way to it, see `relay_source` in
[The relay](driver.md#the-relay).

## Upgrading

A build refuses a direct-boot initramfs whose link-channel stamp is missing
or stale, and `warden doctor --driver qemu` reports it, naming the rebuild:
`make assets in buildwarden-driver-qemu`.

A driver from before it ran a relay release left `relay-vm-vmlinuz`,
`relay-vm-initramfs.cpio.gz` and `warden-relay-linux-*` in `dist/`: nothing
reads them, and they can be removed.

A `warden` that finds no `warden-driver-qemu` runs the copy of the driver
linked into it, which is frozen and gets no changes. Put this repository's
driver beside `warden`, or on `PATH`, to run it instead.

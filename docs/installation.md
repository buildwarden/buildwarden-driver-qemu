# Installation

The driver is built from this repository with `warden` beside it, both at
the kit pin: the version of `github.com/buildwarden/buildwarden` that
`go.mod` requires.

## QEMU driver

Requires `qemu-system-{arch}` and `qemu-img`:

```sh
# macOS
brew install qemu

# Linux (Debian/Ubuntu)
apt install qemu-system
```

Building needs Go (the version `go.mod` names), and the boot assets need
`curl`, `cpio`, `gzip`, `tar` and `sha256sum` or `shasum`.

## First-time QEMU Setup

```sh
brew install qemu                # macOS (or apt install qemu-system on Linux)
make build                       # dist/: the driver, warden, the guest binaries
make assets                      # dist/: the relay VM's kernel and initramfs, the build VM's initramfs
dist/warden doctor --driver qemu
dist/warden driver list          # qemu: beside warden
```

`dist/warden` finds `dist/warden-driver-qemu` beside itself and runs it, and
the driver finds its boot assets and guest binaries beside itself. To install
them elsewhere, copy the whole of `dist/` together.

## Upgrading

A build refuses a direct-boot initramfs whose link-channel stamp is missing
or stale, and `warden doctor --driver qemu` reports it, naming the rebuild:
`make assets in buildwarden-driver-qemu`. The relay initramfs and the kernel
need no rebuild for it.

A `warden` that finds no `warden-driver-qemu` runs the copy of the driver
linked into it, which is frozen and gets no changes. Put this repository's
driver beside `warden`, or on `PATH`, to run it instead.

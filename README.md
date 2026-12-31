# buildwarden-driver-qemu

The BuildWarden qemu driver: one driver, as its own binary that speaks the driver contract (seam 9), built on the kit.

This repository is one component of BuildWarden's componentization program,
which splits the project into components that meet only at written seams. The
umbrella design says where the program ends, which component holds what, and
the order of the phases:

- [Componentization](https://github.com/buildwarden/buildwarden/blob/main/docs/design/componentization.md)
- [Program north star](https://github.com/buildwarden/buildwarden/blob/main/docs/design/program-north-star.md)
- The seam specifications and their conformance suites:
  [`buildwarden/buildwarden-specs`](https://github.com/buildwarden/buildwarden-specs)

## What it holds

- `cmd/warden-driver-qemu`: the driver, a binary `warden` runs through the
  driver contract, built on the kit;
- `internal/qemu`: its code, with its tests, and in `guestfiles` the files it
  embeds for its build VMs;
- `tools/build-vm`: the script that builds the direct-boot build VM's kernel
  and initramfs, and the source of what they hold, which each release offers;
  `tools/win-image-prep`: notes on the Windows install media;
- `tools/statement`: what the driver states of itself on each released host;
- `tools/build-link`: `make build-link`, the native proof of the build link
  ([The build link](docs/driver.md#the-build-link));
- `docs/`: the [driver's guide](docs/driver.md), its
  [installation](docs/installation.md) and [how it is released](docs/releasing.md).

`go.mod` requires `github.com/buildwarden/buildwarden` at a commit, the kit
pin. `warden`, `warden-io` and the contract's conformance suite are taken
from that pin too, never from a checkout. The relay is a release of
[`buildwarden/buildwarden-relay`](https://github.com/buildwarden/buildwarden-relay),
which the driver downloads ([The relay](docs/driver.md#the-relay)).

## Installing

`warden` later than v0.7.0-dev.10 downloads the driver when a build needs it, and
`warden driver install qemu` installs it at any time; v0.7.0-dev.10 must also be
told the registry:
[Installation](docs/installation.md#first-time-qemu-setup). Each
[release](https://github.com/buildwarden/buildwarden-driver-qemu/releases)
has it as one file per host.

## Building

On an arm64 Mac, or an x86-64 or arm64 Linux host, with QEMU and Go:

```sh
make build    # dist/: warden-driver-qemu, one file with its guest files, and warden
make test
make lint
make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier static"
make build-link   # after make build, on macOS or Linux
```

`dist/warden` then runs `dist/warden-driver-qemu` for `--driver qemu`; see
[Installation](docs/installation.md).

Work lands on the program trunk, `program/componentization`, by merged pull
requests only, and reaches `main` in the program's landing merge.

## License

Apache License 2.0; see [LICENSE](LICENSE). A built driver also holds Alpine's
Linux kernel and BusyBox, under the GNU General Public License, version 2:
[their source](tools/build-vm/source-offer.txt).

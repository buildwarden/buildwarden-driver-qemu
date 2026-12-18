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
- `internal/qemu`: its code, with its tests;
- `tools/build-vm`: the script that builds the direct-boot build VM's
  initramfs, and `tools/win-image-prep`: notes on the Windows install media;
- `tools/build-link`: `make build-link`, the native proof of the build link
  ([The build link](docs/driver.md#the-build-link));
- `docs/`: the [driver's guide](docs/driver.md) and its
  [installation](docs/installation.md).

`go.mod` requires `github.com/buildwarden/buildwarden` at a commit, the kit
pin. `warden`, the Go relay, `warden-io`, the relay VM's scripts and the
contract's conformance suite are taken from that pin too, never from a
checkout.

## Building

On a macOS or Linux arm64 host with QEMU and Go:

```sh
make build    # dist/: warden-driver-qemu, warden, the guest binaries
make assets   # dist/: the relay VM's kernel and initramfs, the build VM's initramfs
make test
make lint
make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier static"
make build-link   # after make build and make assets, on macOS or Linux
```

`dist/warden` then runs `dist/warden-driver-qemu` for `--driver qemu`; see
[Installation](docs/installation.md).

Work lands on the program trunk, `program/componentization`, by merged pull
requests only, and reaches `main` in the program's landing merge.

## License

Apache License 2.0; see [LICENSE](LICENSE).

# AGENTS.md

Context for AI agents working in this repository.

This is the BuildWarden qemu driver (`buildwarden/buildwarden-driver-qemu`), a component of the
componentization program. Its design, and the standards it follows until it
has its own, live in
[`buildwarden/buildwarden`](https://github.com/buildwarden/buildwarden):

- the program: `docs/design/componentization.md` and
  `docs/design/program-north-star.md`;
- the standards: `docs/development/README.md`;
- the Loop Contract (LOOP-01 to LOOP-09), the rules the development loop runs
  under in every repository it works in: `docs/development/loop-contract.md`,
  until it moves to
  [`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow), the
  loop's repository.

How work is designed, queued, reviewed and merged here is `LOOP.md` in
[`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow);
this repository's profile under it is [`loop-profile.yaml`](loop-profile.yaml).
Before pushing, run `make lint` and `make test`, and `make lint` with
`GOOS=darwin` and `GOOS=windows` when you touched files built for them.

## Where things are

| You need | Read |
|---|---|
| The binary's `main` | [`cmd/warden-driver-qemu/`](cmd/warden-driver-qemu/) |
| The driver: its commands for the kit, run, reap, doctor, images, the background refresh | [`internal/qemu/`](internal/qemu/); `command.go` maps the contract's commands |
| The relay it runs: the pinned release, its keys, its VM's size, its console | `internal/qemu/relay.go`, `console.go`; the release is [`buildwarden/buildwarden-relay`](https://github.com/buildwarden/buildwarden-relay)'s |
| The guest files the driver embeds (`warden-io` for Linux and Windows guests, the direct-boot kernel, initramfs and stamp) | [`internal/qemu/guestfiles/`](internal/qemu/guestfiles/), written there untracked by `make assets`, which `make build` runs; nothing else finds a guest file, and a test in `cmd/warden-driver-qemu` checks that no file names a lookup of the kit's |
| The direct-boot build VM's kernel and initramfs, and their pins | [`tools/build-vm/`](tools/build-vm/); a package moves with its source, in `sources` and `source-offer.txt` there |
| How the driver is released: tags, a release's files, a dry run, the source attached | [`docs/releasing.md`](docs/releasing.md); `.github/workflows/release.yml`, whose steps common to every driver are the kit's `driver-release` |
| What `describe` states for a host, for a file that cannot run where it is built | `internal/qemu/command.go`, `describeOn`; [`tools/statement/`](tools/statement/) prints it |
| The build link's native proof, `make build-link` | [`tools/build-link/`](tools/build-link/): the host program and the guest's probe |
| What a user reads | [`docs/driver.md`](docs/driver.md) and [`docs/installation.md`](docs/installation.md) |
| The kit, `warden`, `warden-io` and the contract's suite | `github.com/buildwarden/buildwarden` at the version `go.mod` requires (the kit pin), moved by an ordinary item; `make build` and `make driver-conformance` build them from it |

The driver imports only the kit of buildwarden's module: `driver`,
`driver/buildlink`, `driver/drivercmd`, `driver/linuxguest`,
`driver/relaysource`, `driver/relayvm`, `driver/resolvers`,
`driver/winguest`, `ledger` and `relaycfg` (a test in
`cmd/warden-driver-qemu` checks). buildwarden keeps a frozen copy of the
driver, linked into `warden`, until its removal; changes are made here.

## Tests

`make test` runs the unit tests: the commands, reap over a fake process
table and over live processes (macOS and Linux), the background refresh, the
relay's keys, size, console and end,
an image to come in the probe and one replaced as a build starts, the
build link (the socket pair's ends, the QEMU command lines, the knobs' and the
image chain's refusals), `tools/build-vm`'s scripts as text and as far as their
refusals, the source pinned for what they embed, the built driver's `describe`
against what its source states, for a release's Mac entry, and
`tools/build-link`'s verdicts from recorded results and its exit 2 when it
cannot start. CI also runs `make lint` for Linux, macOS and Windows, `make build`, and the driver contract's static tier
(`make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier static"`), all on
Linux. After `make build` it runs `make test-assets`, which checks the five
files embedded: the only check of the Windows `warden-io`. A pull request
labelled `release` also gets a dry run of the release.

How `macos-qemu` (an arm64 Mac) and `linux-kvm` (Ubuntu 24.04 on x86-64, with
KVM) validate, from this repository at the pushed head, with no other
`warden-driver-qemu` on `PATH`, after `make test` and `make build`, with
`dist/warden`. Both run every case but 5, which is
`macos-qemu`'s, and 10 when the pull request has the label `release`; the
last step of 11 is `macos-qemu`'s too. Linux guests only: Windows guests are not natively validated
(`qemu-windows-guests`).

1. Host: `dist/warden doctor --driver qemu` ends with `ok`; `dist/warden
   driver list` shows the driver beside warden; `dist/warden setup --driver
   qemu` prints its one line.
2. Builds, each naming its script with `--script`: a direct-boot build and
   `warden inspect`; `warden image prepare --driver qemu alpine:3.21`, then a
   build with `--image` on the file it prints, whose script fetches a file of
   the context (`warden-io fetch`) and an HTTPS page, then `warden inspect
   --verify-disks`; the same two steps with `ubuntu:24.04`, `image list` and
   `image verify`. The build's `driver.json` names the driver beside warden.
   `--dockerfile` is refused, and so is a build that names nothing in a
   directory that holds a `Dockerfile` and a `build.sh`; neither starts a QEMU.
3. Ends: a build ended by `SIGINT` (exit 130) and by `SIGTERM` (exit 1);
   `kill -9` of `warden` mid-build, after which the driver stops both QEMUs
   by itself; `kill -9` of the driver alone, after which `warden` reaps both
   QEMUs; the driver stopped with `kill -STOP` and `warden` killed, after
   which `warden clean --driver qemu` kills the run process and both QEMUs
   and removes the work directory, and a second clean removes 0;
   `--keep-vms`, then `warden clean`, which leaves the kept directory. After
   each, `ps -A -ww -o pid,args` shows no `qemu-system-*` naming the build's
   work directory, and the temporary root holds no `warden-qemu-<id>-*` but a
   kept one.
4. The suite: `make driver-conformance DRIVER_CONFORMANCE_FLAGS="--guest
   linux ..."`, both tiers, the flags used recorded.
5. Comparison, on `macos-qemu`: doctor, setup, image list, image verify and a
   direct-boot build's output, against a `warden` at the same pin with no
   driver binary (the linked copy) on the same Mac, run from a buildwarden
   checkout at the pin, whose `make build` and `make assets` make the Go
   relay VM that copy boots: they differ only by the relay (the download line,
   `relay.log`, the relay VM's own refusals and size) and the binary's own
   changes (the driver list's line, the kit's error prefix, the fix texts
   for its guest files, the direct-boot kernel's and initramfs's lines of
   `image verify`, the bug URL, clean's reaping of dead builds, the
   teardown when `warden` dies, image list's order beside a vz binary, the
   refresh log's last line, the refusal of `WARDEN_QEMU_BUILD_VNC` and
   `WARDEN_QEMU_BUILD_MONITOR`, and the refusals of an image's backing chain).
6. The build link: `make build-link` (no `sudo`), with no other QEMU build
   running, after `make build`; it exits 0, and its evidence directory is
   kept with the run's. On `linux-kvm`, whose host has a public address, that
   address has its line, carried and recorded.
7. The relay's release: a default build twice, with no relay in the cache
   (`~/.cache/warden`) before the first: the first says `Downloading relay`,
   the second does not; `warden inspect` passes, and `relay.log` has `relay
   <version> started: mode vm`, `<claim token>` and no token. `relay_source` as
   a local copy of the release with `relay_verify = "manifest"` builds; with
   `relay_verify` naming a wrong `sha256:` it is refused with no QEMU started.
   A copy whose initramfs is an empty file ends the build within seconds, with
   the console's last lines and the path of `relay.log`.
8. The relay VM's size, read from its QEMU's command line while a build runs:
   with nothing set, the release's memory and the default CPUs; with
   `relay_memory_mb = 1024` and `relay_cpus = 2`, those, and the build passes.
   `relay_memory_mb = 256` and `relay_cpus = 33` are each refused with no QEMU
   started, and `relay_cpus = 0` by `doctor`. On `macos-qemu` a build with
   `relay_cpus = 32` passes.
9. One file:
   - After `make build` alone, copy the driver into an empty directory and
     `warden` into another, neither with a source tree above it. With the
     driver's directory first on `PATH`, and no `go` there: `doctor` ends with
     `ok`; a direct-boot build and one in the prepared `alpine:3.21` image pass, with
     `warden inspect`. Each `driver.json` names that copy, and its directory
     still holds one file. The kernel and initrd digests in the direct-boot
     record, and `warden-io`'s in the other's seed, are those of the files in
     `internal/qemu/guestfiles/`.
   - The same two builds with junk files beside the driver named
     `build-vm-vmlinuz`, `build-vm-initramfs.cpio.gz`,
     `build-vm-initramfs.cpio.gz.link-channel` and `warden-io-linux-<arch>`,
     and above it a `go.mod` that declares buildwarden's module: both pass,
     with the same digests.
   - After these, `warden image verify --driver qemu` names no build's work
     directory.
   - A driver made by plain `go build ./cmd/warden-driver-qemu` is refused by
     `doctor` and by a build, with `this warden-driver-qemu was built without
     its guest files` and its fix, and no QEMU starts.
10. A release's file, from the artifact `release` of the dry run at the pushed
    head, downloaded as [`docs/releasing.md`](docs/releasing.md), "A dry run",
    says, its execute permission restored there. `macos-qemu` takes
    `darwin-arm64` and `linux-kvm` `linux-amd64`:
    - `go tool driver-release check release/registry-entry-qemu-<os>-<arch>.json
      release/warden-driver-qemu-<os>-<arch>` passes and says that `describe
      was run`. On the Mac this is what holds the entry made on Linux.
    - Copied alone into an empty directory as `warden-driver-qemu`, that file
      passes `make driver-conformance DRIVER=<it>
      DRIVER_CONFORMANCE_FLAGS="--tier static"`. For the Mac's file this is the
      only run of the static tier.
    - With that directory first on `PATH`, `warden` in another and no `go`
      there: `doctor` ends with `ok`; `warden image prepare --driver qemu
      alpine:3.21`, then a direct-boot build and one with `--image` on the file
      that prints pass, each with `--script`, and `warden inspect` on both.
11. Images by name, `--image` or `image` in `warden.toml`, with an image cache made
    for this case (`HOME`, or on Linux `XDG_CACHE_HOME`, set to a new
    directory), so that the machine's is not cleared:
    - One `warden.toml` with `image = "ubuntu:24.04"`: the first build downloads
      and passes; the second says `already prepared`, downloads nothing and
      passes; `warden inspect --verify-disks` passes on both.
    - `alpine:3.21` with `--no-auto-prepare` is refused, and nothing is made; the
      command of the fix is run as printed; the same build then passes.
    - `debian:bookworm` and `ubuntu:22.04` each build once.
    - `ubuntu`, a mistyped name, and a name with `--guest windows` are refused,
      with no QEMU started and nothing downloaded. A file given by path
      builds, with no `image:` line.
    - `--auto-update` with a current image says that it is the newest and
      builds; with a proxy setting that leads nowhere (`https_proxy`) but leaves
      GitHub reachable (`NO_PROXY=github.com,.githubusercontent.com`) it stops,
      and the same build without `--auto-update` passes. Every build reads the
      relay's `relay-release.json` from GitHub, a prepared image or not.
    - Two first builds of one image at once: one download, and both pass.
    - A build of an image not prepared, with `qemu-img` or the firmware out of
      reach, is refused before any download.
    - On `macos-qemu`, with no `warden-driver-qemu` found: a name's refusal names
      the old copy compiled into `warden`. That copy does not run on x86-64.

`qemu-any`, an arm64 Linux host, waits for a machine.

## Working here

- `program/componentization` is the program trunk. It is not a trunk: it moves only by
  merged pull requests, and no agent pushes to it directly, force-pushes it or
  deletes it.
- Never push `main`, force-push, or delete a remote branch (FLOW-16, FLOW-17).
- Agent sessions are recorded only to `buildwarden/buildwarden-sessions` (FLOW-18):
  `.entire/settings.json` names it, and the `sessions-private` check enforces
  it.

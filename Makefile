# The qemu driver's build, its boot assets, its checks and the driver
# contract's suite. Every program that is not the driver (warden, warden-io
# and driver-conformance) is built from buildwarden at the kit pin, the
# version go.mod requires, and never from a checkout. test and lint honour
# GOOS.

KIT := github.com/buildwarden/buildwarden
# EXE is ".exe" when the target OS is Windows; go env GOEXE follows GOOS.
EXE := $(shell go env GOEXE)
# The guests run the host's architecture.
ARCH := $(shell go env GOARCH)
# As Alpine and QEMU name it.
MACHINE_ARCH := $(if $(filter amd64,$(ARCH)),x86_64,$(if $(filter arm64,$(ARCH)),aarch64,$(ARCH)))

.PHONY: build assets test lint build-link driver-conformance clean

# dist/warden-driver-qemu and, from the pin, dist/warden and the guest
# binaries a build stages, all without cgo: warden-io for Linux guests and
# for Windows guests. The relay is not built: the driver takes a release of
# it (docs/driver.md, "The relay"). dist/warden finds the driver beside
# itself, and the driver its guest binaries beside itself. It sets no
# version: the driver says dev.
build:
	@mkdir -p dist
	CGO_ENABLED=0 go build -o dist/warden-driver-qemu$(EXE) ./cmd/warden-driver-qemu
	CGO_ENABLED=0 go build -o dist/warden$(EXE) $(KIT)/cmd/warden
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build \
		-o dist/warden-io-linux-$(ARCH) $(KIT)/cmd/warden-io
	GOOS=windows GOARCH=$(ARCH) CGO_ENABLED=0 go build \
		-o dist/warden-io-windows-$(ARCH).exe $(KIT)/cmd/warden-io

# The direct-boot build VM's assets for the host's architecture, beside the
# driver in dist/ under the names it looks for: the kernel and initramfs of
# this repository's tools/build-vm, each from packages pinned there, and the
# initramfs's link-channel stamp. The script keeps its download cache.
assets:
	go mod download $(KIT)
	ARCH=$(MACHINE_ARCH) ./tools/build-vm/build-initramfs.sh
	@mkdir -p dist
	cp tools/build-vm/output/vmlinuz dist/build-vm-vmlinuz
	cp tools/build-vm/output/initramfs.cpio.gz dist/build-vm-initramfs.cpio.gz
	cp tools/build-vm/output/link-channel dist/build-vm-initramfs.cpio.gz.link-channel

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l cmd internal tools)" || \
		{ echo "gofmt: not formatted:"; gofmt -l cmd internal tools; exit 1; }
	go vet ./...
	golangci-lint run

# The build link's native proof (docs/driver.md, "The build link"):
# dist/build-link and the static Linux probe it runs in each build, then
# DRV-83's cases in each configuration and each refusal, with dist/warden and
# the driver, after make build and make assets, without root. It exits 0
# when no line fails; make exits 2 on any failure, naming the program's code.
# BUILD_LINK_OUT is the evidence directory (default
# dist/build-link-evidence/<UTC time>). It runs on macOS and Linux hosts.
ifeq ($(shell go env GOHOSTOS),windows)
build-link:
	@echo "build-link runs on macOS and Linux hosts (qemu builds); make test and make lint run on any host" >&2
	@exit 2
else
build-link:
	@mkdir -p dist
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build -o dist/build-link-probe \
		./tools/build-link/probe
	go build -o dist/build-link ./tools/build-link
	dist/build-link $(if $(BUILD_LINK_OUT),-out $(BUILD_LINK_OUT))
endif

# The driver contract's conformance suite at the pin, both tiers, against the
# driver binary DRIVER. The lifecycle tier runs real builds, so it needs a
# host the driver runs on (AGENTS.md, Tests, after make build and make assets);
# DRIVER_CONFORMANCE_FLAGS are driver-conformance's flags for that host
# (--tier, --guest, --base-image, --skip, --case-deadline, ...). --tier
# static runs the static tier alone, which needs no such host.
DRIVER ?= dist/warden-driver-qemu$(EXE)
driver-conformance:
	go tool driver-conformance --driver $(DRIVER) $(DRIVER_CONFORMANCE_FLAGS)

clean:
	rm -rf dist

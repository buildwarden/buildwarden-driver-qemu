# The qemu driver's build, its boot assets, its checks and the driver
# contract's suite. Every program that is not the driver (warden, the Go
# relay, warden-io and driver-conformance) is built from buildwarden at the
# kit pin, the version go.mod requires, and never from a checkout. test and
# lint honour GOOS.

KIT := github.com/buildwarden/buildwarden
# EXE is ".exe" when the target OS is Windows; go env GOEXE follows GOOS.
EXE := $(shell go env GOEXE)
# The guests run the host's architecture.
ARCH := $(shell go env GOARCH)

.PHONY: build assets test lint build-link driver-conformance clean

# dist/warden-driver-qemu and, from the pin, dist/warden and the guest
# binaries a build stages, all without cgo: the relay and warden-io for
# Linux guests, and warden-io for Windows guests. dist/warden finds the
# driver beside itself, and the driver its guest binaries beside itself. It
# sets no version: the driver says dev.
build:
	@mkdir -p dist
	CGO_ENABLED=0 go build -o dist/warden-driver-qemu$(EXE) ./cmd/warden-driver-qemu
	CGO_ENABLED=0 go build -o dist/warden$(EXE) $(KIT)/cmd/warden
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build \
		-o dist/warden-relay-linux-$(ARCH) $(KIT)/cmd/relay
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build \
		-o dist/warden-io-linux-$(ARCH) $(KIT)/cmd/warden-io
	GOOS=windows GOARCH=$(ARCH) CGO_ENABLED=0 go build \
		-o dist/warden-io-windows-$(ARCH).exe $(KIT)/cmd/warden-io

# The boot assets, beside the driver in dist/ under the names it looks for:
# the relay VM's kernel and base initramfs from buildwarden's tools/relay-vm
# at the pin, built in a scratch copy (RELAY_VM), never in the module cache,
# with its default (aarch64, with modules); the direct-boot build VM's
# initramfs from this repository's tools/build-vm, with its link-channel
# stamp, over the same kernel. Each script keeps its download cache.
RELAY_VM := .tmp/relay-vm
assets:
	go mod download $(KIT)
	@mkdir -p $(RELAY_VM)
	cp -R "$$(go list -m -f '{{.Dir}}' $(KIT))/tools/relay-vm/." $(RELAY_VM)/
	chmod -R u+w $(RELAY_VM)
	sh $(RELAY_VM)/build-initramfs.sh
	RELAY_CACHE=$(CURDIR)/$(RELAY_VM)/.cache ./tools/build-vm/build-initramfs.sh
	@mkdir -p dist
	cp $(RELAY_VM)/output/vmlinuz dist/relay-vm-vmlinuz
	cp $(RELAY_VM)/output/initramfs.cpio.gz dist/relay-vm-initramfs.cpio.gz
	cp $(RELAY_VM)/output/vmlinuz dist/build-vm-vmlinuz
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
# host the driver runs on (macos-qemu, after make build and make assets);
# DRIVER_CONFORMANCE_FLAGS are driver-conformance's flags for that host
# (--tier, --guest, --base-image, --skip, --case-deadline, ...). --tier
# static runs the static tier alone, which needs no such host.
DRIVER ?= dist/warden-driver-qemu$(EXE)
driver-conformance:
	go tool driver-conformance --driver $(DRIVER) $(DRIVER_CONFORMANCE_FLAGS)

clean:
	rm -rf dist

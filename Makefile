# The qemu driver's build, its guest files, its checks and the driver
# contract's suite. Every program that is not the driver (warden, warden-io
# and driver-conformance) is built from buildwarden at the kit pin, the
# version go.mod requires, and never from a checkout. Every target honours GOOS
# and GOARCH, from the environment or make's command line.

KIT := github.com/buildwarden/buildwarden
# The recipes' environment has them; $(shell) does not get what make exports
# before GNU make 4.4, and macOS has 3.81, so it is told. Go takes an empty one
# as unset.
export GOOS GOARCH
GO_ENV := GOOS="$(GOOS)" GOARCH="$(GOARCH)" go env
# EXE is ".exe" when the target OS is Windows; go env GOEXE follows GOOS.
EXE := $(shell $(GO_ENV) GOEXE)
# The guests run the architecture the driver is built for.
ARCH := $(shell $(GO_ENV) GOARCH)
# As Alpine and QEMU name it.
MACHINE_ARCH := $(if $(filter amd64,$(ARCH)),x86_64,$(if $(filter arm64,$(ARCH)),aarch64,$(ARCH)))

.PHONY: build assets clean-assets test-assets test lint build-link driver-conformance clean

# The driver's guest files, where it embeds them from; none is tracked.
GUESTFILES := internal/qemu/guestfiles

# dist/warden-driver-qemu, one file with its guest files inside, and from the
# pin dist/warden, which finds the driver beside itself, both without cgo. The
# relay is not built: the driver takes a release of it (docs/driver.md, "The
# relay"). VERSION is the driver's version, which a release gives
# (docs/releasing.md); unset, the driver says dev. -trimpath leaves the
# builder's paths out of the driver.
VERSION ?=
VERSION_FLAGS := $(if $(VERSION),-ldflags "-X \
	github.com/buildwarden/buildwarden-driver-qemu/internal/qemu.Version=$(VERSION)")
build: assets
	@mkdir -p dist
	CGO_ENABLED=0 go build -tags guestfiles -trimpath $(VERSION_FLAGS) \
		-o dist/warden-driver-qemu$(EXE) ./cmd/warden-driver-qemu
	CGO_ENABLED=0 go build -o dist/warden$(EXE) $(KIT)/cmd/warden

# The five guest files, for the architecture the driver is built for:
# warden-io for Linux and for Windows guests, from the pin, and the
# direct-boot build VM's kernel, initramfs and link-channel stamp, which
# tools/build-vm makes from packages pinned there; its script keeps its
# download cache. The old files go first, so that none outlives a make that
# failed and the driver's build then stops on it.
assets: clean-assets
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
		-o $(GUESTFILES)/warden-io-linux $(KIT)/cmd/warden-io
	GOOS=windows GOARCH=$(ARCH) CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
		-o $(GUESTFILES)/warden-io-windows.exe $(KIT)/cmd/warden-io
	ARCH=$(MACHINE_ARCH) ./tools/build-vm/build-initramfs.sh
	cp tools/build-vm/output/vmlinuz tools/build-vm/output/initramfs.cpio.gz \
		tools/build-vm/output/link-channel $(GUESTFILES)/

clean-assets:
	rm -f $(addprefix $(GUESTFILES)/,warden-io-linux warden-io-windows.exe vmlinuz \
		initramfs.cpio.gz link-channel)

# What the driver embeds, checked in a test build that embeds it, after make
# assets or make build. make test needs no guest file.
test-assets:
	go test -tags guestfiles ./$(GUESTFILES)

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
# the driver, after make build, without root. It exits 0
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
# host the driver runs on (AGENTS.md, Tests, after make build);
# DRIVER_CONFORMANCE_FLAGS are driver-conformance's flags for that host
# (--tier, --guest, --base-image, --skip, --case-deadline, ...). --tier
# static runs the static tier alone, which needs no such host.
DRIVER ?= dist/warden-driver-qemu$(EXE)
driver-conformance:
	go tool driver-conformance --driver $(DRIVER) $(DRIVER_CONFORMANCE_FLAGS)

clean: clean-assets
	rm -rf dist

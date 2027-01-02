package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
)

// devVersion is the version of a driver that no release made.
const devVersion = "dev"

// Version is the driver's version: dev unless set at link time, as make build
// does with its VERSION. describe reports it, and cmd/warden-driver-qemu gives
// it to the kit for the layer stamp (driver.PreparedBy).
var Version = devVersion

// BugURL is where the driver's defects are reported.
const BugURL = "https://github.com/buildwarden/buildwarden-driver-qemu/issues/new"

// instructions is the page describe gives for what the driver needs on the
// host: this repository's installation page, at the tag of a released version,
// so that it says what that driver needs whatever later ones do, and on main
// for a dev build.
func instructions(version string) string {
	ref := "main"
	if version != devVersion {
		ref = "v" + version
	}
	return "https://github.com/buildwarden/buildwarden-driver-qemu/blob/" + ref +
		"/docs/installation.md"
}

// The systems the driver runs guests of and prepares images for; the first is
// the default.
var systems = []string{"linux", "windows"}

// describeOn is what describe states of the driver built for the architecture
// goarch, whichever this one is: the guests, a virtual machine of each system
// and that architecture, and the programs it needs. Nothing else that describe
// says depends on the platform.
func describeOn(goarch string) drivercmd.Describe {
	ds := drivercmd.Describe{Name: "qemu", Version: Version, Vendor: "buildwarden",
		BugURL: BugURL,
		// What checkPrereqs and a build look up on PATH, on every host.
		External: &drivercmd.External{
			Executables:  []string{qemuProgram(qemuArch(goarch)), "qemu-img"},
			Instructions: instructions(Version)}}
	for _, s := range systems {
		ds.Guests = append(ds.Guests, "vm:"+s+"/"+goarch)
	}
	return ds
}

// Statement is what describe states of this driver built for the platform goos
// and goarch, the members a registry's entry takes from it. A release needs it
// for the file its machine cannot run (tools/statement).
func Statement(goos, goarch string) (*drivercmd.Statement, error) {
	ds := describeOn(goarch)
	return ds.Statement(goos + "/" + goarch)
}

// Command is the qemu driver as the kit runs it
// (specs/driver-contract/v1.md): cmd/warden-driver-qemu's main is
// drivercmd.Main(qemu.Command()). It lists no setup and no clean: qemu needs
// no host setup, and what a dead build left is reap's to remove.
func Command() *drivercmd.Driver {
	ds := describeOn(runtime.GOARCH)
	ds.Capabilities = drivercmd.Capabilities{Keep: "stopped", ImageOS: systems,
		DefaultImageOS: systems[0], Images: images(),
		RelayShapes: []string{relayEntry}}
	ds.Settings = Settings
	return &drivercmd.Driver{
		Describe:     ds,
		Preflight:    preflightCommand,
		Run:          runCommand,
		Reap:         reap,
		Doctor:       doctorCommand,
		Prepare:      prepareCommand,
		PrepareProbe: prepareProbe,
		List:         list,
		Verify:       verify,
	}
}

// images are the images a build may name: the cloud images, for Linux guests.
// None is a default: a build that names no image boots directly on Linux, and
// from the prepared layer on Windows, whose install needs the user's own ISO.
func images() []drivercmd.Image {
	var out []drivercmd.Image
	for _, n := range linuxguest.ImageNames() {
		out = append(out, drivercmd.Image{Name: n, OS: "linux"})
	}
	return out
}

// preflightCommand is the probe of run (Driver.Preflight).
func preflightCommand(_ context.Context, start *driver.Start) error {
	req, err := requestOf(start)
	if err != nil {
		return err
	}
	d := New()
	if d.relay, err = relaySettings(start.Settings); err != nil {
		return err
	}
	d.imagePending = start.ImagePending
	return d.Preflight(req)
}

// runCommand is the build (Driver.Run), with start.verbose showing both VMs'
// consoles.
func runCommand(ctx context.Context, start *driver.Start, host driver.Host) ([]string,
	error) {
	req, err := requestOf(start)
	if err != nil {
		return nil, err
	}
	d := New()
	if d.relay, err = relaySettings(start.Settings); err != nil {
		return nil, err
	}
	d.Verbose = start.Verbose
	return d.Run(ctx, req, start, host)
}

// requestOf is what the driver's code reads of a start message: the image,
// the guest, the staged script, where work directories are made, whether to
// keep, the shared VM settings of start.vm, which are warden's, and the
// driver's two ages, from its settings. start.base_image is a container
// guest's, which this driver has none of.
func requestOf(start *driver.Start) (*driver.BuildRequest, error) {
	req := &driver.BuildRequest{Image: start.Image, GuestOS: start.GuestOS,
		BuildScript: start.BuildScript, TempDir: start.TempDir,
		KeepVMs: start.Keep}
	vm, err := vmSettings(start.VM)
	if err != nil {
		return nil, err
	}
	req.CPUs, req.MemoryMB, req.BuildLink, req.DNS = vm.cpus, vm.memoryMB, vm.link, vm.dns
	if start.Settings != nil {
		if v, ok := start.Settings.Age("image-refresh-after"); ok {
			req.ImageRefreshAfter = v
		}
		if v, ok := start.Settings.Age("image-min-grace"); ok {
			req.ImageMinGrace = v
		}
	}
	return req, nil
}

// sharedVM is a request's vm object, parsed.
type sharedVM struct {
	cpus, memoryMB int
	// link is the zero value for the default link, and linkSource where it
	// was set.
	link       buildlink.Link
	linkSource string
	dns        []netip.Addr
}

// vmSettings parses a request's vm object, which may be absent. A build link
// or resolver that is not one is an invalid request: warden checked them.
func vmSettings(vm *driver.StartVM) (sharedVM, error) {
	out := sharedVM{linkSource: "default"}
	if vm == nil {
		return out, nil
	}
	out.cpus, out.memoryMB = vm.CPUs, vm.MemoryMB
	if vm.BuildLinkSource != "" {
		out.linkSource = vm.BuildLinkSource
	}
	if vm.BuildLink != "" {
		link, err := buildlink.Parse(vm.BuildLink)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.build_link %q: %v", vm.BuildLink, err)}
		}
		out.link = link
	}
	for _, s := range vm.DNS {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.dns entry %q: %v", s, err)}
		}
		out.dns = append(out.dns, a)
	}
	return out, nil
}

// doctorCommand is doctor: on Windows the host's refusal (hostRefusal),
// which is the command's error; else the build link, its source and the
// launcher stamp; then the qemu binaries, KVM and the relay's keys, with
// nothing downloaded (checkHost), whose refusal is the command's error; then
// the relay's resolvers. warden prints ok after it when nothing blocks. Every
// configuration is by construction, so it has no part to check and needs no
// privilege (docs/driver.md, "The build link").
func doctorCommand(_ context.Context, req *drivercmd.DoctorRequest) (bool, error) {
	if err := hostRefusal(runtime.GOOS); err != nil {
		return false, err
	}
	vm, err := vmSettings(req.VM)
	if err != nil {
		return false, err
	}
	out := stdoutOf(req.Streams)
	link := vm.link.OrDefault()
	blocked := driver.ReportBuildLink(out, link, vm.linkSource, LauncherStamps())
	d := New()
	if d.relay, err = relaySettings(req.Settings); err != nil {
		return false, err
	}
	if err := d.checkHost(); err != nil {
		return false, err
	}
	if driver.ReportResolvers(out, Resolvers, link, vm.dns) {
		blocked = true
	}
	return blocked, nil
}

// prepareProbe is the probe of image-prepare for a build, whose image is one of
// images.
func prepareProbe(_ context.Context, req *drivercmd.PrepareRequest) (string, error) {
	return linuxguest.PreparedImage(req.Source, stderrOf(req.Streams))
}

// prepareCommand is image-prepare: a Linux cloud image builds boot from, or
// the Windows base and its prepared layer (prepareWindows). An image a build may
// name is prepared one way, whoever asks for it.
func prepareCommand(_ context.Context, req *drivercmd.PrepareRequest) (string, error) {
	switch req.OS {
	case "linux":
		source := req.Source
		if source == "" {
			source = linuxguest.DefaultImage
		}
		if slices.Contains(linuxguest.ImageNames(), source) {
			return linuxguest.PrepareNamed(source, req.Update, stderrOf(req.Streams))
		}
		return linuxguest.PrepareImage(source)
	case "windows":
		return prepareWindows(stderrOf(req.Streams), req.Source,
			windowsPrepareOptionsOf(req.Settings))
	}
	return "", driver.Fixable("ask for the os linux or windows",
		"the qemu driver prepares no %s image", req.OS)
}

// windowsPrepareOptions are image-prepare's flags for Windows.
type windowsPrepareOptions struct {
	force, keepVMs        bool
	edition, virtio, arch string
}

func windowsPrepareOptionsOf(set driver.Settings) windowsPrepareOptions {
	var o windowsPrepareOptions
	if set == nil {
		return o
	}
	o.force, _ = set.Bool("force")
	o.keepVMs, _ = set.Bool("keep-vms")
	o.edition, _ = set.String("edition")
	o.virtio, _ = set.String("virtio")
	o.arch, _ = set.String("arch")
	return o
}

// prepareWindows readies the Windows image in its two stages: the install
// from ISO (ending in sysprep /generalize) when source asks for it or there
// is no base yet, then the prepared layer builds boot from. With no source it
// only re-prepares the layer, which is what the periodic refresh runs. It
// returns "" when another prepare holds the lock, having said so on log.
func prepareWindows(log io.Writer, source string, o windowsPrepareOptions) (string,
	error) {
	arch := o.arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	_, statErr := os.Stat(WindowsImagePath(arch))
	installed := statErr == nil
	switch {
	case source == "" && !installed:
		return "", driver.Fixable(
			"warden image prepare --driver qemu --os windows --source <path-or-url>",
			"--driver qemu --os windows needs the Windows install ISO")
	case source != "" && installed && !o.force:
		fmt.Fprintf(log, "Windows base already installed: %s "+
			"(--force reinstalls it); preparing it\n", WindowsImagePath(arch))
	case source != "":
		opts := WindowsPrepOptions{
			ISO: source, VirtioISO: o.virtio, Edition: o.edition, Arch: arch,
		}
		media, err := AcquireWindowsMedia(opts)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(log, "Running unattended Windows install (headless)...\n")
		if _, err := InstallWindowsImage(media, opts); err != nil {
			return "", err
		}
	}
	layer, err := PrepareWindowsLayer(arch, o.keepVMs, log)
	if errors.Is(err, ErrPrepareRunning) {
		fmt.Fprintln(log, "A qemu Windows image prepare is already running; "+
			"its result will become the active image when it finishes.")
		return "", nil
	}
	return layer, err
}

// list is image-list: one line per image in the cache's images directory,
// its guest windows for a name that starts windows-, else linux.
func list(_ context.Context, req *drivercmd.ListRequest) (int, error) {
	images, _ := filepath.Glob(filepath.Join(driver.CacheDir(), "images", "*.qcow2"))
	for _, p := range images {
		osName := "linux"
		if strings.HasPrefix(filepath.Base(p), "windows-") {
			osName = "windows"
		}
		fmt.Fprintf(stdoutOf(req.Streams), "qemu    %-8s %s\n", osName, p)
	}
	return len(images), nil
}

// verify is image-verify: it re-hashes the layer cache of the images.
func verify(_ context.Context, req *drivercmd.VerifyRequest) (int, int, error) {
	return LayerCache().Report(stdoutOf(req.Streams), "qemu")
}

// The streams of a command that inherits the terminal; nil is the
// process's own.
func stdoutOf(s drivercmd.Streams) io.Writer {
	if s.Stdout == nil {
		return os.Stdout
	}
	return s.Stdout
}

func stderrOf(s drivercmd.Streams) io.Writer {
	if s.Stderr == nil {
		return os.Stderr
	}
	return s.Stderr
}

// Package qemu is the qemu driver, which cmd/warden-driver-qemu runs through
// the driver contract: a copy of buildwarden's driver/qemu at the kit pin
// (go.mod), with the commands the kit calls (command.go), reap, its state
// file and the background refresh it starts of itself added.
package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu/guestfiles"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
	"github.com/buildwarden/buildwarden/driver/relaysource"
	"github.com/buildwarden/buildwarden/driver/winguest"
	"github.com/buildwarden/buildwarden/relaycfg"
)

// UserNetCIDR is qemu's built-in user-mode (slirp) network, the relay VM's
// upstream: qemu's default, which the driver does not override.
const UserNetCIDR = "10.0.2.0/24"

// Driver is the qemu driver, with QEMU as the virtualization backend, on
// macOS and Linux hosts with optional hardware acceleration (HVF on macOS,
// KVM on Linux). It refuses a Windows host (hostRefusal).
//
// Architecture (same two-VM topology as vz):
//
//	Host (orchestrator)
//	├── Makes the build's link: an unnamed socket pair (newLink)
//	├── Starts Relay VM (a relay release's Linux VM, direct boot)
//	│   ├── Interface: its end of the pair → Build VM (isolated)
//	│   └── Interface: user-net → internet (upstream requests)
//	├── Starts Build VM (target OS, disk image or direct boot)
//	│   └── Interface: its end of the pair → Relay VM (sole network path)
//	└── Waits for warden's stop
type Driver struct {
	// Accel is the QEMU acceleration backend ("hvf", "kvm", "whpx", "tcg").
	// Empty string means auto-detect.
	Accel string
	// QEMUBinary overrides the QEMU binary path. If empty, auto-detected
	// based on target architecture.
	QEMUBinary string
	// Verbose enables kernel/VM console output on stderr.
	Verbose bool

	// relay is the relay a build runs and its VM's size.
	relay relayChoice

	// configFile is the run's config file, which a background refresh it
	// starts reads.
	configFile string
	// imagePending is set for a probe of a build whose image is still to be
	// prepared: it boots one, which the request does not name (DRV-91).
	imagePending bool

	// procs replaces the host's process table in tests.
	procs *processes

	// relayStep and buildStep replace runVMs's two boot steps in tests.
	relayStep, buildStep func() (stopper, error)
}

// New returns a Driver that auto-detects its QEMU binary and acceleration
// backend.
func New() *Driver {
	return &Driver{}
}

func (d *Driver) status(msg string) {
	fmt.Fprintf(os.Stderr, "[warden] %s\n", msg)
}

// Preflight is the qemu driver's probe, and the checks its Run makes before
// it creates anything: a host it runs builds on, no debug knob that reaches
// into the build VM, the build's image file on the host and its chain
// (hostImage), its own guest files, the qemu binaries, KVM and the relay VM's
// size (checkHost), the UEFI firmware for a build that boots an image, one
// still to be prepared included, a build link no host interface holds, and the
// relay's resolvers, which replace req.DNS.
func (d *Driver) Preflight(req *driver.BuildRequest) error {
	if err := hostRefusal(runtime.GOOS); err != nil {
		return err
	}
	if err := knobRefusal(os.Getenv); err != nil {
		return err
	}
	if _, err := hostImage(req); err != nil {
		return err
	}
	if err := d.checkHost(); err != nil {
		return err
	}
	// The one other boot is a direct one.
	if req.Image != "" || d.imagePending || isWindowsGuest(req) {
		if _, err := efiFirmware(targetArch(req)); err != nil {
			return err
		}
	}
	if err := driver.CheckHostLink(req.Link()); err != nil {
		return err
	}
	return setRelayDNS(req, runtime.GOOS, os.ReadFile)
}

// Run is the qemu driver's run of one build (specs/driver-contract/v1.md,
// The build): it boots the relay VM with the claim token and reports it
// through host, boots the build VM, whose only network path is the relay,
// once warden has claimed it, and stops both when host.Wait returns. Under
// --keep-vms it leaves the work directory, with the disks, and returns it as
// kept.
func (d *Driver) Run(ctx context.Context, req *driver.BuildRequest, start *driver.Start,
	host driver.Host) (kept []string, err error) {
	if err := d.Preflight(req); err != nil {
		return nil, err
	}
	d.configFile = start.ConfigFile
	workDir, err := d.newWorkDir(req, start)
	if err != nil {
		return nil, err
	}
	defer driver.RemoveWorkDir(req, workDir)
	if req.KeepVMs {
		kept = []string{workDir}
	}

	d.status("preparing build environment...")
	// Resolve what both VMs boot before anything does, so a missing image,
	// asset or release fails before the relay is up.
	buildCfg, err := d.resolveBuildVMConfig(req, workDir)
	if err != nil {
		return kept, err
	}
	rel, err := d.relay.get(ctx, workDir, d.status)
	if err != nil {
		return kept, err
	}
	size, err := d.relay.size(rel)
	if err != nil {
		return kept, err
	}
	env, err := buildEnvironment(buildCfg, req.BuildScript)
	if err != nil {
		return kept, fmt.Errorf("describing build environment: %w", err)
	}

	// The link is made last, once no other child is started before the
	// QEMUs, and each end is closed once its QEMU has it (startQEMU); these
	// closes are for a QEMU that never started.
	relayEnd, buildEnd, err := newLink()
	if err != nil {
		return kept, err
	}
	defer relayEnd.Close()
	defer buildEnd.Close()
	relay := relayBoot{env: env, kernel: rel.Files[relaysource.RelayKernel].Path,
		initrd: rel.Files[relaysource.RelayInitramfs].Path, size: size,
		workDir: workDir, logDir: start.DiagnosticsDir, token: start.ClaimToken,
		guestOS: start.GuestOS, relayEnd: relayEnd, buildEnd: buildEnd}
	return kept, d.runVMs(ctx, host, req, relay, buildCfg)
}

// stopper is a started VM.
type stopper interface{ stop() }

// relayBoot is what the relay VM boots with and reports, the directory its
// console is kept in, and the two ends of the build's link, the relay's and
// the build VM's.
type relayBoot struct {
	env                     *relaycfg.Environment
	kernel, initrd, workDir string
	size                    relaysource.VMSize
	logDir                  string
	token, guestOS          string
	relayEnd, buildEnd      *os.File
}

// runVMs boots the relay VM and reports it, and only once warden has claimed
// it (the relay has addressed the build link and is serving its DHCP lease)
// boots the build VM, then waits for warden's stop. A build whose image was
// replaced since it was recorded is not booted, or stopped (waitForStop). The
// two steps go through d.relayStep and d.buildStep when set, so a test can pin
// the order.
func (d *Driver) runVMs(ctx context.Context, host driver.Host, req *driver.BuildRequest,
	relay relayBoot, buildCfg *buildVMConfig) error {
	relayStep := func() (stopper, error) {
		return d.startAndClaimRelay(ctx, host, req, relay)
	}
	buildStep := func() (stopper, error) {
		return d.startBuildVM(buildCfg, relay.workDir, relay.buildEnd)
	}
	if d.relayStep != nil {
		relayStep = d.relayStep
	}
	if d.buildStep != nil {
		buildStep = d.buildStep
	}

	relayProc, err := relayStep()
	if err != nil {
		return err
	}
	defer relayProc.stop()

	if err := replaced(buildCfg.Boots); err != nil {
		return err
	}
	d.status("starting build...")
	buildProc, err := buildStep()
	if err != nil {
		return fmt.Errorf("starting build VM: %w", err)
	}
	defer buildProc.stop()

	if err := host.Started(); err != nil {
		return err
	}
	d.status("running...")
	return waitForStop(ctx, host, buildProc, buildCfg.Boots)
}

// startAndClaimRelay boots the relay VM and reports it at its loopback-
// forwarded claim port, returning the running relay process once warden has
// claimed it. Until then it watches the relay VM: one that ends by itself, as
// when its boot stops, is reported at once with what its console said last,
// and warden cancels the claim (DRV-48). On a claim failure it stops the
// relay before returning, so the caller only needs to defer stop on success.
func (d *Driver) startAndClaimRelay(ctx context.Context, host driver.Host,
	req *driver.BuildRequest, relay relayBoot) (*vmProcess, error) {
	claimPort, err := driver.FreeLoopbackPort()
	if err != nil {
		return nil, err
	}

	d.status("starting relay...")
	relayProc, err := d.startRelayVM(relay, claimPort)
	if err != nil {
		return nil, fmt.Errorf("starting relay VM: %w", err)
	}

	stopWatch := driver.WatchExit(host, driver.ExitedRelay, relayProc.done,
		func() string {
			return relayStopped(relayProc, filepath.Join(relay.logDir, relayLogName))
		})
	defer stopWatch()
	claimAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(claimPort))
	if err := host.ClaimRelay(ctx, driver.RelayStarted{
		Claim: driver.ClaimEndpoint{Network: driver.ClaimTCP, Address: claimAddr},
		ClaimValues: driver.ClaimValues{Environment: relay.env,
			BuildLink:   req.Link().Claim(),
			UpstreamDNS: driver.UpstreamDNS(req.DNS)},
		GuestOS:     relay.guestOS,
		OldRelayFix: oldRelayFix,
	}); err != nil {
		// First, so that the stop below is not reported as an exit.
		stopWatch()
		relayProc.stop()
		return nil, err
	}
	return relayProc, nil
}

// resolveBuildVMConfig determines how to boot the build VM: either from
// a disk image (with COW overlay + cloud-init) or via direct kernel boot.
func (d *Driver) resolveBuildVMConfig(
	req *driver.BuildRequest, workDir string,
) (*buildVMConfig, error) {
	cfg := &buildVMConfig{
		Arch:     targetArch(req),
		CPUs:     driver.OrDefault(req.CPUs, 4),
		MemoryMB: driver.OrDefault(req.MemoryMB, 4096),
	}

	files, err := guestFiles()
	if err != nil {
		return nil, err
	}
	image, err := hostImage(req)
	if err != nil {
		return nil, err
	}
	if image == "" {
		if isWindowsGuest(req) {
			chain, vars, err := resolveWindowsBaseImage(cfg.Arch, req, d.configFile)
			if err != nil {
				return nil, err
			}
			image = chain[len(chain)-1]
			cfg.BaseChain, cfg.BaseVarsFD = chain, vars
		} else {
			cfg.Kernel, cfg.Initrd, err = writeBuildAssets(files, workDir)
			if err != nil {
				return nil, fmt.Errorf("resolving build assets: %w", err)
			}
			cfg.BootArgs = req.Link().BootArgs()
			return cfg, nil
		}
	}

	image, _ = filepath.Abs(image)
	boots := cfg.BaseChain
	if len(boots) == 0 {
		boots = []string{image}
	}
	if cfg.Boots, err = identify(boots...); err != nil {
		return nil, err
	}
	if cfg.Firmware, err = efiFirmware(cfg.Arch); err != nil {
		return nil, err
	}
	cfg.BaseImage = image

	overlay := filepath.Join(workDir, "build-overlay.qcow2")
	if err := createOverlay(image, overlay); err != nil {
		return nil, err
	}
	cfg.DiskImage = overlay

	// Windows guests use a WARDEN provisioning seed and a static network;
	// Linux guests use a cloud-init NoCloud (CIDATA) seed.
	if isWindowsGuest(req) {
		cfg.Windows = true
		if err := configureWindowsBuildVM(cfg, workDir, files.WindowsWardenIO,
			req.Link()); err != nil {
			return nil, err
		}
		return cfg, nil
	}

	cfg.SeedDir, cfg.SeedISO, err = linuxSeed(workDir, files.LinuxWardenIO, req.Link())
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// createOverlay makes the build's qcow2 overlay over base, which QEMU opens
// here for the first time, its chain already judged; tests replace it.
var createOverlay = func(base, overlay string) error {
	cmd := exec.Command("qemu-img", "create",
		"-f", "qcow2", "-b", base, "-F", "qcow2", overlay)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("creating overlay: %s: %w", string(out), err)
	}
	return nil
}

// linuxSeed writes a Linux build's cloud-init seed directory, with wardenIO in
// it, and its CIDATA ISO in workDir; tests replace it.
var linuxSeed = func(workDir string, wardenIO []byte, link buildlink.Link) (dir, iso string,
	err error) {
	dir, err = linuxguest.SeedFrom(workDir, wardenIO, linuxguest.PowerOff, link)
	if err != nil {
		return "", "", fmt.Errorf("generating cloud-init: %w", err)
	}
	iso = filepath.Join(workDir, "seed.iso")
	if err := linuxguest.GenerateSeedISO(dir, iso, "CIDATA"); err != nil {
		return "", "", fmt.Errorf("generating seed ISO: %w", err)
	}
	return dir, iso, nil
}

// resolveWindowsBaseImage returns the disk chain a Windows build boots from,
// base first, and the UEFI vars to copy for it: the active prepared layer over
// the generalized base, or, for a base installed before the generalizing
// install, that base on its own. A generalized base with no prepared layer is
// a fixable error. Using a prepared layer runs the freshness rules, which may
// start a background refresh, read with configFile.
func resolveWindowsBaseImage(
	arch string, req *driver.BuildRequest, configFile string,
) (chain []string, vars string, err error) {
	ga := goArchOf(arch)
	base := WindowsImagePath(ga)
	if _, err := os.Stat(base); err != nil {
		return nil, "", driver.Fixable(
			fmt.Sprintf("warden image prepare --driver qemu --os windows "+
				"--arch %s --source <install ISO>, or pass --image <path>", ga),
			"no prepared Windows base image at %s", base)
	}
	if _, err := os.Stat(generalizedMarker(ga)); err != nil {
		return []string{base}, windowsVarsPath(ga), nil // installed before the split
	}
	l, ok := activeWindowsLayer(ga)
	if !ok {
		return nil, "", driver.Fixable(prepareFix(ga),
			"the Windows base for %s has not been prepared for builds yet", ga)
	}
	for _, p := range []string{l.Path, l.VarsFD} {
		if _, err := os.Stat(p); err != nil {
			return nil, "", driver.Fixable(prepareFix(ga),
				"prepared Windows layer is incomplete (%s: %v)", p, err)
		}
	}
	if err := ensureFreshWindowsLayer(l, ga, req, configFile, os.Stderr); err != nil {
		return nil, "", err
	}
	return []string{base, l.Path}, l.VarsFD, nil
}

// ensureFreshWindowsLayer applies winguest.CheckFreshness and starts a
// detached re-prepare when one is due, this driver's own image-prepare read
// with configFile, or reports on progress that it did not start; the build
// continues on l either way.
func ensureFreshWindowsLayer(
	l PreparedLayer, ga string, req *driver.BuildRequest, configFile string,
	progress io.Writer,
) error {
	now := time.Now()
	f := winguest.Freshness{PreparedAt: l.PreparedAt, GraceEnd: l.GraceEnd}
	refresh, err := winguest.CheckFreshness(
		f, now, req.ImageRefreshAfter, req.ImageMinGrace, prepareFix(ga))
	if err != nil || !refresh {
		return err
	}
	age := winguest.RoundAge(f.Age(now))
	unlock, free, err := tryHostLock(prepareLockName(ga))
	if err != nil {
		reportRefreshNotStarted(progress, age, err, ga)
		return nil
	}
	if !free {
		return nil
	}
	unlock()
	r, err := newRefresh(ga, configFile)
	if err == nil {
		err = startRefresh(r)
	}
	if err != nil {
		reportRefreshNotStarted(progress, age, err, ga)
		return nil
	}
	fmt.Fprintf(progress, "[warden] prepared Windows layer is %s old; refreshing "+
		"it in the background (log: %s)\n", age, r.log)
	return nil
}

func reportRefreshNotStarted(progress io.Writer, age string, err error, ga string) {
	fmt.Fprintf(progress, "[warden] prepared Windows layer is %s old, and its "+
		"background refresh did not start: %v; run `%s` to refresh it\n",
		age, err, prepareFix(ga))
}

// tryHostLock is driver's; tests replace it.
var tryHostLock = driver.TryHostLock

// configureWindowsBuildVM copies the writable UEFI vars and builds the Windows
// provisioning seed (FAT image), with wardenIO in it, for the build VM, filling
// cfg.VarsFD and cfg.SeedISO.
func configureWindowsBuildVM(cfg *buildVMConfig, workDir string, wardenIO []byte,
	link buildlink.Link) error {
	// Writable UEFI vars carrying the Windows Boot Manager entry that
	// bcdboot wrote during image prep; copied per-build so the base's
	// vars store is never mutated.
	ga := goArchOf(cfg.Arch)
	srcVars := cfg.BaseVarsFD
	if srcVars == "" { // an explicit --image: the installed base's vars
		srcVars = windowsVarsPath(ga)
	}
	if _, err := os.Stat(srcVars); err != nil {
		return driver.Fixable(
			fmt.Sprintf("warden image prepare --driver qemu --os windows "+
				"--arch %s --force --source <install ISO>", ga),
			"windows base UEFI vars not found at %s", srcVars)
	}
	dstVars := filepath.Join(workDir, "build-vars.fd")
	if err := driver.CopyFile(srcVars, dstVars); err != nil {
		return fmt.Errorf("copying UEFI vars: %w", err)
	}
	cfg.VarsFD = dstVars
	cfg.BaseVarsFD = srcVars
	seedDir, err := windowsSeedDir(workDir, wardenIO, link)
	if err != nil {
		return fmt.Errorf("generating windows seed: %w", err)
	}
	cfg.SeedDir = seedDir
	// FAT image (not ISO): Windows reads FAT16 natively via usb-storage
	// with exact long names and a drive letter; our ISO9660 seed shows up
	// as FileSystemType=Unknown with no letter, so the startup task can't
	// run warden-run.ps1.
	seedImg := filepath.Join(workDir, "seed.img")
	if err := generateWindowsSeedFAT(
		seedDir, seedImg, winguest.SeedLabel); err != nil {
		return fmt.Errorf("generating windows seed FAT: %w", err)
	}
	cfg.SeedISO = seedImg
	return nil
}

// checkHost checks what every build needs: the driver's own guest files, also
// for a build that would use only some of them, then of this host the qemu
// binaries, KVM when it is there, and a relay VM's size it can give, of which
// the release's own figure is judged once the release is here
// (relayChoice.size).
func (d *Driver) checkHost() error {
	if _, err := guestFiles(); err != nil {
		return err
	}
	if err := d.checkPrereqs(); err != nil {
		return err
	}
	if err := d.checkKVM(); err != nil {
		return err
	}
	_, err := d.relay.size(nil)
	return err
}

// kvmDevice is Linux's KVM; tests replace it.
var kvmDevice = "/dev/kvm"

// checkKVM refuses a KVM that is there and that this user cannot open, which
// detectAccel would choose and QEMU then fail on. One that is absent leaves
// detectAccel's software emulation, with its warning.
func (d *Driver) checkKVM() error {
	if runtime.GOOS != "linux" || d.Accel != "" && d.Accel != "kvm" {
		return nil
	}
	if _, err := os.Stat(kvmDevice); err != nil {
		return nil
	}
	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	if err == nil {
		return f.Close()
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err // the message names the device itself
	}
	return driver.Fixable("add your user to the kvm group (sudo usermod -aG kvm $USER) "+
		"and log in again", "%s is not usable by this user: %v", kvmDevice, err)
}

func (d *Driver) checkPrereqs() error {
	binary := d.qemuBinary(hostQEMUArch())
	if _, err := exec.LookPath(binary); err != nil {
		return driver.Fixable(qemuInstallHint(),
			"qemu driver requires %s but it was not found in PATH", binary)
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return driver.Fixable(qemuInstallHint()+" (qemu-img ships with qemu)",
			"qemu driver requires qemu-img but it was not found in PATH")
	}
	return nil
}

// qemuInstallHint is how to install qemu on this OS.
func qemuInstallHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "install it: brew install qemu"
	case "windows":
		return "install it: winget install " +
			"SoftwareFreedomConservancy.QEMU (or scoop install qemu)"
	default:
		return "install it: apt install qemu-system qemu-utils " +
			"(or your distro's equivalent)"
	}
}

// detectAccel returns the best available acceleration for this host.
func (d *Driver) detectAccel() string {
	if d.Accel != "" {
		return d.Accel
	}
	switch runtime.GOOS {
	case "darwin":
		return "hvf"
	case "linux":
		if _, err := os.Stat(kvmDevice); err == nil {
			return "kvm"
		}
		fmt.Fprintf(os.Stderr,
			"[warden] WARNING: %s not available; "+
				"using software emulation (much slower)\n", kvmDevice)
		return "tcg"
	case "windows":
		return "whpx"
	default:
		return "tcg"
	}
}

// qemuBinary returns the QEMU system binary for the given architecture.
func (d *Driver) qemuBinary(arch string) string {
	if d.QEMUBinary != "" {
		return d.QEMUBinary
	}
	return qemuProgram(arch)
}

// qemuProgram is the name of QEMU's system emulator for arch, as QEMU names
// it.
func qemuProgram(arch string) string { return qemuPrefix + arch }

func hostQEMUArch() string { return qemuArch(runtime.GOARCH) }

// qemuArch is QEMU's name of the architecture goarch.
func qemuArch(goarch string) string {
	switch goarch {
	case "arm64":
		return "aarch64"
	case "amd64":
		return "x86_64"
	default:
		return goarch
	}
}

// targetArch determines the QEMU architecture string from the build request.
func targetArch(req *driver.BuildRequest) string {
	return hostQEMUArch()
}

// guestFiles are the files the driver embeds; tests replace it.
var guestFiles = guestfiles.Get

// rebuildDirectBoot is the one-time rebuild of the direct-boot initramfs.
const rebuildDirectBoot = "make build in buildwarden-driver-qemu"

// The direct-boot build VM's kernel and launcher initramfs in a build's work
// directory.
const (
	buildKernel = "build-vm-vmlinuz"
	buildInitrd = "build-vm-initramfs.cpio.gz"
)

// directBootStamp describes the direct-boot initramfs's link-channel stamp,
// not found in a driver built without its guest files, whose files are nil.
func directBootStamp(files *guestfiles.Files) driver.LauncherStamp {
	st := driver.LauncherStamp{What: "qemu direct-boot initramfs", Rebuild: rebuildDirectBoot}
	if files != nil {
		st.Embedded, st.Content = true, files.Stamp
	}
	return st
}

// LauncherStamps lists the qemu launcher assets with a link-channel stamp:
// the direct-boot initramfs (only builds without a disk image use it).
func LauncherStamps() []driver.LauncherStamp {
	files, _ := guestFiles() // checkHost refuses a driver without them
	return []driver.LauncherStamp{directBootStamp(files)}
}

// writeBuildAssets writes the embedded direct-boot kernel and initramfs into
// the build's work directory, for QEMU to boot, refusing an initramfs whose
// init predates the per-build link. They go with the work directory: no cache
// keeps them, as a copy that outlived the build would be one more to check.
func writeBuildAssets(files *guestfiles.Files, workDir string) (kernel, initrd string,
	err error) {
	if err := directBootStamp(files).Check(); err != nil {
		return "", "", err
	}
	kernel, initrd = filepath.Join(workDir, buildKernel), filepath.Join(workDir, buildInitrd)
	if err := os.WriteFile(kernel, files.Kernel, 0o600); err != nil {
		return "", "", fmt.Errorf("writing the kernel: %w", err)
	}
	if err := os.WriteFile(initrd, files.Initramfs, 0o600); err != nil {
		return "", "", fmt.Errorf("writing the initramfs: %w", err)
	}
	return kernel, initrd, nil
}

// hostRefusal refuses a host the driver cannot keep the build link on:
// Windows, where no child can inherit a socket, so the link would have to be
// a named one another process could reach first.
func hostRefusal(goos string) error {
	if goos != "windows" {
		return nil
	}
	return driver.Fixable("use the hyperv driver on Windows (--driver hyperv)",
		"the qemu driver runs builds on macOS and Linux only: on Windows it cannot "+
			"give the build VM its link to the relay as an inherited socket")
}

// The debug knobs the driver refuses, and what each reaches the build VM
// with.
var knobs = []struct{ name, what string }{
	{"WARDEN_QEMU_BUILD_VNC", "a VNC display"},
	{"WARDEN_QEMU_BUILD_MONITOR", "a QEMU monitor"},
}

// knobRefusal refuses a build while either debug knob is set and not empty:
// each would be a host endpoint acting on the build VM, which any process of
// the user can reach.
func knobRefusal(getenv func(string) string) error {
	var names, whats []string
	for _, k := range knobs {
		if getenv(k.name) != "" {
			names = append(names, k.name)
			whats = append(whats, k.what)
		}
	}
	switch len(names) {
	case 0:
		return nil
	case 1:
		return driver.Fixable("unset "+names[0], "%s is set: %s reaches into the "+
			"build VM from the host, which the build link does not allow", names[0],
			whats[0])
	}
	both := strings.Join(names, " and ")
	return driver.Fixable("unset "+both, "%s are set: %s reach into the build VM "+
		"from the host, which the build link does not allow", both,
		strings.Join(whats, " and "))
}

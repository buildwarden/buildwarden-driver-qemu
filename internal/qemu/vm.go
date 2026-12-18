package qemu

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden/relaycfg"
)

// vmProcess wraps a running QEMU subprocess.
type vmProcess struct {
	cmd  *exec.Cmd
	name string
}

// socketName is the stream socket between the relay VM and the build VM, in
// the build's work directory. Both QEMUs run in the work directory and name
// the socket relative to it: a unix socket's path is limited (104 bytes on
// macOS, 108 on Linux), and a long temporary root makes the work directory's
// absolute path longer than that, where QEMU then never listens.
const socketName = "vlan.sock"

// qemuCommand is a QEMU of the build: it runs in the work directory, in its
// own process group, and names the work directory by its pid file, so that
// its command line names the work directory from its start whatever else it
// boots from (reap finds the build's QEMUs by it).
func (d *Driver) qemuCommand(binary, name, workDir string, args []string) *exec.Cmd {
	args = append(args, "-pidfile", filepath.Join(workDir, name+".pid"))
	cmd := exec.Command(binary, args...)
	cmd.Dir = workDir
	cmd.Stdout = d.vmOutput()
	cmd.Stderr = d.vmOutput()
	cmd.SysProcAttr = procGroupAttr()
	return cmd
}

func (d *Driver) startRelayVM(
	kernelPath, initrdPath, workDir string, claimPort int, claimToken string,
) (*vmProcess, error) {
	cmd := d.relayVMCommand(kernelPath, initrdPath, workDir, claimPort, claimToken)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting relay QEMU: %w", err)
	}
	return &vmProcess{cmd: cmd, name: "relay"}, nil
}

// relayVMCommand is the relay VM's QEMU: the server end of the build's
// stream socket, and user networking as its upstream.
func (d *Driver) relayVMCommand(
	kernelPath, initrdPath, workDir string, claimPort int, claimToken string,
) *exec.Cmd {
	arch := hostQEMUArch()
	accel := d.detectAccel()
	binary := d.qemuBinary(arch)

	buildNet := "stream,id=buildnet,server=on,addr.type=unix,addr.path=" + socketName
	// User networking is the relay's upstream; the claim port is forwarded
	// to host loopback only.
	userNet := fmt.Sprintf(
		"user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:%d-:%d",
		claimPort, relaycfg.DefaultPort)
	cmdline := consoleArg(arch) + " warden.net=dhcp warden.claim_token=" + claimToken

	args := []string{
		"-machine", fmt.Sprintf("virt,accel=%s", accel),
		"-cpu", cpuForAccel(accel, arch),
		"-m", "512",
		"-smp", "2",
		"-nodefaults",
		"-display", "none",
		"-chardev", "stdio,id=ser0",
		"-serial", "chardev:ser0",
		"-kernel", kernelPath,
		"-initrd", initrdPath,
		"-append", cmdline,
		"-device", "virtio-net-pci,netdev=buildnet",
		"-netdev", buildNet,
		"-device", "virtio-net-pci,netdev=usernet",
		"-netdev", userNet,
		"-device", "virtio-rng-pci",
	}
	return d.qemuCommand(binary, "relay", workDir, args)
}

// buildVMConfig holds parameters for the build VM.
type buildVMConfig struct {
	Arch     string
	CPUs     int
	MemoryMB int

	// Disk image boot (production path)
	DiskImage string
	SeedISO   string // cloud-init NoCloud ISO (Linux); FAT seed image (Win)

	// Windows guests need the same device model as image prep: NVMe OS disk,
	// a writable UEFI vars store carrying the Windows Boot Manager entry, and
	// the WARDEN seed as a FAT usb-storage disk (Windows reads FAT16 in-box
	// with a drive letter and exact long names).
	Windows bool
	VarsFD  string

	// Direct kernel boot (lightweight/test path). BootArgs are the build
	// link's kernel command-line keys the direct-boot init reads.
	Kernel   string
	Initrd   string
	BootArgs string

	// What the build boots from, for the environment record: the read-only
	// base under DiskImage's overlay, the cached UEFI vars VarsFD was copied
	// from, and the seed directory SeedISO was built from.
	BaseImage  string
	BaseChain  []string // Windows: generalized base then prepared layer
	BaseVarsFD string
	SeedDir    string
}

func (d *Driver) startBuildVM(cfg *buildVMConfig, workDir string) (*vmProcess, error) {
	cmd, err := d.buildVMCommand(cfg, workDir)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting build QEMU: %w", err)
	}
	return &vmProcess{cmd: cmd, name: "build"}, nil
}

// buildVMCommand is the build VM's QEMU: its one network is the client end
// of the stream socket the relay VM serves.
func (d *Driver) buildVMCommand(cfg *buildVMConfig, workDir string) (*exec.Cmd, error) {
	accel := d.detectAccel()
	binary := d.qemuBinary(cfg.Arch)

	relayNet := "stream,id=relaynet,addr.type=unix,addr.path=" + socketName

	args := []string{
		"-machine", fmt.Sprintf("virt,accel=%s", accel),
		"-cpu", cpuForAccel(accel, cfg.Arch),
		"-m", fmt.Sprintf("%d", cfg.MemoryMB),
		"-smp", fmt.Sprintf("%d", cfg.CPUs),
		"-nodefaults",
		"-display", "none",
		"-chardev", "stdio,id=ser0",
		"-serial", "chardev:ser0",
	}

	if cfg.DiskImage != "" && cfg.Windows {
		// Windows: same in-box device model as image prep — NVMe OS disk
		// (bootindex=0), writable vars pflash carrying the Boot Manager entry,
		// and the WARDEN seed as a usb-storage CD-ROM.
		args = append(args,
			"-device", "ramfb",
			"-drive", fmt.Sprintf(
				"if=pflash,format=raw,readonly=on,file=%s", efiCodePath(cfg.Arch)),
			"-drive", fmt.Sprintf("if=pflash,format=raw,file=%s", cfg.VarsFD),
			"-device", "qemu-xhci,id=xhci",
			"-device", "usb-kbd,bus=xhci.0",
			"-device", "usb-tablet,bus=xhci.0",
			"-drive", fmt.Sprintf(
				"if=none,id=osdisk,file=%s,format=qcow2", cfg.DiskImage),
			"-device", "nvme,drive=osdisk,serial=wardenwin,bootindex=0",
		)
		if cfg.SeedISO != "" {
			// Seed as a second NVMe disk (in-box stornvme.sys). usb-storage in
			// disk mode did not enumerate in the guest (get-disk showed only
			// the OS disk), though usb-storage CD-ROM did. NVMe is proven to
			// enumerate (the OS disk uses it); Windows mounts the MBR+FAT16
			// partition as a fixed volume with a drive letter, which the
			// warden-run startup task needs.
			args = append(args,
				"-drive", fmt.Sprintf(
					"if=none,id=seed,format=raw,file=%s", cfg.SeedISO),
				"-device", "nvme,drive=seed,serial=wardenseed",
			)
		}
	} else if cfg.DiskImage != "" {
		drive := fmt.Sprintf(
			"file=%s,format=qcow2,if=virtio", cfg.DiskImage)
		args = append(args,
			"-drive", drive,
			"-bios", efiCodePath(cfg.Arch),
		)
		if cfg.SeedISO != "" {
			args = append(args,
				"-drive", fmt.Sprintf(
					"file=%s,format=raw,if=none,id=cidata,"+
						"media=cdrom,readonly=on", cfg.SeedISO),
				"-device", "virtio-blk-pci,drive=cidata",
			)
		}
	} else {
		args = append(args,
			"-kernel", cfg.Kernel,
			"-initrd", cfg.Initrd,
			"-append", directBootAppend(cfg),
		)
	}

	args = append(args,
		"-device", "virtio-net-pci,netdev=relaynet",
		"-netdev", relayNet,
		"-device", "virtio-rng-pci",
	)

	// Debug knobs (build VM only): attach a loopback VNC / HMP monitor to
	// observe the guest — Windows guests write nothing to serial, so this is
	// the only way to see the warden-io / networking phase.
	// A relative socket path in either is the driver's working directory's,
	// not the work directory's, which QEMU runs in (debugSocket).
	if vnc := os.Getenv("WARDEN_QEMU_BUILD_VNC"); vnc != "" {
		if opts, ok := strings.CutPrefix(vnc, "unix:"); ok {
			opts, err := debugSocket(workDir, "vnc", opts)
			if err != nil {
				return nil, fmt.Errorf("WARDEN_QEMU_BUILD_VNC: %w", err)
			}
			vnc = "unix:" + opts
		}
		args = append(args, "-vnc", vnc)
	}
	if mon := os.Getenv("WARDEN_QEMU_BUILD_MONITOR"); mon != "" {
		mon, err := debugSocket(workDir, "monitor", mon)
		if err != nil {
			return nil, fmt.Errorf("WARDEN_QEMU_BUILD_MONITOR: %w", err)
		}
		args = append(args, "-monitor", "unix:"+mon+",server,nowait")
	}
	return d.qemuCommand(binary, "build", workDir, args), nil
}

// debugSocket is a debug knob's unix socket as QEMU, in the work directory,
// reaches it. opts is QEMU option text: the socket's path runs to its first
// single comma (a doubled comma is a literal one), and the rest is options.
// An absolute path reaches QEMU as given. A relative one is the driver's
// working directory's, where QEMU bound it when it ran there: it becomes
// <link>/<file name>, through a link in the work directory to the path's
// directory, so that what QEMU binds stays within a unix socket path's limit
// and holds none of the commas the directory's own path may, however long
// that path is. The link goes with the work directory.
func debugSocket(workDir, link, opts string) (string, error) {
	path, rest := splitQEMUOpt(opts)
	if path == "" || filepath.IsAbs(path) {
		return opts, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := os.Symlink(filepath.Dir(abs), filepath.Join(workDir, link)); err != nil {
		return "", fmt.Errorf("reaching %s from the work directory: %w "+
			"(give the socket an absolute path)", path, err)
	}
	return strings.ReplaceAll(filepath.Join(link, filepath.Base(abs)), ",", ",,") + rest, nil
}

// splitQEMUOpt splits QEMU option text at its first single comma, as QEMU
// does: the first value, with each doubled comma made one, and the rest from
// that comma on.
func splitQEMUOpt(s string) (value, rest string) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			if i+1 == len(s) || s[i+1] != ',' {
				return b.String(), s[i:]
			}
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String(), ""
}

func (p *vmProcess) stop() {
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = p.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-done
	}
}

func (d *Driver) vmOutput() io.Writer {
	if d.Verbose {
		return os.Stderr
	}
	return io.Discard
}

// directBootAppend is the direct-boot build VM's kernel command line: its
// console and the build link's keys.
func directBootAppend(cfg *buildVMConfig) string {
	if cfg.BootArgs == "" {
		return consoleArg(cfg.Arch)
	}
	return consoleArg(cfg.Arch) + " " + cfg.BootArgs
}

func consoleArg(arch string) string {
	if arch == "x86_64" {
		return "console=ttyS0"
	}
	return "console=ttyAMA0"
}

func cpuForAccel(accel, arch string) string {
	switch {
	case accel == "hvf" && arch == "aarch64":
		return "host"
	case accel == "kvm":
		return "host"
	case arch == "aarch64":
		return "cortex-a72"
	case arch == "x86_64":
		return "qemu64"
	default:
		return "max"
	}
}

func efiCodePath(arch string) string {
	switch arch {
	case "aarch64":
		candidates := []string{
			"/opt/homebrew/share/qemu/edk2-aarch64-code.fd",
			"/usr/share/qemu/edk2-aarch64-code.fd",
			"/usr/share/OVMF/AAVMF_CODE.fd",
		}
		for _, p := range candidates {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return "edk2-aarch64-code.fd"
	case "x86_64":
		candidates := []string{
			"/opt/homebrew/share/qemu/edk2-x86_64-code.fd",
			"/usr/share/qemu/edk2-x86_64-code.fd",
			"/usr/share/OVMF/OVMF_CODE.fd",
		}
		for _, p := range candidates {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return "edk2-x86_64-code.fd"
	default:
		return ""
	}
}

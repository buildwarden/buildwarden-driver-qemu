package qemu

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden/relaycfg"
)

// vmProcess wraps a running QEMU subprocess.
type vmProcess struct {
	cmd  *exec.Cmd
	name string
}

// linkFD is the descriptor each QEMU has its end of the build's link at: the
// first of ExtraFiles.
const linkFD = 3

// linkNetdev is a QEMU's NIC backend on its end of the build's link (newLink),
// inherited at linkFD: a connected stream socket, so neither QEMU listens and
// the link has no name anything else could connect to.
func linkNetdev(id string) string {
	return fmt.Sprintf("stream,id=%s,server=off,addr.type=fd,addr.str=%d", id, linkFD)
}

// qemuCommand is a QEMU of the build: it runs in the work directory, in its
// own process group, inherits its end of the build's link at linkFD and
// nothing else, and names the work directory by its pid file, so that its
// command line names the work directory from its start whatever else it
// boots from (reap finds the build's QEMUs by it).
func (d *Driver) qemuCommand(binary, name, workDir string, end *os.File,
	args []string) *exec.Cmd {
	args = append(args, "-pidfile", filepath.Join(workDir, name+".pid"))
	cmd := exec.Command(binary, args...)
	cmd.Dir = workDir
	cmd.Stdout = d.vmOutput()
	cmd.Stderr = d.vmOutput()
	cmd.ExtraFiles = []*os.File{end}
	cmd.SysProcAttr = procGroupAttr()
	return cmd
}

// startQEMU starts cmd and then closes the end of the link it handed over,
// so that the QEMU alone holds it.
func startQEMU(cmd *exec.Cmd, name string) (*vmProcess, error) {
	err := cmd.Start()
	for _, f := range cmd.ExtraFiles {
		_ = f.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("starting %s QEMU: %w", name, err)
	}
	return &vmProcess{cmd: cmd, name: name}, nil
}

func (d *Driver) startRelayVM(relay relayBoot, claimPort int) (*vmProcess, error) {
	return startQEMU(d.relayVMCommand(relay, claimPort), "relay")
}

// relayVMCommand is the relay VM's QEMU: the relay's end of the build's link,
// and user networking as its upstream.
func (d *Driver) relayVMCommand(relay relayBoot, claimPort int) *exec.Cmd {
	arch := hostQEMUArch()
	accel := d.detectAccel()
	binary := d.qemuBinary(arch)

	buildNet := linkNetdev("buildnet")
	// User networking is the relay's upstream; the claim port is forwarded
	// to host loopback only.
	userNet := fmt.Sprintf(
		"user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:%d-:%d",
		claimPort, relaycfg.DefaultPort)
	cmdline := consoleArg(arch) + " warden.net=dhcp warden.claim_token=" + relay.token

	args := []string{
		"-machine", fmt.Sprintf("virt,accel=%s", accel),
		"-cpu", cpuForAccel(accel, arch),
		"-m", "512",
		"-smp", "2",
		"-nodefaults",
		"-display", "none",
		"-chardev", "stdio,id=ser0",
		"-serial", "chardev:ser0",
		"-kernel", relay.kernel,
		"-initrd", relay.initrd,
		"-append", cmdline,
		"-device", "virtio-net-pci,netdev=buildnet",
		"-netdev", buildNet,
		"-device", "virtio-net-pci,netdev=usernet",
		"-netdev", userNet,
		"-device", "virtio-rng-pci",
	}
	return d.qemuCommand(binary, "relay", relay.workDir, relay.relayEnd, args)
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

func (d *Driver) startBuildVM(cfg *buildVMConfig, workDir string,
	end *os.File) (*vmProcess, error) {
	return startQEMU(d.buildVMCommand(cfg, workDir, end), "build")
}

// buildVMCommand is the build VM's QEMU: its one network is the build's end
// of the link, whose other end the relay VM's QEMU alone holds. Its devices
// are its disks, its seed, that NIC and an entropy source from QEMU's own:
// no display, monitor or host socket (docs/driver.md, "The build link").
func (d *Driver) buildVMCommand(cfg *buildVMConfig, workDir string,
	end *os.File) *exec.Cmd {
	accel := d.detectAccel()
	binary := d.qemuBinary(cfg.Arch)

	relayNet := linkNetdev("relaynet")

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

	return d.qemuCommand(binary, "build", workDir, end, args)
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

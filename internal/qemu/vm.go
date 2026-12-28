package qemu

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden/relaycfg"
)

// vmProcess wraps a running QEMU subprocess.
type vmProcess struct {
	cmd *exec.Cmd
	// done is closed once the QEMU has ended and all it wrote is in console.
	done    chan struct{}
	console *console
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
// boots from (reap finds the build's QEMUs by it). What the VM's serial
// console and the QEMU itself write goes to startQEMU's console.
func (d *Driver) qemuCommand(binary, name, workDir string, end *os.File,
	args []string) *exec.Cmd {
	args = append(args, "-pidfile", filepath.Join(workDir, name+".pid"))
	cmd := exec.Command(binary, args...)
	cmd.Dir = workDir
	cmd.ExtraFiles = []*os.File{end}
	cmd.SysProcAttr = procGroupAttr()
	return cmd
}

// startQEMU starts cmd, its output going to out, and then closes the end of
// the link it handed over, so that the QEMU alone holds it. log, when not
// nil, is a file out writes to, closed once the QEMU has ended.
func startQEMU(cmd *exec.Cmd, name string, out *console, log *os.File) (*vmProcess, error) {
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Start()
	for _, f := range cmd.ExtraFiles {
		_ = f.Close()
	}
	if err != nil {
		log.Close()
		return nil, fmt.Errorf("starting %s QEMU: %w", name, err)
	}
	p := &vmProcess{cmd: cmd, console: out, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // how it ended is in cmd.ProcessState
		out.close()
		log.Close()
		close(p.done)
	}()
	return p, nil
}

// startRelayVM starts the relay VM's QEMU, its console kept in relay.log
// (LINUXVM-21) with the claim token replaced.
func (d *Driver) startRelayVM(relay relayBoot, claimPort int) (*vmProcess, error) {
	log, err := openRelayLog(relay.logDir)
	if err != nil {
		return nil, err
	}
	return startQEMU(d.relayVMCommand(relay, claimPort), "relay",
		newConsole(relay.token, log, d.vmOutput()), log)
}

// relayVMCommand is the relay VM's QEMU, booting the release's kernel and
// initramfs as their shape says (LINUXVM-7 to LINUXVM-12 and LINUXVM-25). Its
// first NIC, the image's eth0, is the relay's end of the build's link, and
// its second user networking, its upstream, addressed by DHCP (no
// warden.net). With -no-reboot and panic=-1 a panic or a reset ends the QEMU:
// a machine that booted again could be claimed twice with one token.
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
	cmdline := consoleArg(arch) + " panic=-1 warden.claim_token=" + relay.token

	args := []string{
		"-machine", machineArg(arch, accel),
		"-cpu", cpuForAccel(accel, arch),
		"-m", strconv.Itoa(relay.size.MemoryMiB),
		"-smp", strconv.Itoa(relay.size.CPUs),
		"-no-reboot",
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
	Firmware  string // UEFI firmware (efiFirmware)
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

	// Boots are the read-only disks among them, identified before they are
	// recorded (imageswap.go).
	Boots []bootFile
}

func (d *Driver) startBuildVM(cfg *buildVMConfig, workDir string,
	end *os.File) (*vmProcess, error) {
	return startQEMU(d.buildVMCommand(cfg, workDir, end), "build",
		newConsole("", d.vmOutput()), nil)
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
		"-machine", machineArg(cfg.Arch, accel),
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
				"if=pflash,format=raw,readonly=on,file=%s", cfg.Firmware),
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
		args = append(append(args, "-drive", drive),
			firmwareArgs(cfg.Arch, cfg.Firmware)...)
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
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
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

// machineArg is QEMU's machine for a guest of arch, the host's: virt on
// arm64 and q35 on x86-64, for every VM the driver boots.
func machineArg(arch, accel string) string {
	machine := "virt"
	if arch == "x86_64" {
		machine = "q35"
	}
	return machine + ",accel=" + accel
}

// cpuForAccel is the CPU model: the host's own under HVF and KVM, else one
// QEMU emulates. qemu64 is left for WHPX alone, which a Windows image prepare
// may still run on.
func cpuForAccel(accel, arch string) string {
	switch {
	case accel == "hvf" || accel == "kvm":
		return "host"
	case arch == "aarch64":
		return "cortex-a72"
	case arch == "x86_64" && accel == "whpx":
		return "qemu64"
	}
	return "max"
}

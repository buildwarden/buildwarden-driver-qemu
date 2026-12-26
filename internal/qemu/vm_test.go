package qemu

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// Both QEMUs run in the work directory, take their end of the build's link
// by descriptor and inherit that end alone, and name no socket path; each
// command line names the work directory from its start, which reap finds the
// build's QEMUs by: the relay, a direct-boot build VM, whose kernel and
// initramfs are outside the work directory, and a disk build VM.
func TestQEMUsTakeTheirEndOfTheLink(t *testing.T) {
	root := filepath.Join(t.TempDir(), strings.Repeat("r", 120))
	workDir := filepath.Join(root, workDirPrefix(reapID)+"1234")
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	relayEnd, buildEnd := os.NewFile(100, "relay link"), os.NewFile(101, "build link")

	for _, tc := range []struct {
		name string
		cmd  *exec.Cmd
		end  *os.File
	}{
		{"relay", d.relayVMCommand(relayBoot{kernel: filepath.Join(workDir, "relay-kernel"),
			initrd: filepath.Join(workDir, "relay-initramfs"), workDir: workDir,
			token: "token", relayEnd: relayEnd, buildEnd: buildEnd}, 40000), relayEnd},
		{"direct-boot build", d.buildVMCommand(&buildVMConfig{Arch: "aarch64", CPUs: 1,
			MemoryMB: 512, Kernel: "/assets/build-vm-vmlinuz",
			Initrd: "/assets/build-vm-initramfs.cpio.gz"}, workDir, buildEnd), buildEnd},
		{"disk build", d.buildVMCommand(&buildVMConfig{Arch: "aarch64", CPUs: 1,
			MemoryMB: 512, DiskImage: filepath.Join(workDir, "build-overlay.qcow2")},
			workDir, buildEnd), buildEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cmd.Dir != workDir {
				t.Errorf("runs in %q, want the work directory %q", tc.cmd.Dir, workDir)
			}
			if !slices.Equal(tc.cmd.ExtraFiles, []*os.File{tc.end}) {
				t.Errorf("inherits %v, want its own end %v alone", tc.cmd.ExtraFiles, tc.end)
			}
			var stream []string
			for i, a := range tc.cmd.Args {
				if a == "-netdev" && strings.HasPrefix(tc.cmd.Args[i+1], "stream,") {
					stream = append(stream, tc.cmd.Args[i+1])
				}
				if strings.Contains(a, "addr.path=") || strings.Contains(a, "vlan.sock") ||
					strings.Contains(a, "unix:") {
					t.Errorf("argument %q names a socket path", a)
				}
			}
			want := []string{"stream,id=" + map[bool]string{true: "buildnet",
				false: "relaynet"}[tc.name == "relay"] +
				",server=off,addr.type=fd,addr.str=3"}
			if !slices.Equal(stream, want) {
				t.Errorf("stream netdevs %q, want %q", stream, want)
			}
			if !namesWorkDir(tc.cmd.Args[1:], root, reapID) {
				t.Errorf("command line %q does not name the work directory", tc.cmd.Args)
			}
		})
	}
}

// deviceFlags are the QEMU options that give a VM a device, a host endpoint
// or something to boot.
var deviceFlags = []string{"-device", "-drive", "-netdev", "-chardev", "-serial",
	"-display", "-vnc", "-monitor", "-qmp", "-virtfs", "-fsdev", "-usb", "-parallel",
	"-spice", "-gdb", "-bios", "-kernel", "-initrd", "-nodefaults", "-nic", "-net"}

// devices are the device options of a QEMU command line, in order: each
// flag with its value, but -nodefaults, which has none.
func devices(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-nodefaults":
			out = append(out, args[i])
		case slices.Contains(deviceFlags, args[i]) && i+1 < len(args):
			out = append(out, args[i]+" "+args[i+1])
			i++
		}
	}
	return out
}

// The build VM's devices are its disks, its seed, its one NIC (the build's
// end of the link) and virtio-rng, in each configuration, with no display,
// monitor, shared directory or host socket: the class rests on it
// (docs/driver.md, "The build link"). WARDEN_QEMU_BUILD_VNC and
// WARDEN_QEMU_BUILD_MONITOR, which Preflight refuses, are not read here.
func TestBuildVMDeviceSet(t *testing.T) {
	t.Setenv("WARDEN_QEMU_BUILD_VNC", "127.0.0.1:1")
	t.Setenv("WARDEN_QEMU_BUILD_MONITOR", "monitor.sock")
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	workDir := filepath.Join(t.TempDir(), workDirPrefix(reapID)+"1234")
	overlay := filepath.Join(workDir, "build-overlay.qcow2")
	common := []string{"-nodefaults", "-display none", "-chardev stdio,id=ser0",
		"-serial chardev:ser0"}
	tail := []string{"-device virtio-net-pci,netdev=relaynet",
		"-netdev stream,id=relaynet,server=off,addr.type=fd,addr.str=3",
		"-device virtio-rng-pci"}
	const efi = "/fw/code.fd"
	for _, tc := range []struct {
		name string
		cfg  buildVMConfig
		want []string
	}{
		{"direct boot", buildVMConfig{Kernel: "/a/build-vm-vmlinuz",
			Initrd: "/a/build-vm-initramfs.cpio.gz"},
			[]string{"-kernel /a/build-vm-vmlinuz", "-initrd /a/build-vm-initramfs.cpio.gz"}},
		{"linux disk", buildVMConfig{DiskImage: overlay,
			SeedISO: filepath.Join(workDir, "seed.iso")},
			[]string{"-drive file=" + overlay + ",format=qcow2,if=virtio", "-bios " + efi,
				"-drive file=" + filepath.Join(workDir, "seed.iso") +
					",format=raw,if=none,id=cidata,media=cdrom,readonly=on",
				"-device virtio-blk-pci,drive=cidata"}},
		{"windows disk", buildVMConfig{DiskImage: overlay, Windows: true,
			VarsFD:  filepath.Join(workDir, "build-vars.fd"),
			SeedISO: filepath.Join(workDir, "seed.img")},
			[]string{"-device ramfb",
				"-drive if=pflash,format=raw,readonly=on,file=" + efi,
				"-drive if=pflash,format=raw,file=" + filepath.Join(workDir, "build-vars.fd"),
				"-device qemu-xhci,id=xhci", "-device usb-kbd,bus=xhci.0",
				"-device usb-tablet,bus=xhci.0",
				"-drive if=none,id=osdisk,file=" + overlay + ",format=qcow2",
				"-device nvme,drive=osdisk,serial=wardenwin,bootindex=0",
				"-drive if=none,id=seed,format=raw,file=" + filepath.Join(workDir, "seed.img"),
				"-device nvme,drive=seed,serial=wardenseed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.Arch, cfg.CPUs, cfg.MemoryMB, cfg.Firmware = "aarch64", 1, 512, efi
			cmd := d.buildVMCommand(&cfg, workDir, os.NewFile(101, "build link"))
			want := append(append(append([]string{}, common...), tc.want...), tail...)
			if got := devices(cmd.Args[1:]); !slices.Equal(got, want) {
				t.Errorf("devices\n%s\nwant\n%s", strings.Join(got, "\n"),
					strings.Join(want, "\n"))
			}
		})
	}
}

// argOf is the value of the option name on a QEMU's command line, "" for none.
func argOf(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// A disk image's firmware is read-only flash on x86-64, where -bios would
// refuse QEMU's own, and -bios on arm64.
func TestDiskFirmware(t *testing.T) {
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	for arch, want := range map[string]string{"aarch64": "-bios /c.fd",
		"x86_64": "-drive if=pflash,format=raw,readonly=on,file=/c.fd"} {
		args := devices(d.buildVMCommand(&buildVMConfig{Arch: arch, DiskImage: "/d.qcow2",
			Firmware: "/c.fd"}, "/w", os.NewFile(101, "build link")).Args)
		if !slices.Contains(args, want) || strings.Count(strings.Join(args, " "), "/c.fd") != 1 {
			t.Errorf("%s: %q has no %q", arch, args, want)
		}
	}
}

// The relay VM boots the release's files as their shape says: its first NIC
// on the relay's end of the link, its second the user network, whose only
// host port is the claim port on loopback, and virtio-rng; a panic or a reset
// ends it (-no-reboot, panic=-1); its command line has those words exactly,
// no warden.net among them, and its size is what the kit decided.
func TestRelayVMCommand(t *testing.T) {
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	args := d.relayVMCommand(relayBoot{kernel: "/w/k", initrd: "/w/i", workDir: "/w",
		size: relaysource.VMSize{MemoryMiB: 768, CPUs: 3}, token: "t",
		relayEnd: os.NewFile(100, "relay link")}, 40000).Args[1:]
	want := []string{"-nodefaults", "-display none", "-chardev stdio,id=ser0",
		"-serial chardev:ser0", "-kernel /w/k", "-initrd /w/i",
		"-device virtio-net-pci,netdev=buildnet",
		"-netdev stream,id=buildnet,server=off,addr.type=fd,addr.str=3",
		"-device virtio-net-pci,netdev=usernet",
		"-netdev user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:40000-:8301",
		"-device virtio-rng-pci"}
	if got := devices(args); !slices.Equal(got, want) {
		t.Errorf("devices\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Contains(args, "-no-reboot") {
		t.Errorf("no -no-reboot in %q", args)
	}
	if m, n := argOf(args, "-m"), argOf(args, "-smp"); m != "768" || n != "3" {
		t.Errorf("-m %s -smp %s, want 768 and 3", m, n)
	}
	append := consoleArg(hostQEMUArch()) + " panic=-1 warden.claim_token=t"
	if got := argOf(args, "-append"); got != append {
		t.Errorf("-append %q, want %q", got, append)
	}
}

// The machine, the CPU and the console follow the guest's architecture and
// the acceleration; qemu64, the x86-64 CPU without KVM until now, lacks what
// x86-64 distributions are built for.
func TestMachine(t *testing.T) {
	for _, tc := range []struct{ arch, accel, machine, cpu, console string }{
		{"aarch64", "hvf", "virt,accel=hvf", "host", "console=ttyAMA0"},
		{"aarch64", "kvm", "virt,accel=kvm", "host", "console=ttyAMA0"},
		{"aarch64", "tcg", "virt,accel=tcg", "cortex-a72", "console=ttyAMA0"},
		{"x86_64", "kvm", "q35,accel=kvm", "host", "console=ttyS0"},
		{"x86_64", "tcg", "q35,accel=tcg", "max", "console=ttyS0"},
		{"x86_64", "whpx", "q35,accel=whpx", "qemu64", "console=ttyS0"},
	} {
		if m, c, con := machineArg(tc.arch, tc.accel), cpuForAccel(tc.accel, tc.arch),
			consoleArg(tc.arch); m != tc.machine || c != tc.cpu || con != tc.console {
			t.Errorf("%s under %s: %s, %s, %s; want %s, %s, %s", tc.arch, tc.accel, m, c,
				con, tc.machine, tc.cpu, tc.console)
		}
		d := &Driver{Accel: tc.accel, QEMUBinary: "qemu-system-test"}
		args := d.buildVMCommand(&buildVMConfig{Arch: tc.arch, CPUs: 1, MemoryMB: 512,
			Kernel: "/k", Initrd: "/i"}, "/w", os.NewFile(101, "build link")).Args
		if argOf(args, "-machine") != tc.machine || argOf(args, "-cpu") != tc.cpu ||
			argOf(args, "-append") != tc.console {
			t.Errorf("%s under %s: the build VM's command line is %q", tc.arch, tc.accel, args)
		}
	}
}

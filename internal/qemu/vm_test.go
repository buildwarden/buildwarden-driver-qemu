package qemu

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
		{"relay", d.relayVMCommand(relayBoot{kernel: "/assets/relay-vm-vmlinuz",
			initrd: filepath.Join(workDir, "relay-initrd"), workDir: workDir,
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
	efi := efiCodePath("aarch64")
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
			cfg.Arch, cfg.CPUs, cfg.MemoryMB = "aarch64", 1, 512
			cmd := d.buildVMCommand(&cfg, workDir, os.NewFile(101, "build link"))
			want := append(append(append([]string{}, common...), tc.want...), tail...)
			if got := devices(cmd.Args[1:]); !slices.Equal(got, want) {
				t.Errorf("devices\n%s\nwant\n%s", strings.Join(got, "\n"),
					strings.Join(want, "\n"))
			}
		})
	}
}

// The relay VM's devices are its NIC on the relay's end of the link, its
// user-network NIC, whose only host port is the claim port on loopback, and
// virtio-rng.
func TestRelayVMDeviceSet(t *testing.T) {
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	cmd := d.relayVMCommand(relayBoot{kernel: "/a/k", initrd: "/w/i", workDir: "/w",
		token: "t", relayEnd: os.NewFile(100, "relay link")}, 40000)
	want := []string{"-nodefaults", "-display none", "-chardev stdio,id=ser0",
		"-serial chardev:ser0", "-kernel /a/k", "-initrd /w/i",
		"-device virtio-net-pci,netdev=buildnet",
		"-netdev stream,id=buildnet,server=off,addr.type=fd,addr.str=3",
		"-device virtio-net-pci,netdev=usernet",
		"-netdev user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:40000-:8301",
		"-device virtio-rng-pci"}
	if got := devices(cmd.Args[1:]); !slices.Equal(got, want) {
		t.Errorf("devices\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

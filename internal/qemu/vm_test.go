package qemu

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// maxSocketPath is the longest unix socket path every host the driver runs
// on takes: macOS's sun_path holds 104 bytes with its terminating NUL,
// Linux's 108.
const maxSocketPath = 103

// Both QEMUs run in the work directory and reach their stream socket by a
// path short enough for a unix socket however long the temporary root is,
// and each command line names the work directory from its start, which reap
// finds the build's QEMUs by: the relay, a direct-boot build VM, whose
// kernel and initramfs are outside the work directory, and a disk build VM.
func TestQEMUsShareTheSocketInTheWorkDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), strings.Repeat("r", 120))
	workDir := filepath.Join(root, workDirPrefix(reapID)+"1234")
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}

	direct, err := d.buildVMCommand(&buildVMConfig{Arch: "aarch64", CPUs: 1,
		MemoryMB: 512, Kernel: "/assets/build-vm-vmlinuz",
		Initrd: "/assets/build-vm-initramfs.cpio.gz"}, workDir)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := d.buildVMCommand(&buildVMConfig{Arch: "aarch64", CPUs: 1,
		MemoryMB: 512, DiskImage: filepath.Join(workDir, "build-overlay.qcow2")},
		workDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		cmd  *exec.Cmd
	}{
		{"relay", d.relayVMCommand("/assets/relay-vm-vmlinuz",
			filepath.Join(workDir, "relay-initrd"), workDir, 40000, "token")},
		{"direct-boot build", direct},
		{"disk build", disk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cmd.Dir != workDir {
				t.Errorf("runs in %q, want the work directory %q", tc.cmd.Dir, workDir)
			}
			socket := streamSocket(t, tc.cmd.Args)
			if len(socket) > maxSocketPath {
				t.Errorf("socket path %q is %d bytes, longer than a unix socket takes",
					socket, len(socket))
			}
			if got, want := filepath.Join(tc.cmd.Dir, socket),
				filepath.Join(workDir, "vlan.sock"); got != want {
				t.Errorf("socket at %q, want %q", got, want)
			}
			if !namesWorkDir(tc.cmd.Args[1:], root, reapID) {
				t.Errorf("command line %q does not name the work directory", tc.cmd.Args)
			}
		})
	}
}

// streamSocket is the path of the one stream netdev's unix socket in args.
func streamSocket(t *testing.T, args []string) string {
	t.Helper()
	var paths []string
	for i, a := range args {
		if a != "-netdev" || i+1 == len(args) || !strings.HasPrefix(args[i+1], "stream,") {
			continue
		}
		for _, opt := range strings.Split(args[i+1], ",") {
			if p, ok := strings.CutPrefix(opt, "addr.path="); ok {
				paths = append(paths, p)
			}
		}
	}
	if len(paths) != 1 {
		t.Fatalf("stream socket paths %q in %q, want one", paths, args)
	}
	return paths[0]
}

// The debug knobs' relative paths are the driver's working directory's, as
// they were when QEMU ran there, not the work directory's QEMU runs in: a
// unix: VNC display, with its options kept, and the monitor's socket. Any
// other VNC display reaches QEMU as given.
func TestDebugKnobPathsStayTheDrivers(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), workDirPrefix(reapID)+"1234")
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	cfg := &buildVMConfig{Arch: "aarch64", CPUs: 1, MemoryMB: 512,
		Kernel: "/assets/build-vm-vmlinuz", Initrd: "/assets/build-vm-initramfs.cpio.gz"}

	for _, tc := range []struct {
		vnc, wantVNC string
	}{
		{"unix:vnc.sock", "unix:" + filepath.Join(cwd, "vnc.sock")},
		{"unix:debug/vnc.sock,lossy=on", "unix:" + filepath.Join(cwd, "debug", "vnc.sock") + ",lossy=on"},
		{"127.0.0.1:1", "127.0.0.1:1"},
	} {
		t.Run(tc.vnc, func(t *testing.T) {
			t.Setenv("WARDEN_QEMU_BUILD_VNC", tc.vnc)
			t.Setenv("WARDEN_QEMU_BUILD_MONITOR", "monitor.sock")
			cmd, err := d.buildVMCommand(cfg, workDir)
			if err != nil {
				t.Fatal(err)
			}
			if got := argAfter(t, cmd.Args, "-vnc"); got != tc.wantVNC {
				t.Errorf("-vnc %q, want %q", got, tc.wantVNC)
			}
			wantMon := "unix:" + filepath.Join(cwd, "monitor.sock") + ",server,nowait"
			if got := argAfter(t, cmd.Args, "-monitor"); got != wantMon {
				t.Errorf("-monitor %q, want %q", got, wantMon)
			}
		})
	}
}

// argAfter is the value of the one flag in args.
func argAfter(t *testing.T, args []string, flag string) string {
	t.Helper()
	var values []string
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			values = append(values, args[i+1])
		}
	}
	if len(values) != 1 {
		t.Fatalf("%s values %q in %q, want one", flag, values, args)
	}
	return values[0]
}

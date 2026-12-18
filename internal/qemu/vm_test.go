package qemu

import (
	"net"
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

// The debug knobs' relative socket paths are the driver's working
// directory's, as they were when QEMU ran there, not the work directory's QEMU
// runs in: a unix: VNC display, with its options kept, and the monitor's
// socket. QEMU is given a short path through a link in the work directory, so
// a working directory too long for a unix socket path, with a comma in it,
// still takes the socket, and removing the work directory removes the link
// only. An absolute path, and any other VNC display, reach QEMU as given.
func TestDebugKnobPathsStayTheDrivers(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), strings.Repeat("d", 100)+",x")
	if err := os.MkdirAll(filepath.Join(cwd, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(cwd, "vnc.sock")) <= maxSocketPath {
		t.Fatalf("working directory %q is short enough for an absolute socket path", cwd)
	}
	t.Chdir(cwd)
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	cfg := &buildVMConfig{Arch: "aarch64", CPUs: 1, MemoryMB: 512,
		Kernel: "/assets/build-vm-vmlinuz", Initrd: "/assets/build-vm-initramfs.cpio.gz"}

	for _, tc := range []struct {
		vnc, wantVNC string
		bound        string // where the VNC socket lands, relative to cwd
	}{
		{"unix:vnc.sock", "unix:vnc/vnc.sock", "vnc.sock"},
		{"unix:debug/vnc.sock,lossy=on", "unix:vnc/vnc.sock,lossy=on", "debug/vnc.sock"},
		{"unix:a,,b.sock,lossy=on", "unix:vnc/a,,b.sock,lossy=on", "a,b.sock"},
		{"unix:/run/vnc.sock,lossy=on", "unix:/run/vnc.sock,lossy=on", ""},
		{"127.0.0.1:1", "127.0.0.1:1", ""},
	} {
		t.Run(tc.vnc, func(t *testing.T) {
			workDir := filepath.Join(t.TempDir(), workDirPrefix(reapID)+"1234")
			if err := os.Mkdir(workDir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WARDEN_QEMU_BUILD_VNC", tc.vnc)
			t.Setenv("WARDEN_QEMU_BUILD_MONITOR", "monitor.sock")
			cmd, err := d.buildVMCommand(cfg, workDir)
			if err != nil {
				t.Fatal(err)
			}
			vnc := argAfter(t, cmd.Args, "-vnc")
			if vnc != tc.wantVNC {
				t.Errorf("-vnc %q, want %q", vnc, tc.wantVNC)
			}
			mon := argAfter(t, cmd.Args, "-monitor")
			if want := "unix:monitor/monitor.sock,server,nowait"; mon != want {
				t.Errorf("-monitor %q, want %q", mon, want)
			}

			sockets := map[string]string{"monitor.sock": mon}
			if tc.bound != "" {
				sockets[tc.bound] = vnc
			}
			for bound, arg := range sockets {
				l := bindFrom(t, cmd.Dir, arg)
				if fi, err := os.Stat(filepath.Join(cwd, bound)); err != nil ||
					fi.Mode()&os.ModeSocket == 0 {
					t.Errorf("%q bound from the work directory is not a socket at %q in "+
						"the working directory: %v", arg, bound, err)
				}
				_ = l.Close()
			}
			if err := os.RemoveAll(workDir); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(cwd, "debug")); err != nil {
				t.Errorf("removing the work directory reached the working directory: %v", err)
			}
		})
	}
}

// bindFrom binds the unix socket a QEMU display argument names, from dir, as
// QEMU running there does.
func bindFrom(t *testing.T, dir, arg string) net.Listener {
	t.Helper()
	path, _ := splitQEMUOpt(strings.TrimPrefix(arg, "unix:"))
	if len(path) > maxSocketPath {
		t.Errorf("socket path %q is %d bytes, longer than a unix socket takes",
			path, len(path))
	}
	t.Chdir(dir)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("binding %q in %q: %v", path, dir, err)
	}
	return l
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

package qemu

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu/guestfiles"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/ledger"
)

// haveGuestFiles gives the driver small stand-ins for its guest files, with a
// current stamp: a test build embeds none.
func haveGuestFiles(t *testing.T) *guestfiles.Files {
	t.Helper()
	files := &guestfiles.Files{LinuxWardenIO: []byte("linux io"),
		WindowsWardenIO: []byte("windows io"), Kernel: []byte("kernel"),
		Initramfs: []byte("initramfs"), Stamp: []byte("WARDEN_LINK_CHANNEL=1\n")}
	old := guestFiles
	guestFiles = func() (*guestfiles.Files, error) { return files, nil }
	t.Cleanup(func() { guestFiles = old })
	return files
}

// junkBesideTheDriver puts files of the names the driver once looked for
// beside itself there, beside the running test binary.
func junkBesideTheDriver(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"build-vm-vmlinuz", "build-vm-initramfs.cpio.gz",
		"build-vm-initramfs.cpio.gz.link-channel", "warden-io-linux-" + runtime.GOARCH,
		"warden-io-windows-" + runtime.GOARCH + ".exe"} {
		p := filepath.Join(filepath.Dir(exe), name)
		writeFile(t, p, "junk")
		t.Cleanup(func() { _ = os.Remove(p) })
	}
}

// A driver built without its guest files, as this test binary is, refuses
// every build, also one that would need a single one of them, and doctor,
// whatever lies beside it: before any work directory is made or QEMU looked
// for. What uses none of them works.
func TestNoGuestFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the driver refuses a Windows host first")
	}
	hermeticCache(t)
	junkBesideTheDriver(t)
	t.Setenv("PATH", t.TempDir()) // QEMU's absence must not be what refuses
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	writeQCOW2(t, disk, qimg{})
	refused := func(name string, err error) {
		t.Helper()
		if msg(err) != "this warden-driver-qemu was built without its guest files" ||
			fix(err) != "build it with 'make build' in buildwarden-driver-qemu, which "+
				"embeds them" {
			t.Errorf("%s: %q (%s)", name, msg(err), fix(err))
		}
	}
	for name, start := range map[string]*driver.Start{
		"direct boot": {GuestOS: "linux"},
		"linux disk":  {GuestOS: "linux", Image: disk},
		"windows":     {GuestOS: "windows"},
	} {
		start.BuildID, start.TempDir = "b1", filepath.Join(t.TempDir(), "tmp")
		start.StateFile = filepath.Join(t.TempDir(), "state")
		refused(name+", the probe", preflightCommand(context.Background(), start))
		_, err := runCommand(context.Background(), start, nil)
		refused(name, err)
		for _, p := range []string{start.TempDir, start.StateFile} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: run made %s (%v) before it refused", name, p, err)
			}
		}
	}
	var out bytes.Buffer
	streams := drivercmd.Streams{Stdout: &out}
	_, err := doctorCommand(context.Background(), &drivercmd.DoctorRequest{Streams: streams})
	refused("doctor", err)
	if !strings.Contains(out.String(), "\nqemu direct-boot initramfs: not found\n") {
		t.Errorf("doctor printed %q", out.String())
	}

	if d := Command().Describe; d.Name != "qemu" || len(d.Guests) == 0 {
		t.Errorf("describe = %+v", d)
	}
	if _, err := list(context.Background(),
		&drivercmd.ListRequest{Streams: streams}); err != nil {
		t.Errorf("image-list: %v", err)
	}
	if _, _, err := verify(context.Background(),
		&drivercmd.VerifyRequest{Streams: streams}); err != nil {
		t.Errorf("image-verify: %v", err)
	}
	if _, err := prepareCommand(context.Background(),
		&drivercmd.PrepareRequest{OS: "windows", Streams: streams}); !strings.Contains(
		msg(err), "needs the Windows install ISO") {
		t.Errorf("image-prepare did not reach its own check: %v", err)
	}
}

// Direct boot writes the embedded kernel and initramfs, and not the files
// beside the driver, into the work directory for the user alone, boots those,
// and describes them without an entry in the layer cache.
func TestDirectBootFromTheDriver(t *testing.T) {
	hermeticCache(t)
	junkBesideTheDriver(t)
	files := haveGuestFiles(t)
	workDir := t.TempDir()
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	cfg, err := d.resolveBuildVMConfig(&driver.BuildRequest{GuestOS: "linux"}, workDir)
	if err != nil {
		t.Fatal(err)
	}
	kernel, initrd := filepath.Join(workDir, "build-vm-vmlinuz"),
		filepath.Join(workDir, "build-vm-initramfs.cpio.gz")
	for p, want := range map[string][]byte{kernel: files.Kernel, initrd: files.Initramfs} {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s = %q, %v; want %q", p, got, err, want)
		}
		if fi, err := os.Stat(p); err == nil && runtime.GOOS != "windows" &&
			fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", p, fi.Mode())
		}
	}
	args := d.buildVMCommand(cfg, workDir, os.NewFile(101, "build link")).Args
	for flag, want := range map[string]string{"-kernel": kernel, "-initrd": initrd} {
		if i := slices.Index(args, flag); i < 0 || args[i+1] != want {
			t.Errorf("QEMU's %s is not %s: %q", flag, want, args)
		}
	}
	env, err := buildEnvironment(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := ledger.DecodeVMDiskChain(env.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(desc.Layers) != 2 || desc.Layers[0].Path != kernel || desc.Layers[1].Path != initrd {
		t.Errorf("layers = %+v", desc.Layers)
	}
	if _, err := os.Stat(LayerCache().Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the layer cache was written: %v", err)
	}
}

// An embedded initramfs whose stamp is not this kit's channel is refused, by
// the build and in doctor's line, and nothing is written.
func TestStaleInitramfsRefused(t *testing.T) {
	haveGuestFiles(t).Stamp = []byte("WARDEN_LINK_CHANNEL=0\n")
	workDir := t.TempDir()
	_, err := New().resolveBuildVMConfig(&driver.BuildRequest{GuestOS: "linux"}, workDir)
	if !strings.Contains(msg(err), "qemu direct-boot initramfs predates the configurable "+
		"build link and must be rebuilt once (the embedded stamp holds link channel 0;") ||
		fix(err) != "make build in buildwarden-driver-qemu" {
		t.Errorf("%q (%s)", msg(err), fix(err))
	}
	if left, _ := os.ReadDir(workDir); len(left) != 0 {
		t.Errorf("the refusal left %v", left)
	}
	if got := LauncherStamps()[0].Report(); !strings.HasSuffix(got,
		"link-channel stamp stale; rebuild it once: make build in buildwarden-driver-qemu") {
		t.Errorf("doctor's line: %q", got)
	}
}

// Each guest's seed holds the warden-io the driver embeds for its system, and
// not the file beside the driver.
func TestSeedsHoldTheEmbeddedWardenIO(t *testing.T) {
	hermeticCache(t)
	junkBesideTheDriver(t)
	haveFirmware(t)
	files := haveGuestFiles(t)
	overlay := createOverlay
	createOverlay = func(_, path string) error { return os.WriteFile(path, nil, 0o644) }
	t.Cleanup(func() { createOverlay = overlay })
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	writeQCOW2(t, disk, qimg{})
	writeFile(t, windowsVarsPath(goArchOf(hostQEMUArch())), "vars")
	t.Setenv("PATH", t.TempDir()) // the kit's own ISO writer, and no FAT tool
	for guest, tc := range map[string]struct {
		seeded string
		want   []byte
	}{
		"linux":   {"cidata/warden-io", files.LinuxWardenIO},
		"windows": {"wardenseed/warden-io.exe", files.WindowsWardenIO},
	} {
		workDir := t.TempDir()
		cfg, err := New().resolveBuildVMConfig(&driver.BuildRequest{GuestOS: guest,
			Image: disk}, workDir)
		// Without a FAT tool the Windows seed's volume cannot be made; its
		// directory, which goes into it whole, is what this test reads.
		if err != nil && (guest != "windows" || !strings.Contains(msg(err), "no FAT tool")) {
			t.Fatalf("%s: %v", guest, err)
		}
		got, err := os.ReadFile(filepath.Join(workDir, filepath.FromSlash(tc.seeded)))
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Errorf("%s: the seed's warden-io = %q, %v; want %q", guest, got, err, tc.want)
		}
		if guest == "linux" {
			iso, err := os.ReadFile(cfg.SeedISO)
			if err != nil || !bytes.Contains(iso, tc.want) {
				t.Errorf("the seed's volume lacks warden-io (%v)", err)
			}
		}
	}
}

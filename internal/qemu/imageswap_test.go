package qemu

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// preparedImage puts a file in the test's cache as the prepared ubuntu:24.04, and
// returns its path.
func preparedImage(t *testing.T) string {
	t.Helper()
	hermeticCache(t)
	path := filepath.Join(driver.CacheDir(), "images", "ubuntu_24_04.qcow2")
	writeQCOW2(t, path, qimg{})
	return path
}

// swap replaces the file at path as an update does, by a rename.
func swap(t *testing.T, path string) {
	t.Helper()
	next := path + ".partial"
	writeQCOW2(t, next, qimg{})
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

const swapped = "the image ubuntu:24.04 was replaced while this build was starting"

// swapHost is a driver.Host whose stop comes only when the driver gives up.
type swapHost struct{ driver.Host }

func (h swapHost) Started() error { return nil }

func (h swapHost) Wait(ctx context.Context) string {
	select {
	case <-ctx.Done():
	case <-time.After(time.Minute):
	}
	return driver.StopInterrupted
}

// An image that is replaced after the build identified it, which is before it is
// recorded, stops the build: before its VM boots, or once the VM's QEMU has
// opened the file that is there now.
func TestReplacedImageStopsTheBuild(t *testing.T) {
	run := func(t *testing.T, beforeBoot, afterBoot func(path string)) (error, []string) {
		path := preparedImage(t)
		boots, err := identify(path)
		if err != nil {
			t.Fatal(err)
		}
		var log []string
		d := &Driver{
			relayStep: func() (stopper, error) {
				beforeBoot(path)
				return fakeVM{"relay", &log}, nil
			},
			buildStep: func() (stopper, error) {
				log = append(log, "build booted")
				afterBoot(path)
				return fakeVM{"build", &log}, nil
			},
		}
		err = d.runVMs(context.Background(), swapHost{}, &driver.BuildRequest{},
			relayBoot{}, &buildVMConfig{Boots: boots})
		return err, log
	}
	nothing := func(string) {}
	replace := func(path string) { swap(t, path) }

	err, log := run(t, replace, nothing)
	if msg(err) != swapped || fix(err) != "run the build again" {
		t.Errorf("replaced before the boot: %q (%s)", msg(err), fix(err))
	}
	if got := strings.Join(log, ","); got != "stop relay" {
		t.Errorf("replaced before the boot: %s", got)
	}
	err, log = run(t, nothing, replace)
	if msg(err) != swapped || fix(err) != "run the build again" {
		t.Errorf("replaced at the boot: %q (%s)", msg(err), fix(err))
	}
	if got := strings.Join(log, ","); got != "build booted,stop build,stop relay" {
		t.Errorf("replaced at the boot: %s", got)
	}
}

// A build whose image stays is not stopped for it, and neither is one whose
// image is replaced once its QEMU has it open.
func TestImageReplacedLater(t *testing.T) {
	path := preparedImage(t)
	boots, err := identify(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := replaced(boots); err != nil {
		t.Errorf("an image that stayed: %v", err)
	}
	vm := &openedVM{looked: make(chan struct{})}
	host := stopHost{stop: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- waitForStop(context.Background(), host, vm, boots) }()
	<-vm.looked
	time.Sleep(50 * time.Millisecond) // the one look, at a file that stayed
	swap(t, path)
	close(host.stop)
	if err := <-done; err != nil {
		t.Errorf("replaced once it was open: %v", err)
	}
}

type openedVM struct{ looked chan struct{} }

func (*openedVM) stop()                    {}
func (v *openedVM) opened(context.Context) { close(v.looked) }

type stopHost struct {
	driver.Host
	stop chan struct{}
}

func (h stopHost) Wait(ctx context.Context) string {
	select {
	case <-h.stop:
		return driver.StopCompleted
	case <-ctx.Done():
		return driver.StopInterrupted
	}
}

// A QEMU's disks are taken for open only after its first output, and at once
// when it has ended.
func TestOpenedWaitsForOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the driver starts no QEMU on Windows")
	}
	start := func(script string) *vmProcess {
		t.Helper()
		d := &Driver{Accel: "tcg", QEMUBinary: fakeQEMU(t, script)}
		p, err := d.startBuildVM(&buildVMConfig{}, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.stop)
		return p
	}
	gate := filepath.Join(t.TempDir(), "gate")
	p := start("while [ ! -e " + gate + " ]; do sleep 0.05; done\necho BdsDxe\nexec sleep 60\n")
	opened := make(chan struct{})
	go func() { p.opened(context.Background()); close(opened) }()
	select {
	case <-opened:
		t.Error("taken for open before any output")
	case <-time.After(300 * time.Millisecond):
	}
	writeFile(t, gate, "")
	select {
	case <-opened:
	case <-time.After(bootSilent - time.Second):
		t.Error("not taken for open after its output")
	}

	ended := start("exit 1\n")
	at := time.Now()
	ended.opened(context.Background())
	if took := time.Since(at); took > bootSilent/2 {
		t.Errorf("a QEMU that ended was waited for %s", took)
	}
}

// The probe of a build whose image is still to be prepared makes every check of
// a build that boots an image: with one of them failing it is refused, before
// any download.
func TestProbeWithImageToCome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the driver refuses a Windows host")
	}
	probe := func(edit func(*driver.Start)) error {
		s := &driver.Start{GuestOS: "linux", Probe: true, ImagePending: true,
			VM: &driver.StartVM{DNS: []string{"9.9.9.9"}}}
		if edit != nil {
			edit(s)
		}
		return preflightCommand(context.Background(), s)
	}
	setUp := func(t *testing.T) (bin string) {
		haveGuestFiles(t)
		haveFirmware(t)
		bin = t.TempDir()
		for _, name := range []string{"qemu-img", "qemu-system-" + hostQEMUArch()} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"),
				0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin)
		old := kvmDevice
		kvmDevice = filepath.Join(bin, "no-kvm")
		t.Cleanup(func() { kvmDevice = old })
		return bin
	}
	t.Run("a host that can", func(t *testing.T) {
		setUp(t)
		if err := probe(nil); err != nil {
			t.Errorf("refused: %v", err)
		}
	})
	t.Run("no firmware", func(t *testing.T) {
		setUp(t)
		useFirmwarePaths(t, hostQEMUArch(), filepath.Join(t.TempDir(), "none.fd"))
		if err := probe(nil); !strings.HasPrefix(msg(err), "no UEFI firmware for ") {
			t.Errorf("an image to come: %v", err)
		}
		image := filepath.Join(t.TempDir(), "disk.qcow2")
		writeQCOW2(t, image, qimg{})
		if err := probe(func(s *driver.Start) {
			s.Image, s.ImagePending = image, false
		}); !strings.HasPrefix(msg(err), "no UEFI firmware for ") {
			t.Errorf("an image: %v", err)
		}
		// A direct boot has no firmware.
		if err := probe(func(s *driver.Start) { s.ImagePending = false }); err != nil {
			t.Errorf("no image: %v", err)
		}
	})
	t.Run("no qemu-img", func(t *testing.T) {
		bin := setUp(t)
		if err := os.Remove(filepath.Join(bin, "qemu-img")); err != nil {
			t.Fatal(err)
		}
		if err := probe(nil); !strings.Contains(msg(err), "requires qemu-img") {
			t.Errorf("%v", err)
		}
	})
	t.Run("a debug knob", func(t *testing.T) {
		setUp(t)
		t.Setenv("WARDEN_QEMU_BUILD_VNC", "127.0.0.1:1")
		if err := probe(nil); !strings.Contains(msg(err), "WARDEN_QEMU_BUILD_VNC is set") {
			t.Errorf("%v", err)
		}
	})
}

// A prepared image is found by its name with nothing to download it with, in
// the probe and in the preparing, for a build and for warden image prepare.
func TestPreparedByName(t *testing.T) {
	path := preparedImage(t)
	t.Setenv("PATH", t.TempDir())
	for _, forBuild := range []bool{true, false} {
		req := &drivercmd.PrepareRequest{OS: "linux", Source: "ubuntu:24.04",
			ForBuild: forBuild}
		if got, err := prepareCommand(context.Background(), req); got != path || err != nil {
			t.Errorf("prepared %q, %v; want %q", got, err, path)
		}
		if got, err := prepareProbe(context.Background(), req); got != path || err != nil {
			t.Errorf("probed %q, %v; want %q", got, err, path)
		}
	}
	if _, err := prepareProbe(context.Background(), &drivercmd.PrepareRequest{OS: "linux",
		Source: "alpine:3.21", ForBuild: true}); !strings.Contains(msg(err), "needs curl") {
		t.Errorf("a missing one with no curl: %v", err)
	}
}

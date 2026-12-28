package qemu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// describe states the platform this build is for, its two guests with the
// host's architecture, Linux first, and the two programs it needs; and reports
// the driver repository's bug address and the commands the driver implements:
// no setup or clean.
func TestDescribe(t *testing.T) {
	desc, err := Command().Description()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Name, Version, Vendor string
		Host                  string
		Guests                []string
		External              map[string]any
		BugURL                string `json:"bug_url"`
		Capabilities          map[string]any
		Commands              []string
		Ext                   []any
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "qemu" || got.Version != "dev" || got.Vendor != "buildwarden" ||
		got.BugURL != "https://github.com/buildwarden/buildwarden-driver-qemu/issues/new" {
		t.Errorf("describe is %s", data)
	}
	// QEMU's own name of the architecture, written out here, so that a wrong
	// mapping in the driver is caught.
	emulator := map[string]string{"amd64": "qemu-system-x86_64",
		"arm64": "qemu-system-aarch64"}[runtime.GOARCH]
	wantGuests := []string{"vm:linux/" + runtime.GOARCH, "vm:windows/" + runtime.GOARCH}
	wantExternal := map[string]any{"executables": []any{emulator, "qemu-img"},
		"instructions": "https://github.com/buildwarden/buildwarden-driver-qemu/" +
			"blob/main/docs/installation.md"}
	if got.Host != runtime.GOOS+"/"+runtime.GOARCH ||
		!reflect.DeepEqual(got.Guests, wantGuests) ||
		!reflect.DeepEqual(got.External, wantExternal) {
		t.Errorf("describe states host %s, guests %v, external %v; want guests %v, "+
			"external %v", got.Host, got.Guests, got.External, wantGuests, wantExternal)
	}
	wantCaps := map[string]any{"shell": false, "keep": "stopped",
		"exited": false, "image_os": []any{"linux", "windows"},
		"default_image_os": "linux", "relay_shapes": []any{"linux-vm/v1"},
		// The names a build may give, and no default.
		"images": []any{
			map[string]any{"name": "alpine:3.21", "os": "linux"},
			map[string]any{"name": "debian:bookworm", "os": "linux"},
			map[string]any{"name": "ubuntu:22.04", "os": "linux"},
			map[string]any{"name": "ubuntu:24.04", "os": "linux"}}}
	if !reflect.DeepEqual(got.Capabilities, wantCaps) {
		t.Errorf("capabilities %v, want %v", got.Capabilities, wantCaps)
	}
	wantCmds := []string{"run", "reap", "doctor", "image-prepare", "image-list",
		"image-verify"}
	if !reflect.DeepEqual(got.Commands, wantCmds) || len(got.Ext) != 0 {
		t.Errorf("commands %v and ext %v, want %v and none", got.Commands, got.Ext,
			wantCmds)
	}
}

// A start's fields, its vm object and the two ages of the driver's settings
// give the build request the linked row gave.
func TestRequestOf(t *testing.T) {
	config := filepath.Join(t.TempDir(), "warden.toml")
	if err := os.WriteFile(config, []byte("[driver.qemu]\nimage_refresh_after = \"3d\"\n"+
		"image_min_grace = \"12h\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := drivercmd.Resolve("qemu", Settings, drivercmd.CmdRun, nil, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := &driver.Start{Image: "/i/base.qcow2", BaseImage: "alpine:3.21",
		GuestOS: "windows", BuildScript: "/s/build.sh", TempDir: "/t", Keep: true,
		VM: &driver.StartVM{CPUs: 6, MemoryMB: 8192, BuildLink: "100.126.255.252/30",
			BuildLinkSource: "--build-link", DNS: []string{"9.9.9.9"}},
		Settings: set}
	req, err := requestOf(start)
	if err != nil {
		t.Fatal(err)
	}
	link, _ := buildlink.Parse("100.126.255.252/30")
	// base_image is a container guest's: the driver takes no image from it.
	want := &driver.BuildRequest{Image: "/i/base.qcow2",
		GuestOS: "windows", BuildScript: "/s/build.sh", TempDir: "/t", KeepVMs: true,
		CPUs: 6, MemoryMB: 8192, BuildLink: link,
		DNS:               []netip.Addr{netip.MustParseAddr("9.9.9.9")},
		ImageRefreshAfter: 72 * time.Hour, ImageMinGrace: 12 * time.Hour}
	if !reflect.DeepEqual(req, want) {
		t.Errorf("request %+v, want %+v", req, want)
	}

	if _, err := requestOf(&driver.Start{VM: &driver.StartVM{DNS: []string{"x"}}}); err == nil {
		t.Error("a resolver that is not an address is accepted")
	}
}

// image-list prints a line per image in the cache, windows for a name that
// starts windows-, and counts them.
func TestImageList(t *testing.T) {
	hermeticCache(t)
	images := filepath.Join(driver.CacheDir(), "images")
	for _, name := range []string{"windows-arm64.qcow2", "alpine.qcow2", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(images, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	n, err := list(context.Background(),
		&drivercmd.ListRequest{Streams: drivercmd.Streams{Stdout: &out}})
	if err != nil {
		t.Fatal(err)
	}
	want := "qemu    linux    " + filepath.Join(images, "alpine.qcow2") + "\n" +
		"qemu    windows  " + filepath.Join(images, "windows-arm64.qcow2") + "\n"
	if n != 2 || out.String() != want {
		t.Errorf("listed %d:\n%s\nwant 2:\n%s", n, out.String(), want)
	}
}

// image-prepare prepares linux and windows images only.
func TestImagePrepareRefusesAnotherOS(t *testing.T) {
	_, err := prepareCommand(context.Background(), &drivercmd.PrepareRequest{OS: "macos"})
	var fe *driver.FixableError
	if !asFixable(err, &fe) || !strings.Contains(fe.Msg, "prepares no macos image") {
		t.Errorf("error %v, want the driver's refusal of macos", err)
	}
}

// doctor with no QEMU on PATH reports the build link, then fails with the
// error the linked driver gave.
func TestDoctorWithoutQEMU(t *testing.T) {
	haveGuestFiles(t)
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	_, err := doctorCommand(context.Background(),
		&drivercmd.DoctorRequest{Streams: drivercmd.Streams{Stdout: &out}})
	if err == nil || !strings.Contains(err.Error(),
		"qemu driver requires qemu-system-"+hostQEMUArch()+" but it was not found in PATH") {
		t.Errorf("doctor returned %v", err)
	}
	if !strings.HasPrefix(out.String(), "build link 100.127.255.252/30 (default)\n") {
		t.Errorf("doctor printed %q, want the build link first", out.String())
	}
}

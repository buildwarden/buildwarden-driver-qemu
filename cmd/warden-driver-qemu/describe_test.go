package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// versionFlag is what make build gives the linker with VERSION.
const versionFlag = "github.com/buildwarden/buildwarden-driver-qemu/internal/qemu.Version="

// The driver as built for this host states, in describe, what its source says
// it states for this host's platform, as a dev build and as a release's. A
// release's entry for the Mac is made on Linux from the source alone, so this
// test on a Mac is what holds that entry to the file.
func TestDescribeIsTheSourcesStatement(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(makefile), versionFlag+"$(VERSION)") {
		t.Errorf("make build does not set the version by %s", versionFlag)
	}
	before := qemu.Version
	t.Cleanup(func() { qemu.Version = before })
	for version, ref := range map[string]string{"dev": "main", "1.0.0-dev.1": "v1.0.0-dev.1"} {
		program := filepath.Join(t.TempDir(), "warden-driver-qemu")
		if runtime.GOOS == "windows" {
			program += ".exe"
		}
		args := []string{"build", "-o", program}
		if version != "dev" {
			args = append(args, "-ldflags", "-X "+versionFlag+version)
		}
		if out, err := exec.Command("go", append(args, ".")...).CombinedOutput(); err != nil {
			t.Fatalf("go build: %v %s", err, out)
		}
		out, err := exec.Command(program, "describe").Output()
		if err != nil {
			t.Fatal(err)
		}
		var described drivercmd.Statement
		if err := json.Unmarshal(out, &described); err != nil {
			t.Fatal(err)
		}
		qemu.Version = version
		stated, err := qemu.Statement(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(&described, stated) {
			t.Errorf("%s: describe states %+v, its source %+v", version, described, stated)
		}
		page := "https://github.com/buildwarden/buildwarden-driver-qemu/blob/" + ref +
			"/docs/installation.md"
		if described.Version != version || described.External.Instructions != page {
			t.Errorf("version %s with %s, want %s with %s", described.Version,
				described.External.Instructions, version, page)
		}
	}
}

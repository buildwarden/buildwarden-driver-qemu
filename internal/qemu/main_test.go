package qemu

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// envTestSleep makes the test binary a process that only sleeps: the live
// reap tests start copies of it, under a QEMU's file name, with the command
// line they need.
const envTestSleep = "WARDEN_QEMU_TEST_SLEEP"

// kitModule is the module the kit, warden and warden-io come from.
const kitModule = "github.com/buildwarden/buildwarden"

// TestMain names the source tree for the whole package: a test binary is
// built outside any tree, and the tests that stage a guest seed cross-build
// warden-io from it (driver.GuestBinary). The tree is buildwarden's module at
// the kit pin, the version go.mod requires, as the go command has it; no
// test names it by itself.
func TestMain(m *testing.M) {
	if os.Getenv(envTestSleep) != "" {
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", kitModule).Output()
	dir := strings.TrimSpace(string(out))
	if err == nil && dir == "" {
		err = fmt.Errorf("the go command has no directory for %s", kitModule)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "finding the source tree: %v\n", err)
		os.Exit(1)
	}
	driver.SetModuleRootForTests(dir)
	os.Exit(m.Run())
}

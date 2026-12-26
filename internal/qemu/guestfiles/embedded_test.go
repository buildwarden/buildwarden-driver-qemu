//go:build guestfiles

package guestfiles

import (
	"bytes"
	"debug/buildinfo"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/buildlink"
)

const kitModule = "github.com/buildwarden/buildwarden"

// What make assets made is what the driver needs: all five files, both
// warden-io built from the kit pin for the guest's system and this driver's
// architecture, and an initramfs of this kit's link channel. CI runs it after
// make build; it is the only check of the Windows file, as no host validates
// Windows guests.
func TestEmbedded(t *testing.T) {
	files, err := Get()
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"kernel": files.Kernel,
		"initramfs": files.Initramfs} {
		if len(data) == 0 {
			t.Errorf("the %s is empty", name)
		}
	}
	if err := buildlink.CheckEmbeddedStamp(files.Stamp, buildlink.Channel); err != nil {
		t.Error(err)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Version}}", kitModule).Output()
	if err != nil {
		t.Fatalf("reading the kit pin: %v", err)
	}
	pin := strings.TrimSpace(string(out))
	for goos, data := range map[string][]byte{"linux": files.LinuxWardenIO,
		"windows": files.WindowsWardenIO} {
		info, err := buildinfo.Read(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s warden-io: %v", goos, err)
			continue
		}
		set := map[string]string{}
		for _, s := range info.Settings {
			set[s.Key] = s.Value
		}
		if info.Path != kitModule+"/cmd/warden-io" || info.Main.Version != pin ||
			set["GOOS"] != goos || set["GOARCH"] != runtime.GOARCH {
			t.Errorf("%s warden-io is %s %s for %s/%s, want the pin %s for %s/%s", goos,
				info.Path, info.Main.Version, set["GOOS"], set["GOARCH"], pin, goos,
				runtime.GOARCH)
		}
	}
}

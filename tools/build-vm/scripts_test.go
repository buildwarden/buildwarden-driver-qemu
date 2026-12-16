// Package buildvm holds the qemu direct-boot build VM's initramfs scripts;
// its tests check them as text: nothing runs them here. Their choice between
// lease and keys is exercised on native hosts.
package buildvm

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/buildlink"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The script writes the kit's link-channel stamp, which the driver checks
// the initramfs against, and names its key once.
func TestStampIsTheKits(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	want := fmt.Sprintf(`echo "%s=%d" >`, buildlink.StampKey, buildlink.Channel)
	if !strings.Contains(s, want) {
		t.Errorf("build-initramfs.sh lacks %q", want)
	}
	if n := strings.Count(s, buildlink.StampKey+"="); n != 1 {
		t.Errorf("build-initramfs.sh names %s %d times, want once", buildlink.StampKey, n)
	}
}

// The init takes the build link from its DHCP lease, else from the kernel
// command line, and never evaluates what it reads.
func TestInitTakesTheBuildLink(t *testing.T) {
	s := read(t, "init")
	for _, want := range []string{
		`udhcpc -i "$IF" -f -q -n `,
		"-s /etc/warden-lease.sh",
		"$(cat /proc/cmdline)",
		"warden.link_ip=*)",
		"warden.link_gw=*)",
		`echo "init: no DHCP answer; using warden.link_ip"`,
		`echo "init: link $LINK_IP/$LINK_LEN via $LINK_GW from $SOURCE"`,
		"SOURCE=dhcp",
		"SOURCE=cmdline",
		"disagrees with warden.link_ip=",
		`initialize --gateway="$LINK_GW"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("init lacks %q", want)
		}
	}
	for _, banned := range []string{"eval ", ". /proc/cmdline", "source ",
		"10.0.0.", "100.127.255."} {
		if strings.Contains(s, banned) {
			t.Errorf("init contains %q", banned)
		}
	}
}

// The lease script udhcpc runs records the lease in /tmp/warden-lease and
// configures nothing; udhcpc's applet and af_packet, which it needs, are
// shipped and loaded.
func TestLeaseScript(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	m := regexp.MustCompile(`(?s)<<'LEASE'\n(.*?)\nLEASE\n`).FindStringSubmatch(s)
	if m == nil {
		t.Fatal("no lease script heredoc")
	}
	lease := m[1]
	writes := regexp.MustCompile(`>\s*(\S+)`).FindAllStringSubmatch(lease, -1)
	if len(writes) != 1 || writes[0][1] != "/tmp/warden-lease" {
		t.Errorf("the lease script writes %v, want only /tmp/warden-lease", writes)
	}
	for _, banned := range []string{"ip addr", "ip route", "resolv.conf", "ifconfig"} {
		if strings.Contains(lease, banned) {
			t.Errorf("the lease script configures something: %q", banned)
		}
	}
	if !strings.Contains(read(t, "init"), "af_packet") ||
		!strings.Contains(s, "net/packet/af_packet.ko.gz") ||
		!regexp.MustCompile(`(?s)for cmd in .*udhcpc.*; do`).MatchString(s) {
		t.Error("the initramfs does not ship and load udhcpc's af_packet and applet")
	}
}

// The script fetches a pinned busybox-static and checks its hash with
// sha256sum, or with shasum where there is none (macOS).
func TestBusyboxPin(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	for _, name := range []string{"ALPINE_VERSION", "BUSYBOX_VERSION", "BUSYBOX_SHA256"} {
		if n := len(regexp.MustCompile(`(?m)^`+name+`="[^"]+"$`).
			FindAllString(s, -1)); n != 1 {
			t.Errorf("build-initramfs.sh sets %s %d times, want once", name, n)
		}
	}
	if !regexp.MustCompile(`(?m)^BUSYBOX_SHA256="[0-9a-f]{64}"$`).MatchString(s) {
		t.Error("BUSYBOX_SHA256 is not a sha256")
	}
	const check = `echo "$BUSYBOX_SHA256  $BUSYBOX_APK" | `
	for _, tool := range []string{"sha256sum -c -", "shasum -a 256 -c -"} {
		if !strings.Contains(s, check+tool) {
			t.Errorf("build-initramfs.sh does not check BUSYBOX_SHA256 with %s", tool)
		}
	}
	if strings.Contains(s, "$RELAY_CACHE/busybox") {
		t.Error("build-initramfs.sh reads busybox from the relay cache")
	}
}

// The relay's kernel package comes from RELAY_CACHE, by default where make
// assets builds the relay VM, and warden-io is built at the kit pin.
func TestKitPinInputs(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	for _, want := range []string{
		`RELAY_CACHE="${RELAY_CACHE:-$REPO_ROOT/.tmp/relay-vm/.cache}"`,
		"run make assets",
		"github.com/buildwarden/buildwarden/cmd/warden-io)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("build-initramfs.sh lacks %q", want)
		}
	}
}

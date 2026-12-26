// Package buildvm holds the qemu direct-boot build VM's initramfs scripts;
// its tests check them as text, and run them only as far as a refusal. Their
// choice between lease and keys is exercised on native hosts.
package buildvm

import (
	"fmt"
	"os"
	"os/exec"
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

// The script fetches a pinned busybox-static and a pinned linux-virt, each by
// one version and a hash per architecture, and checks each with sha256sum, or
// with shasum where there is none (macOS). A pin Alpine no longer has fails
// naming the two values to set.
func TestPins(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	for _, name := range []string{"ALPINE_VERSION", "BUSYBOX_VERSION", "LINUX_VERSION"} {
		if n := len(regexp.MustCompile(`(?m)^`+name+`="[^"]+"$`).
			FindAllString(s, -1)); n != 1 {
			t.Errorf("build-initramfs.sh sets %s %d times, want once", name, n)
		}
	}
	for arch, goarch := range map[string]string{"aarch64": "arm64", "x86_64": "amd64"} {
		m := regexp.MustCompile(`(?s)\n` + arch + `\)\n(.*?);;`).FindStringSubmatch(s)
		if m == nil {
			t.Errorf("build-initramfs.sh has no case for %s", arch)
			continue
		}
		for _, want := range []string{`GUEST_GOARCH="` + goarch + `"\n`,
			`BUSYBOX_SHA256="[0-9a-f]{64}"\n`, `LINUX_SHA256="[0-9a-f]{64}"\n`} {
			if !regexp.MustCompile(want).MatchString(m[1]) {
				t.Errorf("%s: the case lacks %s", arch, want)
			}
		}
	}
	for _, want := range []string{
		`main/${ARCH}"`,
		`CACHE_DIR="$SCRIPT_DIR/.cache/$ARCH"`, // the two packages' names are the same
		`fetch_apk busybox-static "$BUSYBOX_APK" "$BUSYBOX_SHA256" BUSYBOX`,
		`fetch_apk linux-virt "$LINUX_APK" "$LINUX_SHA256" LINUX`,
		`echo "$3  $2" | sha256sum -c -`,
		`echo "$3  $2" | shasum -a 256 -c -`,
		`$4_VERSION and $4_SHA256 in $0`,
		`GOARCH="$GUEST_GOARCH"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("build-initramfs.sh lacks %q", want)
		}
	}
}

// An architecture that has no pins is refused before anything is fetched.
func TestArchRefused(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this host")
	}
	for _, arch := range []string{"", "arm64"} {
		c := exec.Command(sh, "build-initramfs.sh")
		c.Env = append(os.Environ(), "ARCH="+arch)
		out, err := c.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "ARCH must be aarch64 or x86_64") {
			t.Errorf("ARCH=%q: %v, %s", arch, err, out)
		}
	}
}

// The kernel and its modules come from the one pinned package, and nothing
// from the Go relay VM's build, whose cache they came from; warden-io is
// built at the kit pin.
func TestInputs(t *testing.T) {
	s := read(t, "build-initramfs.sh")
	for _, want := range []string{
		`cp "$KERNEL_DIR/boot/vmlinuz-virt" "$OUTPUT_DIR/vmlinuz"`,
		`src="$KERNEL_DIR/lib/modules/$KVER/kernel/$mod"`,
		"github.com/buildwarden/buildwarden/cmd/warden-io)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("build-initramfs.sh lacks %q", want)
		}
	}
	for _, banned := range []string{"RELAY_CACHE", "relay-vm"} {
		if strings.Contains(s, banned) {
			t.Errorf("build-initramfs.sh names %s", banned)
		}
	}
}

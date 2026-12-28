// Package buildvm holds the qemu direct-boot build VM's initramfs scripts;
// its tests check them as text, and run them only as far as a refusal. Their
// choice between lease and keys is exercised on native hosts.
package buildvm

import (
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// recipe is one of the file sources: what built a package, its upstream files'
// lines and its licence texts.
type recipe struct {
	name, version, commit, license string
	files                          [][2]string // the SHA-512 and the URL
	texts                          []string
}

func recipes(t *testing.T) []recipe {
	t.Helper()
	var out []recipe
	for _, line := range strings.Split(read(t, "sources"), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0 || f[0] == "#" || strings.HasPrefix(line, "#"):
		case f[0] == "recipe" && len(f) == 5:
			out = append(out, recipe{name: f[1], version: f[2], commit: f[3], license: f[4]})
		case f[0] == "file" && len(f) == 3 && len(out) > 0:
			r := &out[len(out)-1]
			r.files = append(r.files, [2]string{f[1], f[2]})
		case f[0] == "license" && len(f) == 2 && len(out) > 0 && len(out[len(out)-1].files) > 0:
			r := &out[len(out)-1]
			r.texts = append(r.texts, f[1])
		default:
			t.Errorf("sources: a line of no form: %q", line)
		}
	}
	return out
}

// The source pinned is that of the two packages the script pins and of the
// three libraries in BusyBox, each with a whole commit, an upstream file with a
// SHA-512 and a licence text; and the offer every release makes names each
// version, recipe and file of it, and nothing else as source.
func TestSourcesAreOfThePinsAndOffered(t *testing.T) {
	script, offer := read(t, "build-initramfs.sh"), read(t, "source-offer.txt")
	pins := map[string]string{"linux-lts": "LINUX_VERSION", "busybox": "BUSYBOX_VERSION",
		"musl": "", "utmps": "", "skalibs": ""}
	links := 0
	for _, r := range recipes(t) {
		pin, ok := pins[r.name]
		if !ok {
			t.Errorf("sources has %s twice, or it is in no file of the driver", r.name)
		}
		delete(pins, r.name)
		if pin != "" && !strings.Contains(script, pin+`="`+r.version+`"`) {
			t.Errorf("sources has %s %s, which is not build-initramfs.sh's %s", r.name,
				r.version, pin)
		}
		if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(r.commit) || len(r.files) == 0 ||
			len(r.texts) == 0 {
			t.Errorf("sources: %+v lacks a whole commit, a file or a licence text", r)
		}
		wants := []string{" " + r.version,
			"- https://github.com/alpinelinux/aports/tree/" + r.commit + "/main/" + r.name + "\n"}
		links++
		for _, f := range r.files {
			if !regexp.MustCompile(`^[0-9a-f]{128}$`).MatchString(f[0]) ||
				!strings.HasPrefix(f[1], "https://") {
				t.Errorf("sources: the file %v lacks a SHA-512 or an https URL", f)
			}
			wants = append(wants, "- "+f[1]+" (sha512 "+f[0]+")\n")
			links++
		}
		for _, want := range wants {
			if !strings.Contains(offer, want) {
				t.Errorf("source-offer.txt lacks %q, of %s", want, r.name)
			}
		}
	}
	for name := range pins {
		t.Errorf("sources lacks %s", name)
	}
	// Besides the source, the offer links the licence and where to ask.
	if n := strings.Count(offer, "\n- "); n != links+2 {
		t.Errorf("source-offer.txt has %d links, want %d of the source and 2 more", n, links)
	}
	// The offer sends the reader to the archive by the name release.yml gives it.
	// The publish job's exact list has that name too, and no dry run reaches it:
	// a name changed in one place alone would stop only a pushed tag's run.
	const archive = "warden-driver-qemu-sources.tar"
	release := read(t, "../../.github/workflows/release.yml")
	if !strings.Contains(offer, " the release itself, "+archive+".\n") ||
		!strings.Contains(release, "-cf release/"+archive+" ") ||
		!strings.Contains(release, " "+archive+" >> ../expected\n") {
		t.Errorf("source-offer.txt, and release.yml's tar step and list of a release's files, do not all name the archive %s", archive)
	}
	alpine := regexp.MustCompile(`ALPINE_VERSION="([^"]+)"`).FindStringSubmatch(script)
	if alpine == nil || !strings.Contains(offer, "both from Alpine "+alpine[1]+",") {
		t.Errorf("source-offer.txt does not name build-initramfs.sh's Alpine %v", alpine)
	}
}

func posix(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range append([]string{"sh"}, tools...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on this host", tool)
		}
	}
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

// A package that says another source built it than sources pins stops the
// script, naming what it says, before anything is made of it, though its
// checksum is the one pinned; so neither pin moves without the source.
func TestAnotherSourceStopsTheBuild(t *testing.T) {
	posix(t, "tar", "gzip")
	script := read(t, "build-initramfs.sh")
	version := func(pin string) string {
		return regexp.MustCompile(pin + `="([^"]+)"`).FindStringSubmatch(script)[1]
	}
	sources := map[string]recipe{}
	for _, r := range recipes(t) {
		sources[r.name] = r
	}
	for name, tc := range map[string]struct {
		change func(info string) string
		want   string
	}{
		// The package holds nothing but what it says of itself, so the script
		// goes on to miss the program in it.
		"the pinned source": {func(s string) string { return s }, "has no bin/busybox.static"},
		"another version": {func(s string) string {
			return strings.Replace(s, "pkgver = ", "pkgver = 9", 1)
		}, "recipe linux-lts 9"},
		"another commit": {func(s string) string {
			return strings.Replace(s, "commit = ", "commit = 0", 1)
		}, "was built from this source, which tools/build-vm/sources"},
		"another recipe": {func(s string) string {
			return strings.Replace(s, "origin = linux-lts", "origin = linux-edge", 1)
		}, "recipe linux-edge "},
		"another licence": {func(s string) string {
			return strings.Replace(s, "GPL-2.0-only", "GPL-3.0-only", 1)
		}, " GPL-3.0-only"},
		"no word of its source": {func(string) string { return "" }, "\n  recipe    \n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			vm := filepath.Join(dir, "tools", "build-vm")
			edited := script
			for _, p := range []struct{ pkg, origin, pin string }{
				{"busybox-static", "busybox", "BUSYBOX"}, {"linux-virt", "linux-lts", "LINUX"}} {
				r := sources[p.origin]
				info := fmt.Sprintf("pkgname = %s\npkgver = %s\norigin = %s\ncommit = %s\n"+
					"license = %s\n", p.pkg, r.version, r.name, r.commit, r.license)
				if p.pkg == "linux-virt" {
					info = tc.change(info)
				}
				write(t, filepath.Join(dir, p.pkg, ".PKGINFO"), info, 0o600)
				apk := filepath.Join(vm, ".cache", "x86_64",
					p.pkg+"-"+version(p.pin+"_VERSION")+".apk")
				if err := os.MkdirAll(filepath.Dir(apk), 0o755); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("tar", "-czf", apk, "-C",
					filepath.Join(dir, p.pkg), ".PKGINFO").CombinedOutput(); err != nil {
					t.Fatalf("tar: %v %s", err, out)
				}
				data, err := os.ReadFile(apk)
				if err != nil {
					t.Fatal(err)
				}
				edited = regexp.MustCompile(p.pin+`_SHA256="[0-9a-f]{64}"`).
					ReplaceAllString(edited, fmt.Sprintf(`%s_SHA256="%x"`, p.pin,
						sha256.Sum256(data)))
			}
			write(t, filepath.Join(vm, "build-initramfs.sh"), edited, 0o600)
			write(t, filepath.Join(vm, "sources"), read(t, "sources"), 0o600)
			c := exec.Command("sh", filepath.Join(vm, "build-initramfs.sh"))
			c.Env = append(os.Environ(), "ARCH=x86_64")
			out, err := c.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("%v, want a stop with %q:\n%s", err, tc.want, out)
			}
			if _, err := os.Stat(filepath.Join(vm, "output", "vmlinuz")); err == nil {
				t.Error("the script made a kernel of the package")
			}
		})
	}
}

// fetch-sources.sh keeps each recipe's whole directory, its upstream files and
// its licence texts, and downloads nothing it has; and it stops, saying which,
// at a file with another content, at a sum or a version the recipe does not
// give, and at a source that does not answer. Local files stand in for the
// network: git's configuration maps the address of aports to a repository
// here, and curl is a script.
func TestFetchSources(t *testing.T) {
	posix(t, "git", "tar", "gzip")
	dir := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	upstream := filepath.Join(dir, "upstream")
	write(t, filepath.Join(upstream, "lib-1.2", "COPYING"), "the terms\n", 0o600)
	write(t, filepath.Join(upstream, "lib-1.2", "legal", "NOTE"), "a note\n", 0o600)
	tarball := filepath.Join(upstream, "lib-1.2.tar.gz")
	run("tar", "-czf", tarball, "-C", upstream, "lib-1.2")
	data, err := os.ReadFile(tarball)
	if err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha512.Sum512(data))

	aports := filepath.Join(dir, "aports")
	write(t, filepath.Join(aports, "main", "lib", "APKBUILD"),
		"pkgver=1.2\npkgrel=3\nsha512sums=\"\n"+sum+"  lib-1.2.tar.gz\n\"\n", 0o600)
	write(t, filepath.Join(aports, "main", "lib", "fix.patch"), "a patch\n", 0o600)
	run("git", "init", "-q", aports)
	run("git", "-C", aports, "config", "uploadpack.allowFilter", "true")
	run("git", "-C", aports, "add", ".")
	run("git", "-C", aports, "-c", "user.name=t", "-c", "user.email=t", "-c",
		"commit.gpgsign=false", "commit", "-q", "-m", "lib")
	commit := run("git", "-C", aports, "rev-parse", "HEAD")

	bin := filepath.Join(dir, "bin")
	write(t, filepath.Join(bin, "curl"), `#!/bin/sh
while [ $# -gt 1 ]; do
    if [ "$1" = -o ]; then out="$2"; fi
    shift
done
echo "fetched $1"
cp "$UPSTREAM/${1##*/}" "$out"
`, 0o755)
	script := filepath.Join(dir, "tools", "fetch-sources.sh")
	write(t, script, read(t, "fetch-sources.sh"), 0o755)
	const url = "https://example.com/lib-1.2.tar.gz"
	fetch := func(out string, lines ...string) (string, error) {
		write(t, filepath.Join(dir, "tools", "sources"), "# a comment\n\n"+
			strings.Join(lines, "\n")+"\n", 0o600)
		c := exec.Command("sh", script, out)
		c.Env = append(os.Environ(), "UPSTREAM="+upstream,
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.file://"+aports+".insteadOf",
			"GIT_CONFIG_VALUE_0=https://github.com/alpinelinux/aports")
		said, err := c.CombinedOutput()
		return string(said), err
	}

	recipe := "recipe lib 1.2-r3 " + commit + " MIT"
	good := []string{recipe, "file " + sum + " " + url, "license lib-1.2/COPYING",
		"license lib-1.2/legal/NOTE"}
	out := filepath.Join(dir, "out")
	if said, err := fetch(out, good...); err != nil {
		t.Fatalf("%v %s", err, said)
	}
	for name, want := range map[string]string{
		"lib-1.2-r3/recipe/fix.patch": "a patch\n",
		"lib-1.2-r3/lib-1.2.tar.gz":   string(data),
		"licenses/lib-COPYING":        "the terms\n",
		"licenses/lib-legal-NOTE":     "a note\n",
	} {
		if got := read(t, filepath.Join(out, filepath.FromSlash(name))); got != want {
			t.Errorf("%s has %d bytes, want %d", name, len(got), len(want))
		}
	}
	if said, err := fetch(out, good...); err != nil || strings.Contains(said, "fetched") {
		t.Errorf("a second run downloads again, or fails: %v %s", err, said)
	}
	write(t, filepath.Join(out, "lib-1.2-r3", "lib-1.2.tar.gz"), "another", 0o600)
	if said, err := fetch(out, good...); err == nil ||
		!strings.Contains(said, "is not the file tools/build-vm/sources pins") {
		t.Errorf("another content: %v %s", err, said)
	}
	for want, lines := range map[string][]string{
		"builds another version of lib than 1.2-r4": {strings.Replace(recipe, "-r3", "-r4", 1)},
		"does not give the commit": {strings.Replace(recipe, commit,
			strings.Repeat("0", 40), 1)},
		"does not give the sum pinned":                         {recipe, "file " + strings.Repeat("0", 128) + " " + url},
		"https://example.com/gone.tar.gz cannot be downloaded": {recipe, "file " + sum + " https://example.com/gone.tar.gz"},
		"has no lib-1.2/LICENSE":                               {recipe, "file " + sum + " " + url, "license lib-1.2/LICENSE"},
		"a line that starts with files":                        {"files x"},
	} {
		if said, err := fetch(filepath.Join(t.TempDir(), "out"), lines...); err == nil ||
			!strings.Contains(said, want) || strings.Contains(said, "Every pinned") {
			t.Errorf("%v, want a stop with %q:\n%s", err, want, said)
		}
	}
}

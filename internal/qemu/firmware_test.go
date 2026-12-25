package qemu

import (
	"path/filepath"
	"testing"
)

// useFirmwarePaths looks for arch's firmware at paths alone.
func useFirmwarePaths(t *testing.T, arch string, paths ...string) {
	t.Helper()
	old := firmwarePaths
	firmwarePaths = map[string][]string{arch: paths}
	t.Cleanup(func() { firmwarePaths = old })
}

// haveFirmware gives the host a firmware, for a test of a disk-image build VM
// on a machine that may have none.
func haveFirmware(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "code.fd")
	writeFile(t, p, "firmware")
	useFirmwarePaths(t, hostQEMUArch(), p)
}

// The firmware is the first of the paths that exists; none is refused with
// each place looked in, and never passed on as a bare name.
func TestFirmware(t *testing.T) {
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a.fd"), filepath.Join(dir, "b.fd"), filepath.Join(dir, "c.fd")
	useFirmwarePaths(t, "x86_64", a, b, c)
	_, err := efiFirmware("x86_64")
	if msg(err) != "no UEFI firmware for x86_64 found (looked for "+a+", "+b+", "+c+")" ||
		fix(err) == "" {
		t.Errorf("none: %q (%s)", msg(err), fix(err))
	}
	writeFile(t, c, "c")
	writeFile(t, b, "b")
	if got, err := efiFirmware("x86_64"); err != nil || got != b {
		t.Errorf("b and c exist: %q, %v; want %q", got, err, b)
	}
}

func TestFirmwareFix(t *testing.T) {
	for _, tc := range []struct{ goos, arch, want string }{
		{"darwin", "aarch64", "install it: brew install qemu"},
		{"linux", "aarch64", "install it: apt install qemu-efi-aarch64 (or your distro's " +
			"equivalent)"},
		{"linux", "x86_64", "install it: apt install ovmf (or your distro's equivalent)"},
	} {
		if got := firmwareFix(tc.goos, tc.arch); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.goos, tc.arch, got, tc.want)
		}
	}
}

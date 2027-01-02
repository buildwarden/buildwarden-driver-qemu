//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// initramfsCommands are the commands the direct-boot initramfs links to
// busybox, read from tools/build-vm/build-initramfs.sh.
func initramfsCommands(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "build-vm", "build-initramfs.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)for cmd in (.*?); do`).FindSubmatch(b)
	if m == nil {
		t.Fatal("build-initramfs.sh: no 'for cmd in ...; do' list")
	}
	return strings.Fields(strings.ReplaceAll(string(m[1]), "\\", " "))
}

// TestScriptRunsOnDirectBoot runs every build's script with only the
// commands the direct-boot initramfs has (and busybox) on PATH, warden-io
// and the probe stubbed: it reaches the probe, as it did not when it ran a
// chmod the initramfs lacks (exit 127 on macos-qemu).
func TestScriptRunsOnDirectBoot(t *testing.T) {
	chmod, err := exec.LookPath("chmod")
	if err != nil {
		t.Skip("no chmod on this host")
	}
	dir := t.TempDir()
	bin, tmp := filepath.Join(dir, "bin"), filepath.Join(dir, "tmp")
	for _, d := range []string{bin, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "log")
	stub := func(name, body string) {
		s := fmt.Sprintf("#!/bin/sh\necho %s \"$@\" >> %s\n%s", name, log, body)
		if err := os.WriteFile(filepath.Join(bin, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range initramfsCommands(t) {
		stub(c, "")
	}
	stub("busybox", fmt.Sprintf("shift\nexec %s \"$@\"\n", chmod))
	// warden-io fetch NAME -o PATH writes the file, not executable.
	stub("warden-io", "printf '#!/bin/sh\\necho probe \"$@\" >> "+log+"\\n' > \"$4\"\n")
	s := strings.NewReplacer("/opt/warden/", dir+"/none/", "/bin/warden-io",
		filepath.Join(bin, "warden-io"), "/tmp/", tmp+"/").Replace(fmt.Sprintf(script, 0))
	c := exec.Command("/bin/sh", "-c", s)
	c.Env = []string{"PATH=" + bin}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("the script fails with the initramfs's commands: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "probe "+tmp+"/build-link-spec.json") {
		t.Errorf("the probe did not run; calls:\n%s", got)
	}
}

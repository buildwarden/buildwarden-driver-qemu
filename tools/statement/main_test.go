package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu"
)

// call runs the program, and leaves the driver's version as it was.
func call(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	before := qemu.Version
	defer func() { qemu.Version = before }()
	var out, errs bytes.Buffer
	code = run(args, &out, &errs)
	return code, out.String(), errs.String()
}

// What a release states of each of its hosts is written out in testdata, so
// that a wrong architecture or program for a host no test runs on is seen.
func TestStatements(t *testing.T) {
	for _, platform := range platforms {
		want, err := os.ReadFile(filepath.Join("testdata",
			strings.Replace(platform, "/", "-", 1)+".json"))
		if err != nil {
			t.Fatal(err)
		}
		code, out, errs := call(t, "-version", "1.0.0-dev.1", platform)
		if code != 0 || out != string(want) {
			t.Errorf("%s: exit %d %s\n%s\nwant\n%s", platform, code, errs, out, want)
		}
	}
}

// A platform no release has a file for has no statement.
func TestRefused(t *testing.T) {
	for want, args := range map[string][]string{
		"no release has a file for windows/amd64": {"windows/amd64"},
		"no release has a file for darwin/amd64":  {"darwin/amd64"},
		"usage:":                                  {},
		"-host":                                   {"-host", "linux/amd64"},
	} {
		code, out, errs := call(t, args...)
		if wantCode := map[bool]int{true: 1, false: 2}[strings.HasPrefix(want, "no")]; code != wantCode ||
			out != "" || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d %q %s; want exit %d with %q", args, code, out, errs, wantCode, want)
		}
	}
}

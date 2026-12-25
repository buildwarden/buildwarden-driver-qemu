package qemu

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The claim token is replaced wherever the console has it, on more than one
// line and cut between writes at any place, and nothing else is changed.
func TestConsoleRedacts(t *testing.T) {
	const token = "aab-aac"
	in := "[0] Command line: console=ttyS0 warden.claim_token=" + token + "\r\n" +
		"[0] Kernel command line: warden.claim_token=" + token + " aab-aa\n" + token
	want := strings.ReplaceAll(in, token, secretMark)
	for size := 1; size <= len(in); size++ {
		var a, b bytes.Buffer
		c := newConsole(token, &a, &b)
		for p := range slices.Chunk([]byte(in), size) {
			if n, err := c.Write(p); n != len(p) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		c.close()
		if a.String() != want || b.String() != want {
			t.Fatalf("in writes of %d: %q and %q, want %q", size, a.String(), b.String(), want)
		}
	}
}

// A machine that ends in the middle of the token leaves no part of it.
func TestConsoleEndsInsideTheToken(t *testing.T) {
	var out bytes.Buffer
	c := newConsole("secret-token", &out)
	_, _ = c.Write([]byte("warden.claim_token=secret-to"))
	c.close()
	if got := out.String(); got != "warden.claim_token="+secretMark {
		t.Errorf("%q", got)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left") }

// An output that cannot be written neither ends the QEMU's own output nor
// keeps the others from it.
func TestConsoleOutlivesAnOutput(t *testing.T) {
	var out bytes.Buffer
	c := newConsole("", fullDisk{}, &out)
	if n, err := c.Write([]byte("line\n")); n != 5 || err != nil || out.String() != "line\n" {
		t.Errorf("Write = %d, %v; the other output has %q", n, err, out.String())
	}
}

// The last lines are the image's reason, printable; a kernel's panic is
// given from the line that says why, not by the end of its trace.
func TestConsoleLastLines(t *testing.T) {
	trace := strings.Repeat("[1.4]  some_function+0x1/0x2\r\n", 25)
	for _, tc := range []struct{ name, in, want string }{
		{"the image's init", "[1.0] a\r\n[1.1] b\r\n[1.2] c\r\ninit: keys: none\r\n" +
			"init: stopped: warden.claim_token is missing\r\n\r\n[1.8] ACPI: PM: S5\r\n" +
			"[1.9] reboot: Power \x1b[1mdown\r\n",
			"[1.2] c|init: keys: none|init: stopped: warden.claim_token is missing|" +
				`[1.8] ACPI: PM: S5|[1.9] reboot: Power \x1b[1mdown`},
		{"a panic", strings.Repeat("boot\n", 3000) + "[1.3] No filesystem\n" +
			"[1.3] Kernel panic - not syncing: VFS: Unable to mount root fs\r\n" + trace,
			"[1.3] Kernel panic - not syncing: VFS: Unable to mount root fs" +
				strings.Repeat("|[1.4]  some_function+0x1/0x2", 4)},
		{"nothing", "", ""},
	} {
		c := newConsole("t0ken")
		_, _ = c.Write([]byte(tc.in))
		c.close()
		if got := strings.Join(c.lastLines(), "|"); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

//go:build unix

package qemu

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// Both ends of the build's link are close-on-exec, and a child started once
// the pair exists holds neither: what it writes to either descriptor number
// never reaches the other end. The ends are one connected pair.
func TestLinkEndsAreCloseOnExec(t *testing.T) {
	relayEnd, buildEnd, err := newLink()
	if err != nil {
		t.Fatal(err)
	}
	defer relayEnd.Close()
	defer buildEnd.Close()
	ends := []int{int(relayEnd.Fd()), int(buildEnd.Fd())}
	for _, fd := range ends {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			t.Fatal(err)
		}
		if flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("descriptor %d is not close-on-exec", fd)
		}
	}

	script := fmt.Sprintf("echo child >&%d; echo child >&%d; true", ends[0], ends[1])
	_ = exec.Command("sh", "-c", script).Run()
	buf := make([]byte, 64)
	for _, fd := range ends {
		n, _, err := unix.Recvfrom(fd, buf, unix.MSG_DONTWAIT)
		if !errors.Is(err, unix.EAGAIN) {
			t.Errorf("descriptor %d received %q (%v): the child held an end", fd, buf[:n],
				err)
		}
	}

	if _, err := buildEnd.Write([]byte("frame")); err != nil {
		t.Fatal(err)
	}
	n, err := relayEnd.Read(buf)
	if err != nil || string(buf[:n]) != "frame" {
		t.Errorf("relay end read %q, %v; want the build end's frame", buf[:n], err)
	}
}

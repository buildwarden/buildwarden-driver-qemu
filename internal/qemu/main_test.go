package qemu

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// envTestSleep makes the test binary a process that only sleeps: the live
// reap tests start copies of it, under a QEMU's file name, with the command
// line they need.
const envTestSleep = "WARDEN_QEMU_TEST_SLEEP"

// sleeping is what such a copy writes to its standard output before it
// sleeps, so that who started it knows that it runs its own program.
const sleeping = "sleeping\n"

func TestMain(m *testing.M) {
	if os.Getenv(envTestSleep) != "" {
		fmt.Print(sleeping)
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

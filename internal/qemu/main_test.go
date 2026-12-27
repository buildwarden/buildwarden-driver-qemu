package qemu

import (
	"os"
	"testing"
	"time"
)

// envTestSleep makes the test binary a process that only sleeps: the live
// reap tests start copies of it, under a QEMU's file name, with the command
// line they need.
const envTestSleep = "WARDEN_QEMU_TEST_SLEEP"

func TestMain(m *testing.M) {
	if os.Getenv(envTestSleep) != "" {
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

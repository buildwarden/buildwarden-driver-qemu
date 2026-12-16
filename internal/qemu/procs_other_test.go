//go:build !darwin && !linux

package qemu

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
)

// Off macOS and Linux a build runs: run saves its state file without a run
// process, as warden always asks for one.
func TestRunWithoutLookupsElsewhere(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "s.state")
	d := &Driver{}
	if _, err := d.newWorkDir(&driver.BuildRequest{TempDir: t.TempDir()},
		&driver.Start{BuildID: reapID, StateFile: stateFile}); err != nil {
		t.Fatalf("run: %v", err)
	}
}

// Off macOS and Linux a state file that names a process is never reported
// as reaped: reap exits 1 and leaves the work directory.
func TestReapLooksNothingUpElsewhere(t *testing.T) {
	_, workDir, stateFile := deadBuild(t, process{PID: os.Getpid(), Started: "1",
		Executable: "/opt/warden/warden-driver-qemu"})
	removed, err := reapBuild(&hostProcesses, &bytes.Buffer{}, reapID, stateFile)
	wantFixable(t, err, "looks up processes on macOS and Linux only")
	if removed != 0 {
		t.Errorf("removed %d", removed)
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Errorf("the work directory was removed: %v", err)
	}
}

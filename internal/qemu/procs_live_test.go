//go:build darwin || linux

package qemu

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
)

// sleeper starts a copy of the test binary at path that only sleeps
// (envTestSleep), with args as its command line, which the test kills at
// its end if reap did not, and returns it as the host's process table has
// it. It reads the table only once the copy has said that it sleeps: until
// then the table may still show what the child was before its exec, and
// Start's return does not promise otherwise (Linux sets the command name,
// which processesPrefixed goes by, after Start can have returned).
func sleeper(t *testing.T, path string, args ...string) (*exec.Cmd, process) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := driver.CopyFile(exe, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, args...)
	cmd.Env = append(os.Environ(), envTestSleep+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	said := make([]byte, len(sleeping))
	if _, err := io.ReadFull(stdout, said); err != nil || string(said) != sleeping {
		t.Fatalf("the child said %q, %v, want %q", said, err, sleeping)
	}
	started, found, err := processStarted(cmd.Process.Pid)
	if err != nil || !found {
		t.Fatalf("the child is not in the process table: %v, %v", found, err)
	}
	exe, err = processExecutable(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(exe) != filepath.Base(path) {
		t.Fatalf("the process table has the child running %s, want %s", exe, path)
	}
	return cmd, process{PID: cmd.Process.Pid, Started: started, Executable: exe,
		Args: args}
}

// On the host's own process table: this process is found with its
// executable, a process that has exited is not, and a process whose file
// name starts qemu-system- is listed with its command line.
func TestHostProcesses(t *testing.T) {
	self, err := hostProcesses.self()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if self.PID != os.Getpid() || self.Started == "" ||
		filepath.Base(self.Executable) != filepath.Base(exe) {
		t.Errorf("this process is %+v, the test binary %s", self, exe)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, found, err := processStarted(cmd.Process.Pid); found || err != nil {
		t.Errorf("an exited process is found: %v, %v", found, err)
	}
	_, q := sleeper(t, filepath.Join(t.TempDir(), "qemu-system-test"), "-m", "512")
	listed, err := processesPrefixed(qemuPrefix)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(listed, func(p process) bool { return p.PID == q.PID })
	if i < 0 || listed[i].Started != q.Started || listed[i].Executable != q.Executable ||
		!slices.Equal(listed[i].Args, []string{"-m", "512"}) {
		t.Errorf("listed %+v, want %+v among them", listed, q)
	}
}

// reap on live processes: a surviving run process is killed on the
// three-way match, and a QEMU whose command line names the build's work
// directory; one naming another build's is left, as is a process whose
// recorded start time differs.
func TestReapLiveProcesses(t *testing.T) {
	bin := t.TempDir()
	runCmd, run := sleeper(t, filepath.Join(bin, "warden-driver-qemu"))
	_, other := sleeper(t, filepath.Join(bin, "warden-driver-other"))
	root, workDir, stateFile := deadBuild(t, run)
	qemuCmd, _ := sleeper(t, filepath.Join(bin, "qemu-system-test"), qemuArgs(workDir)...)
	_, another := sleeper(t, filepath.Join(t.TempDir(), "qemu-system-test"),
		qemuArgs(filepath.Join(root, "warden-qemu-zzzzzzzz-1"))...)

	var log bytes.Buffer
	removed, err := reapBuild(&hostProcesses, &log, reapID, stateFile)
	if err != nil || removed != 3 {
		t.Fatalf("reap removed %d, %v, want the driver, the QEMU and the work "+
			"directory in %s\n%s", removed, err, root, log.String())
	}
	for name, cmd := range map[string]*exec.Cmd{"driver": runCmd, "QEMU": qemuCmd} {
		if err := cmd.Wait(); err == nil {
			t.Errorf("the %s was not killed", name)
		}
	}
	if _, found, _ := processStarted(another.PID); !found {
		t.Error("another build's QEMU was killed")
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Errorf("the work directory is left: %v", err)
	}
	if again, err := reapBuild(&hostProcesses, &log, reapID, stateFile); err != nil ||
		again != 0 {
		t.Errorf("a second reap removed %d, %v", again, err)
	}

	// The ID alive with another start time is not the build's.
	stale := other
	stale.Started = "1"
	_, _, stateFile = deadBuild(t, stale)
	if removed, err := reapBuild(&hostProcesses, &log, reapID, stateFile); err != nil ||
		removed != 1 {
		t.Errorf("reap removed %d, %v, want the work directory alone", removed, err)
	}
	if _, found, _ := processStarted(other.PID); !found {
		t.Error("a process that only shares the recorded ID was killed")
	}
}

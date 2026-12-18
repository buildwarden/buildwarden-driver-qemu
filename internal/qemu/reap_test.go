package qemu

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// fakeProcesses is a process table for reap's tests: the processes in it
// are live until killed.
type fakeProcesses struct {
	procs  []process
	killed []int
	// immortal are processes a kill does not end, and noKill ones it fails on.
	immortal, noKill map[int]bool
	// listErr fails the listing of processes by name.
	listErr error
}

func (f *fakeProcesses) table() *processes {
	find := func(pid int) *process {
		for i := range f.procs {
			if f.procs[i].PID == pid {
				return &f.procs[i]
			}
		}
		return nil
	}
	return &processes{
		started: func(pid int) (string, bool, error) {
			if p := find(pid); p != nil {
				return p.Started, true, nil
			}
			return "", false, nil
		},
		executable: func(pid int) (string, error) {
			if p := find(pid); p != nil {
				return p.Executable, nil
			}
			return "", errors.New("no such process")
		},
		prefixed: func(prefix string) ([]process, error) {
			if f.listErr != nil {
				return nil, f.listErr
			}
			var out []process
			for _, p := range f.procs {
				if strings.HasPrefix(filepath.Base(p.Executable), prefix) {
					out = append(out, p)
				}
			}
			return out, nil
		},
		kill: func(pid int) error {
			if f.noKill[pid] {
				return errors.New("operation not permitted")
			}
			f.killed = append(f.killed, pid)
			if f.immortal[pid] {
				return nil
			}
			for i := range f.procs {
				if f.procs[i].PID == pid {
					f.procs = append(f.procs[:i], f.procs[i+1:]...)
					break
				}
			}
			return nil
		},
	}
}

const reapID = "k3v9x2ab"

// deadBuild is what a killed build left under a fresh root: its work
// directory, and a state file naming run.
func deadBuild(t *testing.T, run process) (root, workDir, stateFile string) {
	t.Helper()
	root = t.TempDir()
	workDir = filepath.Join(root, "warden-qemu-"+reapID+"-1234")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "build-overlay.qcow2"), []byte("disk"),
		0o600); err != nil {
		t.Fatal(err)
	}
	stateFile = filepath.Join(t.TempDir(), "build-qemu-"+reapID+".state")
	if err := drivercmd.SaveState(stateFile, state{Run: run, TmpRoot: root}); err != nil {
		t.Fatal(err)
	}
	return root, workDir, stateFile
}

// qemuArgs is a QEMU command line that names the work directory dir, as
// the relay's does.
func qemuArgs(dir string) []string {
	return []string{"-kernel", "/assets/relay-vm-vmlinuz", "-initrd",
		filepath.Join(dir, "relay-initrd.cpio.gz"), "-netdev",
		"stream,id=buildnet,server=on,addr.type=unix,addr.path=vlan.sock",
		"-pidfile", filepath.Join(dir, "relay.pid")}
}

func asFixable(err error, fe **driver.FixableError) bool {
	return errors.As(err, fe) && (*fe).Fix != ""
}

func wantFixable(t *testing.T, err error, part string) {
	t.Helper()
	var fe *driver.FixableError
	if !asFixable(err, &fe) || !strings.Contains(fe.Msg, part) {
		t.Errorf("error %v, want a fixable error with a fix that names %q", err, part)
	}
}

// reap kills the surviving run process only when its ID, start time and
// executable all match the state file; then every QEMU whose command line
// names the build's work directory under the recorded root; then removes the
// work directory. A second reap removes nothing.
func TestReapThreeWayMatch(t *testing.T) {
	run := process{PID: 4242, Started: "1700000000.000001",
		Executable: "/opt/warden/warden-driver-qemu"}
	for _, tc := range []struct {
		name string
		live process
		kill bool
	}{
		{"all three match", run, true},
		{"another start time", process{PID: run.PID, Started: "1700000999.000000",
			Executable: run.Executable}, false},
		{"another executable", process{PID: run.PID, Started: run.Started,
			Executable: "/usr/bin/vim"}, false},
		{"another process ID", process{PID: 4243, Started: run.Started,
			Executable: run.Executable}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, workDir, stateFile := deadBuild(t, run)
			relay := process{PID: 5001, Started: "1",
				Executable: "/opt/homebrew/bin/qemu-system-aarch64", Args: qemuArgs(workDir)}
			build := process{PID: 5002, Started: "1",
				Executable: "/opt/homebrew/bin/qemu-system-aarch64",
				Args: []string{"-kernel", "/assets/build-vm-vmlinuz", "-netdev",
					"stream,id=relaynet,addr.type=unix,addr.path=vlan.sock",
					"-pidfile", filepath.Join(workDir, "build.pid")}}
			// QEMUs that are not this build's: another build's in the same
			// root, one of this build's ID outside the recorded root, and a
			// process that is not QEMU naming the work directory.
			others := []process{
				{PID: 5003, Started: "1", Executable: "/usr/bin/qemu-system-x86_64",
					Args: qemuArgs(filepath.Join(root, "warden-qemu-zzzzzzzz-1"))},
				{PID: 5004, Started: "1", Executable: "/usr/bin/qemu-system-x86_64",
					Args: qemuArgs(filepath.Join(t.TempDir(), "warden-qemu-"+reapID+"-9"))},
				{PID: 5005, Started: "1", Executable: "/usr/bin/tail",
					Args: []string{"-f", filepath.Join(workDir, "console.log")}},
			}
			f := &fakeProcesses{procs: append([]process{tc.live, relay, build}, others...)}
			var log bytes.Buffer
			removed, err := reapBuild(f.table(), &log, reapID, stateFile)
			if err != nil {
				t.Fatal(err)
			}
			wantKilled, wantRemoved := []int{relay.PID, build.PID}, 3
			if tc.kill {
				wantKilled, wantRemoved = []int{run.PID, relay.PID, build.PID}, 4
			}
			if removed != wantRemoved || !slices.Equal(f.killed, wantKilled) {
				t.Errorf("removed %d and killed %v, want %d and %v\n%s", removed,
					f.killed, wantRemoved, wantKilled, log.String())
			}
			if _, err := os.Stat(workDir); !os.IsNotExist(err) {
				t.Errorf("the work directory is left: %v", err)
			}
			wantLog := "Removing the build's QEMU, process 5001 " +
				"(/opt/homebrew/bin/qemu-system-aarch64)\n"
			if !strings.Contains(log.String(), wantLog) ||
				!strings.HasSuffix(log.String(), "Removing "+workDir+"\n") {
				t.Errorf("reap printed:\n%s", log.String())
			}
			if again, err := reapBuild(f.table(), &log, reapID, stateFile); err != nil ||
				again != 0 {
				t.Errorf("a second reap removed %d, %v", again, err)
			}
		})
	}
}

// With no state file the build created nothing: reap removes nothing, even
// with a work directory of the same ID about.
func TestReapNoStateFile(t *testing.T) {
	_, workDir, _ := deadBuild(t, process{})
	f := &fakeProcesses{}
	removed, err := reapBuild(f.table(), &bytes.Buffer{}, reapID,
		filepath.Join(t.TempDir(), "none.state"))
	if err != nil || removed != 0 {
		t.Errorf("reap removed %d, %v", removed, err)
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Errorf("the work directory was removed: %v", err)
	}
}

// What reap could not look at, kill or wait out is exit 1 with a fixable
// error, and it does not go on to the work directory.
func TestReapFailures(t *testing.T) {
	_, workDir, stateFile := deadBuild(t, process{})
	qemu := process{PID: 6001, Started: "1", Executable: "/usr/bin/qemu-system-aarch64",
		Args: qemuArgs(workDir)}
	for _, tc := range []struct {
		name string
		f    *fakeProcesses
		want string
	}{
		{"the list", &fakeProcesses{listErr: errors.New("sysctl failed")},
			"could not look at the processes running qemu-system-*"},
		{"the kill", &fakeProcesses{procs: []process{qemu},
			noKill: map[int]bool{6001: true}}, "killing the build's QEMU, process 6001"},
		{"the wait", &fakeProcesses{procs: []process{qemu},
			immortal: map[int]bool{6001: true}}, "was killed and is not gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := reapWait
			t.Cleanup(func() { reapWait = orig })
			reapWait = 0
			_, err := reapBuild(tc.f.table(), &bytes.Buffer{}, reapID, stateFile)
			wantFixable(t, err, tc.want)
			if _, err := os.Stat(workDir); err != nil {
				t.Errorf("the work directory was removed: %v", err)
			}
		})
	}
}

// run saves its state file, naming this process and the recorded root, and
// only then makes the work directory in that root.
func TestRunSavesStateBeforeTheWorkDir(t *testing.T) {
	self := process{PID: os.Getpid(), Started: "7", Executable: "/x/warden-driver-qemu"}
	root := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "s.state")
	f := &fakeProcesses{procs: []process{self}}
	table := f.table()
	started := table.started
	table.started = func(pid int) (string, bool, error) {
		if entries, _ := os.ReadDir(root); len(entries) != 0 {
			t.Errorf("the work directory exists before the state is saved")
		}
		return started(pid)
	}
	d := &Driver{procs: table}
	req := &driver.BuildRequest{TempDir: root}
	dir, err := d.newWorkDir(req, &driver.Start{BuildID: reapID, StateFile: stateFile})
	if err != nil {
		t.Fatal(err)
	}
	var st state
	if found, err := drivercmd.LoadState(stateFile, &st); !found || err != nil {
		t.Fatalf("no state file: %v", err)
	}
	if st.Run.PID != self.PID || st.Run.Started != self.Started ||
		st.Run.Executable != self.Executable || st.TmpRoot != root ||
		!strings.HasPrefix(dir, filepath.Join(root, "warden-qemu-"+reapID+"-")) {
		t.Errorf("state %+v and work directory %s, root %s", st, dir, root)
	}
}

// On a system the driver does not look processes up on, run saves a state
// file with the recorded root and no run process, and the build goes on;
// reap of it is exit 1 at the listing of QEMU processes and leaves the work
// directory (decision 8).
func TestRunWithoutProcessLookups(t *testing.T) {
	noLookup := errors.New("no process lookups here")
	table := &processes{
		none:       true,
		started:    func(int) (string, bool, error) { return "", false, noLookup },
		executable: func(int) (string, error) { return "", noLookup },
		prefixed:   func(string) ([]process, error) { return nil, noLookup },
		kill:       func(int) error { return noLookup },
	}
	root := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "s.state")
	d := &Driver{procs: table}
	dir, err := d.newWorkDir(&driver.BuildRequest{TempDir: root},
		&driver.Start{BuildID: reapID, StateFile: stateFile})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"run"`) {
		t.Errorf("the state file names a run process: %s", raw)
	}
	var st state
	if found, err := drivercmd.LoadState(stateFile, &st); !found || err != nil ||
		st.TmpRoot != root || st.Run.PID != 0 {
		t.Errorf("state %+v, found %v, %v", st, found, err)
	}
	removed, err := reapBuild(table, &bytes.Buffer{}, reapID, stateFile)
	wantFixable(t, err, "could not look at the processes running qemu-system-*")
	if removed != 0 {
		t.Errorf("removed %d", removed)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the work directory was removed: %v", err)
	}
}

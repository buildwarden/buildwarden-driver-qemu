package qemu

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// state is the driver's state file: what reap needs to find a build again
// that its ID does not give (DRV-61). run saves it before it creates
// anything.
type state struct {
	// Run is the run process of the build: its ID, the start time the
	// system reports for it and its executable. reap kills a process only
	// when all three still match, so a reused ID is never killed. It is
	// absent on a system the driver does not look processes up on.
	Run process `json:"run,omitzero"`
	// TmpRoot is the directory the work directory is made in: the request's
	// tmpdir, else the system's as the build saw it, which a later warden
	// clean may see differently (under sudo most of all).
	TmpRoot string `json:"tmp_root"`
}

// process is one process as the system identifies it.
type process struct {
	PID int `json:"pid"`
	// Started is the start time the system reports for the process.
	Started string `json:"started"`
	// Executable is the path of the file it runs.
	Executable string `json:"executable"`
	// Args are its command line after the program name; they are read to
	// find a build's QEMU and never saved.
	Args []string `json:"-"`
}

// processes is the system's process table, as run and reap read it. The
// host's is hostProcesses; it is written for macOS and Linux, and on any
// other system every lookup is an error.
type processes struct {
	// none is true on a system the driver does not look processes up on:
	// run saves no run process there, and reap's lookups are errors.
	none bool
	// started is the start time of the live process with the ID pid; found
	// is false when there is none.
	started func(pid int) (started string, found bool, err error)
	// executable is the path of the file the process pid runs.
	executable func(pid int) (string, error)
	// prefixed are the live processes whose executable's file name starts
	// with prefix, with their command lines.
	prefixed func(prefix string) ([]process, error)
	// kill sends SIGKILL to pid; a process already gone is no error.
	kill func(pid int) error
}

// self is this process, as a state file names it.
func (ps *processes) self() (process, error) {
	pid := os.Getpid()
	started, found, err := ps.started(pid)
	if err == nil && !found {
		err = fmt.Errorf("the system lists no process %d", pid)
	}
	if err != nil {
		return process{}, fmt.Errorf("looking up the driver's own process: %w", err)
	}
	exe, err := ps.executable(pid)
	if err != nil {
		return process{}, fmt.Errorf("looking up the driver's own process: %w", err)
	}
	return process{PID: pid, Started: started, Executable: exe}, nil
}

// qemuPrefix starts the file name of every QEMU system emulator.
const qemuPrefix = "qemu-system-"

// reapWait is how long reap waits for a process it killed to be gone.
var reapWait = 10 * time.Second

// reap removes what build req.BuildID left, from its state file (DRV-24).
func reap(_ context.Context, req *drivercmd.ReapRequest) (int, error) {
	return reapBuild(&hostProcesses, stderrOf(req.Streams), req.BuildID, req.StateFile)
}

// reapBuild removes what the build id left, in this order: its surviving
// run process, when the process the state file names still has the
// recorded start time and executable; every QEMU whose command line names
// the build's work directory under the recorded root, found that way and
// never by a stored process ID, since QEMU runs in its own process group and
// outlives a killed driver; and the work directories under the recorded
// root. It returns how many processes it killed and directories it
// removed. Whatever it could not look at, kill or remove is a fixable error:
// it never reports success for something it could not look at. With no
// state file the build created nothing, and nothing is removed.
func reapBuild(ps *processes, w io.Writer, id, stateFile string) (int, error) {
	var st state
	found, err := drivercmd.LoadState(stateFile, &st)
	if err != nil || !found {
		return 0, err
	}
	if st.TmpRoot == "" {
		return 0, driver.Fixable("remove the file if the build left nothing",
			"the state file %s names no temporary directory to look in", stateFile)
	}
	removed := 0
	if ok, err := runSurvives(ps, st.Run); err != nil {
		return removed, err
	} else if ok {
		if err := killProcess(ps, w, "the build's driver", st.Run); err != nil {
			return removed, err
		}
		removed++
	}
	qemus, err := ps.prefixed(qemuPrefix)
	if err != nil {
		return removed, cannotLook("the processes running %s*: %v", qemuPrefix, err)
	}
	for _, p := range qemus {
		if !namesWorkDir(p.Args, st.TmpRoot, id) {
			continue
		}
		if err := killProcess(ps, w, "the build's QEMU", p); err != nil {
			return removed, err
		}
		removed++
	}
	dirs, err := workDirs(st.TmpRoot, id)
	if err != nil {
		return removed, cannotLook("the temporary directory %s: %v", st.TmpRoot, err)
	}
	for _, dir := range dirs {
		fmt.Fprintf(w, "Removing %s\n", dir)
		if err := os.RemoveAll(dir); err != nil {
			return removed, driver.Fixable("remove it, as the user who owns it or "+
				"with sudo, then run warden clean again",
				"removing the build's work directory: %v", err)
		}
		removed++
	}
	return removed, nil
}

// cannotLook is the error of a place reap could not look in (DRV-24).
func cannotLook(format string, args ...any) error {
	return driver.Fixable("run warden clean again on the host the build ran on, as "+
		"the user who ran it or with sudo",
		"the qemu driver could not look at "+format, args...)
}

// runSurvives reports whether the process the state file names is still the
// build's run: a live process with the recorded ID, start time and
// executable. A process that differs in one of them is not the build's.
func runSurvives(ps *processes, run process) (bool, error) {
	if run.PID <= 0 {
		return false, nil
	}
	started, found, err := ps.started(run.PID)
	if err != nil {
		return false, cannotLook("process %d: %v", run.PID, err)
	}
	if !found || started != run.Started {
		return false, nil
	}
	exe, err := ps.executable(run.PID)
	if err != nil {
		return false, cannotLook("process %d: %v", run.PID, err)
	}
	return exe == run.Executable, nil
}

// killProcess kills p and waits up to reapWait for it to be gone: no live
// process has its ID, or the one that has started at another time.
func killProcess(ps *processes, w io.Writer, what string, p process) error {
	fmt.Fprintf(w, "Removing %s, process %d (%s)\n", what, p.PID, p.Executable)
	if err := ps.kill(p.PID); err != nil {
		return driver.Fixable("run warden clean as the user who ran the build, or "+
			"with sudo",
			"killing %s, process %d: %v", what, p.PID, err)
	}
	deadline := time.Now().Add(reapWait)
	for {
		started, found, err := ps.started(p.PID)
		if err != nil {
			return cannotLook("process %d: %v", p.PID, err)
		}
		if !found || started != p.Started {
			return nil
		}
		if !time.Now().Before(deadline) {
			return driver.Fixable("run warden clean again",
				"%s, process %d, was killed and is not gone after %s", what, p.PID,
				reapWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// workDirName is what driver.NewWorkDir is given for the build id: the work
// directory is warden-qemu-<id>-<random>.
func workDirName(id string) string { return "qemu-" + id }

// workDirPrefix starts the name of the build id's work directory.
func workDirPrefix(id string) string { return "warden-" + workDirName(id) + "-" }

// namesWorkDir reports whether a command line holds a path in a work
// directory of the build id in root: an argument that starts with it, or
// that has it as an option's value (addr.path=<path>, file=<path>).
func namesWorkDir(args []string, root, id string) bool {
	path := filepath.Join(root, workDirPrefix(id))
	for _, a := range args {
		if strings.HasPrefix(a, path) || strings.Contains(a, "="+path) {
			return true
		}
	}
	return false
}

// workDirs are the work directories of the build id in root. A root that
// does not exist holds none.
func workDirs(root, id string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), workDirPrefix(id)) {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	return dirs, nil
}

// newWorkDir saves the build's state file and only then makes the build's
// work directory, the first thing a build creates (DRV-61): the state names
// this process and the directory the work directory is made in, which reap
// needs and the build ID does not give. On a system the driver does not look
// processes up on it names the directory alone, and the build runs; reap of
// it is exit 1 there, at the listing of QEMU processes. The work directory is made in that
// directory as recorded, so that its path in QEMU's command line starts with
// it.
func (d *Driver) newWorkDir(req *driver.BuildRequest, start *driver.Start) (string,
	error) {
	root, err := tmpRoot(req.TempDir)
	if err != nil {
		return "", err
	}
	if start.StateFile != "" {
		ps := d.procs
		if ps == nil {
			ps = &hostProcesses
		}
		st := state{TmpRoot: root}
		if !ps.none {
			if st.Run, err = ps.self(); err != nil {
				return "", err
			}
		}
		if err := drivercmd.SaveState(start.StateFile, st); err != nil {
			return "", err
		}
	}
	req.TempDir = root
	return driver.NewWorkDir(req, workDirName(start.BuildID))
}

// tmpRoot is the directory a build's work directory is made in, absolute:
// tempDir, the request's, else the system's.
func tmpRoot(tempDir string) (string, error) {
	if tempDir == "" {
		tempDir = os.TempDir()
	}
	root, err := filepath.Abs(tempDir)
	if err != nil {
		return "", fmt.Errorf("the temporary directory %s: %w", tempDir, err)
	}
	return root, nil
}

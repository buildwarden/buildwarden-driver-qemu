//go:build linux

package qemu

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// hostProcesses is Linux's process table, read from /proc.
var hostProcesses = processes{
	started:    processStarted,
	executable: processExecutable,
	prefixed:   processesPrefixed,
	kill:       killProcessID,
}

// maxComm is the most of an executable's file name the kernel keeps as the
// process's command name (TASK_COMM_LEN less its NUL).
const maxComm = 15

// processStarted is field 22 (starttime) of /proc/<pid>/stat, in clock
// ticks since boot. A process that is gone, or exited and not yet collected
// (a zombie, which runs nothing), is not found.
func processStarted(pid int) (string, bool, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if gone(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	f, err := statFields(string(stat))
	if err != nil {
		return "", false, fmt.Errorf("process %d: %w", pid, err)
	}
	if f[0] == "Z" {
		return "", false, nil
	}
	return f[19], true, nil
}

// statFields are the fields of a /proc/<pid>/stat line from field 3
// (state) on: the command name (field 2) may hold spaces and parentheses,
// so they are counted from its last ')'. Field 22 is the 20th.
func statFields(stat string) ([]string, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return nil, errors.New("malformed stat line")
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 20 {
		return nil, fmt.Errorf("stat line has %d fields after the name", len(f))
	}
	return f, nil
}

func processExecutable(pid int) (string, error) {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(exe, " (deleted)"), nil
}

// processesPrefixed reads every process's command name and keeps those
// that start with prefix, then reads the executable and command line of
// each: one whose executable's file name starts with prefix is returned,
// and one that cannot be read is an error, since it may be one. A process
// that is gone by then is passed over.
func processesPrefixed(prefix string) ([]process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	comm := prefix
	if len(comm) > maxComm {
		comm = comm[:maxComm]
	}
	var out []process
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		p, ok, err := prefixedProcess(pid, comm, prefix)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// prefixedProcess is process pid when its command name starts with comm
// and its executable's file name with prefix.
func prefixedProcess(pid int, comm, prefix string) (process, bool, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	name, err := os.ReadFile(dir + "/comm")
	if gone(err) {
		return process{}, false, nil
	}
	if err != nil {
		return process{}, false, err
	}
	if !strings.HasPrefix(string(name), comm) {
		return process{}, false, nil
	}
	started, found, err := processStarted(pid)
	if err != nil || !found {
		return process{}, false, err
	}
	exe, err := processExecutable(pid)
	if gone(err) {
		return process{}, false, nil
	}
	if err != nil {
		return process{}, false, fmt.Errorf("reading the executable of process %d: %w",
			pid, err)
	}
	if !strings.HasPrefix(filepath.Base(exe), prefix) {
		return process{}, false, nil
	}
	cmdline, err := os.ReadFile(dir + "/cmdline")
	if gone(err) {
		return process{}, false, nil
	}
	if err != nil {
		return process{}, false, fmt.Errorf("reading the command line of process %d: %w",
			pid, err)
	}
	args := strings.Split(string(bytes.TrimSuffix(cmdline, []byte{0})), "\x00")
	return process{PID: pid, Started: started, Executable: exe, Args: args[1:]}, true, nil
}

// gone is whether a /proc read failed because the process is gone.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func killProcessID(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil &&
		!errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

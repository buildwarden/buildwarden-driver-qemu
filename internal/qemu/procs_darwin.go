//go:build darwin

package qemu

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// hostProcesses is the Mac's process table, read with sysctl.
var hostProcesses = processes{
	started:    processStarted,
	executable: processExecutable,
	prefixed:   processesPrefixed,
	kill:       killProcessID,
}

// procZombie is a process's state once it has exited and is not yet
// collected by its parent (SZOMB): it runs nothing, and counts as gone.
const procZombie = 5

// maxComm is the most of an executable's file name the system keeps as the
// process's command name (MAXCOMLEN).
const maxComm = 16

func processStarted(pid int) (string, bool, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil {
		return "", false, err
	}
	for i := range kps {
		p := &kps[i].Proc
		if int(p.P_pid) == pid && p.P_stat != procZombie {
			return startTime(p), true, nil
		}
	}
	return "", false, nil
}

// startTime is a process's start time as the state file holds it.
func startTime(p *unix.ExternProc) string {
	return fmt.Sprintf("%d.%06d", p.P_starttime.Sec, p.P_starttime.Usec)
}

// processArgs reads kern.procargs2 of the process pid: the argument count,
// the path it was executed from, then its arguments, the program name
// first, each ended by a NUL.
func processArgs(pid int) (exe string, args []string, err error) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", nil, fmt.Errorf("reading the command line of process %d: %w", pid, err)
	}
	if len(buf) <= 4 {
		return "", nil, fmt.Errorf("reading the command line of process %d: no path", pid)
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return string(rest), nil, nil
	}
	exe, rest = string(rest[:i]), rest[i:]
	rest = bytes.TrimLeft(rest, "\x00")
	for n := 0; n < argc && len(rest) > 0; n++ {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			j = len(rest)
		}
		args = append(args, string(rest[:j]))
		rest = rest[min(j+1, len(rest)):]
	}
	return exe, args, nil
}

func processExecutable(pid int) (string, error) {
	exe, _, err := processArgs(pid)
	return exe, err
}

// processesPrefixed lists every user's processes once and keeps those whose
// command name starts with prefix, then reads the command line of each: one
// whose executable's file name starts with prefix is returned, and one that
// cannot be read is an error, since it may be one.
func processesPrefixed(prefix string) ([]process, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	comm := prefix
	if len(comm) > maxComm {
		comm = comm[:maxComm]
	}
	var out []process
	for i := range kps {
		p := &kps[i].Proc
		if p.P_stat == procZombie ||
			!strings.HasPrefix(unix.ByteSliceToString(p.P_comm[:]), comm) {
			continue
		}
		pid := int(p.P_pid)
		exe, args, err := processArgs(pid)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(filepath.Base(exe), prefix) {
			if len(args) > 0 {
				args = args[1:]
			}
			out = append(out, process{PID: pid, Started: startTime(p), Executable: exe,
				Args: args})
		}
	}
	return out, nil
}

func killProcessID(pid int) error {
	if err := unix.Kill(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	return nil
}

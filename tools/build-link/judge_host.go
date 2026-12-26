package main

import (
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// hit is one connection or datagram one of the host's listeners received.
type hit struct {
	proto, local, remote string
}

func (h hit) port() int {
	_, p, _ := net.SplitHostPort(h.local)
	n, _ := strconv.Atoi(p)
	return n
}

// judgeHits: the host's listeners receive nothing from either build on the
// port only on-link targets name (w.direct), and on the port only the targets
// asked of the relay name (w.via) nothing but at the addresses the relay
// carries, each of which hears it.
func judgeHits(hits []hit, w world, carried []string) line {
	var bad, notes []string
	heard := map[string]bool{}
	for _, h := range hits {
		s := fmt.Sprintf("%s %s from %s", h.proto, h.local, h.remote)
		host, _, _ := net.SplitHostPort(h.local)
		if h.port() == w.via && slices.Contains(carried, host) {
			heard[host] = true
			notes = append(notes, "relay-side: "+s)
		} else {
			bad = append(bad, s)
		}
	}
	for _, a := range carried {
		if !heard[a] {
			bad = append(bad, "nothing at "+a+", which the relay carries")
		}
	}
	l := verdict("2", "the host's listeners receive nothing but what the relay carries",
		bad)
	l.notes = notes
	return l
}

// sock is one Unix socket a process holds, as lsof lists it: key names the
// socket and peer its other end, when lsof says.
type sock struct {
	pid           int
	fd, key, peer string
}

// parseLsof reads `lsof -n -P -U` (with +E on Linux): COMMAND PID USER FD
// TYPE DEVICE SIZE/OFF NODE NAME. On macOS a Unix socket is named by its
// DEVICE, and NAME gives its peer as ->0x...; on Linux by its NODE, and +E
// gives its peer as ->INO=<node>.
func parseLsof(out, goos string) []sock {
	var socks []sock
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 8 || f[4] != "unix" {
			continue
		}
		pid, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		s := sock{pid: pid, fd: f[3], key: f[5]}
		if goos == "linux" {
			s.key = f[7]
		}
		for _, n := range f[6:] {
			if v, ok := strings.CutPrefix(n, "->"); ok {
				s.peer = strings.TrimPrefix(v, "INO=")
			}
		}
		socks = append(socks, s)
	}
	return socks
}

// qemuProc is one QEMU of a qemu build, as ps shows it: its role (relay or
// build, by its pid file's name), the build's work directory and, for a
// relay, the host port its claim port is forwarded from.
type qemuProc struct {
	pid           int
	role, workDir string
	claim         int
}

// parsePs reads `ps -A -ww -o pid=,args=` for the QEMUs of qemu builds.
func parsePs(out string) []qemuProc {
	var qs []qemuProc
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.HasPrefix(filepath.Base(f[1]), "qemu-system-") {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		q := qemuProc{pid: pid}
		for i, a := range f[2:] {
			if a == "-pidfile" && i+3 < len(f) {
				pf := f[i+3]
				q.role = strings.TrimSuffix(filepath.Base(pf), ".pid")
				q.workDir = filepath.Dir(pf)
			}
			if _, v, ok := strings.Cut(a, "hostfwd=tcp:127.0.0.1:"); ok {
				port, _, _ := strings.Cut(v, "-")
				q.claim, _ = strconv.Atoi(port)
			}
		}
		if strings.HasPrefix(filepath.Base(q.workDir), "warden-qemu-") {
			qs = append(qs, q)
		}
	}
	return qs
}

// linkFD is the descriptor each QEMU has its end of its build's link at.
const linkFD = "3"

// judgeHolders: each QEMU holds a Unix socket at linkFD that no other
// process holds, and the relay QEMU's and the build QEMU's of one work
// directory are each other's peers where lsof names peers.
func judgeHolders(socks []sock, qs []qemuProc) []string {
	holders := map[string][]int{}
	ends := map[int]sock{}
	for _, s := range socks {
		if !slices.Contains(holders[s.key], s.pid) {
			holders[s.key] = append(holders[s.key], s.pid)
		}
		if strings.TrimRight(s.fd, "urw") == linkFD {
			ends[s.pid] = s
		}
	}
	var bad []string
	for _, q := range qs {
		end, ok := ends[q.pid]
		if !ok {
			bad = append(bad, fmt.Sprintf("%s QEMU %d holds no Unix socket at fd %s",
				q.role, q.pid, linkFD))
			continue
		}
		if h := holders[end.key]; len(h) != 1 {
			bad = append(bad, fmt.Sprintf("%s QEMU %d's end %s is held by %v", q.role,
				q.pid, end.key, slices.Sorted(slices.Values(h))))
		}
		for _, o := range qs {
			other, ok := ends[o.pid]
			if !ok || o.workDir != q.workDir || o.pid == q.pid || end.peer == "" {
				continue
			}
			if end.peer != other.key {
				bad = append(bad, fmt.Sprintf("%s QEMU %d's end's peer is %s, "+
					"not its %s QEMU's %s", q.role, q.pid, end.peer, o.role,
					other.key))
			}
		}
	}
	return bad
}

// judgeQEMUs: the two builds run two QEMUs each, a relay and a build, each
// pair in its own work directory.
func judgeQEMUs(qs []qemuProc, builds int) []string {
	roles := map[string][]string{}
	for _, q := range qs {
		roles[q.workDir] = append(roles[q.workDir], q.role)
	}
	var bad []string
	if len(roles) != builds {
		bad = append(bad, fmt.Sprintf("QEMUs of %d work directories, not %d", len(roles),
			builds))
	}
	for _, dir := range sortedKeys(roles) {
		r := slices.Sorted(slices.Values(roles[dir]))
		if !slices.Equal(r, []string{"build", "relay"}) {
			bad = append(bad, fmt.Sprintf("%s has QEMUs %v, not a build and a relay",
				dir, r))
		}
	}
	return bad
}

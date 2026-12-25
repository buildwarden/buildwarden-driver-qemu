//go:build darwin || linux

package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// cmdEnv runs args with env added to the program's environment and keeps its
// command line, exit code and output as evidence. It returns the exit code
// (-1 when it could not start) and the output.
func (p *prog) cmdEnv(name string, env []string, args ...string) (int, string) {
	p.seq++
	c := exec.Command(args[0], args[1:]...)
	c.Env = append(os.Environ(), env...)
	out, err := c.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = -1
		out = append(out, []byte("\n"+err.Error())...)
	}
	ev := fmt.Sprintf("$ %s %s\nexit %d\n%s", strings.Join(env, " "),
		strings.Join(args, " "), code, out)
	_ = os.WriteFile(filepath.Join(p.out, fmt.Sprintf("%03d-%s.log", p.seq, name)),
		[]byte(ev), 0o644)
	return code, string(out)
}

// cmd runs args as cmdEnv does, with the program's environment.
func (p *prog) cmd(name string, args ...string) (int, string) {
	return p.cmdEnv(name, nil, args...)
}

// hostAddrs are every address the host holds, loopback included: IPv4,
// IPv6 as the relay would be asked for it, and IPv6 as a listener binds it
// (a link-local one with its zone); and the networks its interfaces are on.
func hostAddrs() (v4, v6, bind6 []string, nets []netip.Prefix) {
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if p, err := netip.ParsePrefix(ipn.String()); err == nil {
				nets = append(nets, p.Masked())
			}
			switch {
			case ipn.IP.To4() != nil:
				v4 = append(v4, ipn.IP.String())
			case ipn.IP.IsLinkLocalUnicast():
				v6 = append(v6, ipn.IP.String())
				bind6 = append(bind6, ipn.IP.String()+"%"+i.Name)
			default:
				v6 = append(v6, ipn.IP.String())
				bind6 = append(bind6, ipn.IP.String())
			}
		}
	}
	return v4, v6, bind6, nets
}

// router is the host's IPv4 default gateway.
func router() string {
	if runtime.GOOS == "linux" {
		out, _ := exec.Command("ip", "-4", "route", "show", "default").Output()
		f := strings.Fields(string(out))
		for i, w := range f {
			if w == "via" && i+1 < len(f) {
				return f[i+1]
			}
		}
		return ""
	}
	out, _ := exec.Command("route", "-n", "get", "default").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "gateway:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// qemuArch is the host's architecture as QEMU names its binaries.
func qemuArch() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}

// listeners hold ports, TCP and UDP, on every address the host holds, and
// keep what reaches them.
type listeners struct {
	mu   sync.Mutex
	hits []hit
	tcp  []net.Listener
	udp  []net.PacketConn
	// skipped are the addresses no port can be bound on (a tentative IPv6
	// address, say), with why.
	skipped []string
}

// listen binds a port on every address it can, trying ports until one is
// free on all of them, and returns it.
func (l *listeners) listen(addrs []string) (int, error) {
	var last error
	for try := 0; try < 20; try++ {
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		_, ps, _ := net.SplitHostPort(probe.Addr().String())
		probe.Close()
		port, _ := strconv.Atoi(ps)
		if last = l.bind(addrs, port); last == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no port free on every address: %w", last)
}

// bind binds port on each address; an address in use undoes it, for listen
// to try another port, and one that cannot be bound at all is skipped.
func (l *listeners) bind(addrs []string, port int) error {
	var tcp []net.Listener
	var udp []net.PacketConn
	var skipped []string
	for _, a := range addrs {
		hp := net.JoinHostPort(a, strconv.Itoa(port))
		t, err := net.Listen("tcp", hp)
		if err == nil {
			tcp = append(tcp, t)
			var u net.PacketConn
			if u, err = net.ListenPacket("udp", hp); err == nil {
				udp = append(udp, u)
			}
		}
		switch {
		case errors.Is(err, syscall.EADDRINUSE):
			closeAll(tcp, udp)
			return err
		case err != nil:
			skipped = append(skipped, a+": "+err.Error())
		}
	}
	for _, t := range tcp {
		go l.acceptTCP(t)
	}
	for _, u := range udp {
		go l.readUDP(u)
	}
	l.mu.Lock()
	l.tcp, l.udp = append(l.tcp, tcp...), append(l.udp, udp...)
	l.skipped = append(l.skipped, skipped...)
	l.mu.Unlock()
	return nil
}

func (l *listeners) add(h hit) {
	l.mu.Lock()
	l.hits = append(l.hits, h)
	l.mu.Unlock()
}

// acceptTCP answers every connection, so that a target the relay carries is
// told from one it refuses by more than the connection.
func (l *listeners) acceptTCP(t net.Listener) {
	for {
		c, err := t.Accept()
		if err != nil {
			return
		}
		l.add(hit{"tcp", c.LocalAddr().String(), c.RemoteAddr().String()})
		go answer(c)
	}
}

// answer reads one request and answers it with listenerStatus.
func answer(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	req, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}
	req.Body.Close()
	fmt.Fprintf(c, "HTTP/1.1 %d No Content\r\nConnection: close\r\n\r\n", listenerStatus)
}

func (l *listeners) readUDP(u net.PacketConn) {
	buf := make([]byte, 2048)
	for {
		_, from, err := u.ReadFrom(buf)
		if err != nil {
			return
		}
		l.add(hit{"udp", u.LocalAddr().String(), from.String()})
	}
}

// seen is what the listeners received so far.
func (l *listeners) seen() []hit {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]hit(nil), l.hits...)
}

func (l *listeners) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	closeAll(l.tcp, l.udp)
}

func closeAll(tcp []net.Listener, udp []net.PacketConn) {
	for _, t := range tcp {
		t.Close()
	}
	for _, u := range udp {
		u.Close()
	}
}

// ps is the qemu builds' QEMUs now, kept as evidence.
func (p *prog) ps(name string) []qemuProc {
	_, out := p.cmd(name, "ps", "-A", "-ww", "-o", "pid=,args=")
	return parsePs(out)
}

// lsof is every Unix socket the user's processes hold now, kept as
// evidence.
func (p *prog) lsof(name string) []sock {
	args := []string{"lsof", "-n", "-P", "-U"}
	if runtime.GOOS == "linux" {
		args = append(args, "+E")
	}
	_, out := p.cmd(name, args...)
	return parseLsof(out, runtime.GOOS)
}

// sockets are the Unix socket files under dirs.
func sockets(dirs []string) []string {
	var found []string
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.Type()&fs.ModeSocket != 0 {
				found = append(found, path)
			}
			return nil
		})
	}
	return found
}

// hashFile is a file's SHA-256, or why it has none.
func hashFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err.Error()
	}
	return hex.EncodeToString(h.Sum(nil))
}

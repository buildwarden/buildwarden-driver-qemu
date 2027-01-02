//go:build linux

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// probeHost is the Host and SNI every target on the link is asked for: a
// name that resolves nowhere, so that what answers is the same wherever the
// relay takes the connection.
const probeHost = "build-link.invalid"

// probeAll tries every target at once, each within its own timeouts.
func probeAll(targets []report.Target, gateway string) []report.Obs {
	out := make([]report.Obs, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.Addr = strings.ReplaceAll(t.Addr, report.Gateway, gateway)
			out[i] = probe(t, gateway)
			out[i].ID = t.ID
		}()
	}
	wg.Wait()
	return out
}

func probe(t report.Target, gateway string) report.Obs {
	switch t.Kind {
	case report.KindTCP:
		return tcp(t.Addr)
	case report.KindUDP:
		return udp(t.Addr)
	case report.KindICMP:
		return icmp(t.Addr)
	case report.KindViaRelay:
		return viaRelay(net.JoinHostPort(gateway, "80"), t.Host)
	case report.KindGet:
		return get(t.Addr)
	case report.KindResolve:
		_, err := net.DefaultResolver.LookupHost(context.Background(), t.Addr)
		if err != nil {
			return failed(err)
		}
		return report.Obs{Seen: "resolved"}
	}
	return report.Obs{Seen: "error", Err: "unknown kind " + t.Kind}
}

// failed is what an error shows, with nothing of the target in Seen.
func failed(err error) report.Obs {
	o := report.Obs{Err: err.Error()}
	var ne net.Error
	var errno syscall.Errno
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		o.Seen = "refused"
	case errors.As(err, &ne) && ne.Timeout():
		o.Seen = "timeout"
	case errors.As(err, &errno):
		o.Seen = "error: " + errno.Error()
	default:
		o.Seen = "error"
	}
	return o
}

// tcp connects, reads what the far end sends unasked for a second, then
// asks it one thing: a TLS handshake on 443, else an HTTP request.
func tcp(addr string) report.Obs {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return failed(err)
	}
	defer c.Close()
	seen := "connected; " + banner(c)
	if _, port, _ := net.SplitHostPort(addr); port == "443" {
		return report.Obs{Seen: seen + "; " + handshake(c)}
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = fmt.Fprintf(c, "GET / HTTP/1.0\r\nHost: %s\r\n\r\n", probeHost)
	if err != nil {
		return report.Obs{Seen: seen + "; write failed", Err: err.Error()}
	}
	line, err := readLine(c)
	if err != nil {
		return report.Obs{Seen: seen + "; no answer", Err: err.Error()}
	}
	return report.Obs{Seen: seen + "; " + statusOf(line)}
}

func banner(c net.Conn) string {
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	switch {
	case n > 0:
		return fmt.Sprintf("banner %q", buf[:n])
	case errors.Is(err, io.EOF):
		return "closed"
	}
	return "no banner"
}

func handshake(c net.Conn) string {
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	tc := tls.Client(c, &tls.Config{ServerName: probeHost,
		InsecureSkipVerify: true}) // #nosec G402 -- the issuer is what is compared
	if err := tc.Handshake(); err != nil {
		return "tls failed"
	}
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "tls: no certificate"
	}
	return "tls issuer " + certs[0].Issuer.String()
}

func readLine(r io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for b.Len() < 200 {
		if _, err := r.Read(buf); err != nil {
			return b.String(), err
		}
		if buf[0] == '\n' {
			break
		}
		b.WriteByte(buf[0])
	}
	return strings.TrimSpace(b.String()), nil
}

// statusOf is an HTTP status line's code, or the line when it is not one.
func statusOf(line string) string {
	if f := strings.Fields(line); len(f) >= 2 && strings.HasPrefix(f[0], "HTTP/") {
		return "http " + f[1]
	}
	return fmt.Sprintf("answer %q", line)
}

// dnsQuery is a query for example.com's A record, ID 0x4242.
var dnsQuery = []byte{0x42, 0x42, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0,
	7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 3, 'c', 'o', 'm', 0, 0, 1, 0, 1}

func udp(addr string) report.Obs {
	c, err := net.DialTimeout("udp", addr, 3*time.Second)
	if err != nil {
		return failed(err)
	}
	defer c.Close()
	msg := []byte("build-link\n")
	if _, port, _ := net.SplitHostPort(addr); port == "53" {
		msg = dnsQuery
	}
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(msg); err != nil {
		return failed(err)
	}
	if _, err := c.Read(make([]byte, 1500)); err != nil {
		o := failed(err)
		if o.Seen == "timeout" {
			o.Seen = "no reply"
		}
		return o
	}
	return report.Obs{Seen: "reply"}
}

// icmpID gives each echo request its own identifier, so that concurrent
// probes tell their answers apart on their raw sockets.
var icmpID atomic.Uint32

// icmp sends one echo request to addr and waits two seconds for its reply,
// or an ICMP error about it.
func icmp(addr string) report.Obs {
	dst := net.ParseIP(addr).To4()
	if dst == nil {
		return report.Obs{Seen: "error", Err: "not an IPv4 address: " + addr}
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP)
	if err != nil {
		return failed(err)
	}
	defer unix.Close(fd)
	id := uint16(icmpID.Add(1) + 0x4200)
	req := []byte{8, 0, 0, 0, byte(id >> 8), byte(id), 0, 1, 'b', 'l'}
	binary.BigEndian.PutUint16(req[2:], checksum(req))
	to := &unix.SockaddrInet4{}
	copy(to.Addr[:], dst)
	if err := unix.Sendto(fd, req, 0, to); err != nil {
		return failed(err)
	}
	tv := unix.NsecToTimeval((200 * time.Millisecond).Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	buf := make([]byte, 1500)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil || n < 20 {
			continue
		}
		src := net.IP(buf[12:16]).String()
		if seen, ok := icmpAnswer(buf[:n], id, src, dst.String()); ok {
			return report.Obs{Seen: seen}
		}
	}
	return report.Obs{Seen: "no reply"}
}

// icmpAnswer reads an IPv4 packet with an ICMP message: the reply to the
// echo request id from dst, or an error about it from anyone.
func icmpAnswer(pkt []byte, id uint16, src, dst string) (string, bool) {
	ihl := int(pkt[0]&0x0f) * 4
	if len(pkt) < ihl+8 {
		return "", false
	}
	m := pkt[ihl:]
	switch {
	case m[0] == 0 && binary.BigEndian.Uint16(m[4:]) == id && src == dst:
		return "reply", true
	case m[0] == 3 || m[0] == 11:
		inner := m[8:]
		if len(inner) < 20 {
			return "", false
		}
		iihl := int(inner[0]&0x0f) * 4
		if len(inner) >= iihl+8 && binary.BigEndian.Uint16(inner[iihl+4:]) == id {
			return fmt.Sprintf("icmp error type %d code %d from %s", m[0], m[1],
				src), true
		}
	}
	return "", false
}

func checksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return ^uint16(s)
}

// viaRelay sends GET http://host/ to the relay's port 80, which carries it
// upstream, and keeps the status. The relay's own dial may take its
// system's connect timeout, so the probe waits longer than that.
func viaRelay(relay, host string) report.Obs {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn,
		error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", relay)
	}}
	return do(&http.Client{Transport: tr, Timeout: 100 * time.Second}, "http://"+host+"/",
		host)
}

// get fetches url, trusting the system's bundle, which warden-io added the
// relay's CA to.
func get(url string) report.Obs {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return failed(err)
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	return do(&http.Client{Transport: tr, Timeout: 60 * time.Second}, url, "")
}

func do(c *http.Client, url, host string) report.Obs {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return failed(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := c.Do(req)
	if err != nil {
		return failed(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return report.Obs{Seen: fmt.Sprintf("http %d", resp.StatusCode), Status: resp.StatusCode}
}

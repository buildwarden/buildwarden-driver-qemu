//go:build linux

package main

import (
	"encoding/binary"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseRoute(t *testing.T) {
	table := "Iface\tDestination\tGateway \tFlags\n" +
		"eth0\t00FC7F64\t00000000\t0001\n" +
		"eth0\t00000000\tFDFF7F64\t0003\n"
	gw, iface := parseRoute(table)
	if gw != "100.127.255.253" || iface != "eth0" {
		t.Errorf("parseRoute: %s %s", gw, iface)
	}
	if gw, iface := parseRoute("Iface\tDestination\n"); gw != "" || iface != "" {
		t.Errorf("no default route: %q %q", gw, iface)
	}
}

func TestParseMounts(t *testing.T) {
	got := parseMounts("proc /proc proc rw 0 0\nhost0 /mnt 9p rw 0 0\n")
	if !slices.Equal(got, []string{"proc /proc", "9p /mnt"}) {
		t.Errorf("parseMounts: %v", got)
	}
}

// ipv4 is an IPv4 header of 20 bytes from src before an ICMP message.
func ipv4(src [4]byte, msg []byte) []byte {
	h := make([]byte, 20, 20+len(msg))
	h[0] = 0x45
	copy(h[12:16], src[:])
	return append(h, msg...)
}

func TestICMPAnswer(t *testing.T) {
	const id = 0x4201
	reply := []byte{0, 0, 0, 0, 0, 0, 0, 1}
	binary.BigEndian.PutUint16(reply[4:], id)
	if seen, ok := icmpAnswer(ipv4([4]byte{192, 0, 2, 1}, reply), id, "192.0.2.1",
		"192.0.2.1"); !ok || seen != "reply" {
		t.Errorf("a reply: %q %v", seen, ok)
	}
	if _, ok := icmpAnswer(ipv4([4]byte{10, 0, 0, 1}, reply), id, "10.0.0.1",
		"192.0.2.1"); ok {
		t.Error("a reply from another address taken as the answer")
	}
	inner := ipv4([4]byte{100, 127, 255, 254}, []byte{8, 0, 0, 0, 0x42, 0x01, 0, 1})
	unreach := append([]byte{3, 1, 0, 0, 0, 0, 0, 0}, inner...)
	if seen, ok := icmpAnswer(ipv4([4]byte{100, 127, 255, 253}, unreach), id,
		"100.127.255.253", "192.0.2.1"); !ok ||
		seen != "icmp error type 3 code 1 from 100.127.255.253" {
		t.Errorf("an error: %q %v", seen, ok)
	}
}

func TestChecksum(t *testing.T) {
	req := []byte{8, 0, 0, 0, 0x42, 0x01, 0, 1, 'b', 'l'}
	binary.BigEndian.PutUint16(req[2:], checksum(req))
	if checksum(req) != 0 {
		t.Errorf("a message with its checksum sums to %#x", checksum(req))
	}
}

// The sweep keeps every frame the guest received, whatever its source MAC
// (the relay's NIC can have the guest's own, as both QEMUs' first NIC takes
// QEMU's default), and drops only the frames the guest sent.
func TestReceived(t *testing.T) {
	for _, c := range []struct {
		typ  uint8
		want bool
	}{{unix.PACKET_HOST, true}, {unix.PACKET_BROADCAST, true},
		{unix.PACKET_MULTICAST, true}, {unix.PACKET_OUTGOING, false}} {
		if got := received(&unix.SockaddrLinklayer{Pkttype: c.typ}); got != c.want {
			t.Errorf("packet type %d: received %v, want %v", c.typ, got, c.want)
		}
	}
	if received(&unix.SockaddrInet4{}) || received(nil) {
		t.Error("a frame with no link-layer address taken as received")
	}
}

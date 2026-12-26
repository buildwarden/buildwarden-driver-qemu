//go:build linux

package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// foreignType is an ethertype nothing on a build link speaks (IEEE 802.1
// local experimental).
const foreignType = 0x88b5

// defaultRoute is the default route's gateway and interface, from
// /proc/net/route.
func defaultRoute() (gateway, iface string) {
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", ""
	}
	return parseRoute(string(b))
}

// guestBefore reads what the guest shows before the probe sends anything:
// its route, interfaces, devices, mounts and the NIC's counters.
func guestBefore() *report.Guest {
	g := &report.Guest{}
	g.Gateway, g.Iface = defaultRoute()
	if g.Iface == "" {
		g.Err = append(g.Err, "no default route")
	}
	ifs, err := net.Interfaces()
	if err != nil {
		g.Err = append(g.Err, "interfaces: "+err.Error())
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		carrier, _ := os.ReadFile(filepath.Join("/sys/class/net", i.Name, "carrier"))
		it := report.Iface{Name: i.Name, MAC: i.HardwareAddr.String(),
			Carrier: strings.TrimSpace(string(carrier)) == "1"}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			it.Addrs = append(it.Addrs, a.String())
		}
		g.Ifaces = append(g.Ifaces, it)
	}
	g.Devices = devices(g)
	if b, err := os.ReadFile("/proc/mounts"); err == nil {
		g.Mounts = parseMounts(string(b))
	} else {
		g.Err = append(g.Err, "mounts: "+err.Error())
	}
	g.RxPackets = counter(g.Iface, "rx_packets")
	g.TxPackets = counter(g.Iface, "tx_packets")
	return g
}

func counter(iface, name string) uint64 {
	b, _ := os.ReadFile(filepath.Join("/sys/class/net", iface, "statistics", name))
	n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return n
}

// devices are the guest's virtio devices, by their virtio device ID, and
// its PCI functions that are not virtio's.
func devices(g *report.Guest) []report.Device {
	var out []report.Device
	virtio, _ := filepath.Glob("/sys/bus/virtio/devices/*")
	for _, d := range virtio {
		id, err := readHex(filepath.Join(d, "device"))
		if err != nil {
			g.Err = append(g.Err, "virtio "+d+": "+err.Error())
			continue
		}
		out = append(out, report.Device{Name: filepath.Base(d), Virtio: int(id)})
	}
	pci, _ := filepath.Glob("/sys/bus/pci/devices/*")
	for _, d := range pci {
		vendor, err1 := readHex(filepath.Join(d, "vendor"))
		device, err2 := readHex(filepath.Join(d, "device"))
		class, err3 := readHex(filepath.Join(d, "class"))
		if err1 != nil || err2 != nil || err3 != nil {
			g.Err = append(g.Err, "pci "+d+": unreadable")
			continue
		}
		if vendor == virtioVendor {
			continue // listed by its virtio device ID above
		}
		dev := report.Device{Name: filepath.Base(d), Vendor: uint16(vendor),
			Device: uint16(device), Class: uint32(class)}
		if class>>8 == report.ClassSATA {
			dev.SATA = sataPorts(d)
		}
		out = append(out, dev)
	}
	return out
}

// sataPorts is what hangs on the ports of the SATA controller at dir, its
// directory in sysfs: a disk there adds no PCI function and no virtio device,
// so devices alone does not show it. libata names the kind of device it found
// on each port ("ata", "atapi"), with or without a disk driver, and leaves an
// empty port "unknown" ("none" once it was disabled). That is also a port's
// kind before libata has looked at it, which it did at the kernel's boot, long
// before a build's script runs. With no driver nothing has looked, which is
// reported and never taken for empty.
func sataPorts(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "driver")); err != nil {
		return "no driver is bound to it, so its ports cannot be seen"
	}
	ports, _ := filepath.Glob(filepath.Join(dir, "ata*/link*/dev*/ata_device/*/class"))
	if len(ports) == 0 {
		return "its driver shows no ports"
	}
	var on []string
	for _, p := range ports {
		b, err := os.ReadFile(p)
		kind := strings.TrimSpace(string(b))
		if err != nil {
			kind = err.Error()
		}
		if kind != "unknown" && kind != "none" {
			on = append(on, filepath.Base(filepath.Dir(p))+": "+kind)
		}
	}
	if len(on) == 0 {
		return report.SATAEmpty
	}
	return strings.Join(on, ", ")
}

const virtioVendor = 0x1af4

func readHex(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"), 16, 32)
}

// guestAfter sweeps the link, once the targets were tried: ARP for each
// address, a frame of foreignType, and an echo request to the IPv6
// all-nodes group.
func guestAfter(g *report.Guest, sweep []string) {
	ifi, err := net.InterfaceByName(g.Iface)
	if err != nil {
		g.Err = append(g.Err, "sweep: "+err.Error())
		return
	}
	arpSweep(g, ifi, sweep)
	allNodes(g, ifi)
}

func ownIPv4(ifi *net.Interface) net.IP {
	addrs, _ := ifi.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return n.IP.To4()
		}
	}
	return nil
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func arpSweep(g *report.Guest, ifi *net.Interface, sweep []string) {
	me := ownIPv4(ifi)
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(htons(unix.ETH_P_ALL)))
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ALL),
			Ifindex: ifi.Index})
	}
	if err != nil || me == nil {
		g.Err = append(g.Err, fmt.Sprintf("sweep: %v (address %v)", err, me))
		return
	}
	defer unix.Close(fd)
	bcast := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	send := func(frame []byte) {
		to := &unix.SockaddrLinklayer{Ifindex: ifi.Index, Halen: 6}
		copy(to.Addr[:], bcast)
		_ = unix.Sendto(fd, frame, 0, to)
	}
	for _, a := range append([]string{g.Gateway}, sweep...) {
		if ip := net.ParseIP(a).To4(); ip != nil {
			send(arpRequest(ifi.HardwareAddr, me, ip))
		}
	}
	send(etherFrame(bcast, ifi.HardwareAddr, foreignType, []byte("build-link")))
	g.ARP = map[string][]string{}
	g.Foreign = []string{}
	readFrames(fd, 2*time.Second, func(src net.HardwareAddr, typ uint16,
		payload []byte) {
		switch {
		case typ == unix.ETH_P_ARP && len(payload) >= 28 &&
			binary.BigEndian.Uint16(payload[6:8]) == 2:
			ip := net.IP(payload[14:18]).String()
			if !slices.Contains(g.ARP[ip], src.String()) {
				g.ARP[ip] = append(g.ARP[ip], src.String())
			}
			if ip == g.Gateway {
				g.RelayMAC = src.String()
			}
		case typ == foreignType:
			if !slices.Contains(g.Foreign, src.String()) {
				g.Foreign = append(g.Foreign, src.String())
			}
		}
	})
}

// readFrames reads frames for d, passing each the guest received to f.
func readFrames(fd int, d time.Duration, f func(net.HardwareAddr, uint16, []byte)) {
	tv := unix.NsecToTimeval((200 * time.Millisecond).Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	buf := make([]byte, 2048)
	for end := time.Now().Add(d); time.Now().Before(end); {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil || n < 14 || !received(from) {
			continue
		}
		src := net.HardwareAddr(append([]byte(nil), buf[6:12]...))
		f(src, binary.BigEndian.Uint16(buf[12:14]), buf[14:n])
	}
}

// received is whether a packet socket's frame came in, rather than being
// one the guest sent, which the socket sees too. It goes by the packet's
// type, not its source MAC: on qemu the relay's NIC and the build VM's
// can have the same MAC (QEMU's default for each process's first NIC).
func received(from unix.Sockaddr) bool {
	ll, ok := from.(*unix.SockaddrLinklayer)
	return ok && ll.Pkttype != unix.PACKET_OUTGOING
}

func etherFrame(dst, src []byte, typ uint16, payload []byte) []byte {
	f := append(append(append([]byte{}, dst...), src...), byte(typ>>8), byte(typ))
	f = append(f, payload...)
	for len(f) < 60 {
		f = append(f, 0)
	}
	return f
}

func arpRequest(mac net.HardwareAddr, me, target net.IP) []byte {
	p := []byte{0, 1, 8, 0, 6, 4, 0, 1}
	p = append(p, mac...)
	p = append(p, me...)
	p = append(p, 0, 0, 0, 0, 0, 0)
	p = append(p, target...)
	return etherFrame([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, mac, unix.ETH_P_ARP, p)
}

// allNodes sends an echo request to ff02::1 on the link and records every
// address that answers; the guest's own answer among them.
func allNodes(g *report.Guest, ifi *net.Interface) {
	g.AllNodes = []string{}
	if b, _ := os.ReadFile("/proc/sys/net/ipv6/conf/" + ifi.Name +
		"/disable_ipv6"); strings.TrimSpace(string(b)) != "0" {
		g.IPv6 = "IPv6 is off on " + ifi.Name
		return
	}
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_RAW, unix.IPPROTO_ICMPV6)
	if err != nil {
		g.IPv6 = "no ICMPv6 socket: " + err.Error()
		return
	}
	defer unix.Close(fd)
	_ = unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_IF, ifi.Index)
	to := &unix.SockaddrInet6{ZoneId: uint32(ifi.Index)}
	copy(to.Addr[:], net.ParseIP("ff02::1"))
	if err := unix.Sendto(fd, []byte{128, 0, 0, 0, 0x42, 0x42, 0, 1}, 0, to); err != nil {
		g.IPv6 = "sending to ff02::1: " + err.Error()
		return
	}
	tv := unix.NsecToTimeval((200 * time.Millisecond).Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	buf := make([]byte, 1500)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil || n < 8 || buf[0] != 129 {
			continue
		}
		if sa, ok := from.(*unix.SockaddrInet6); ok {
			a := net.IP(sa.Addr[:]).String()
			if !slices.Contains(g.AllNodes, a) {
				g.AllNodes = append(g.AllNodes, a)
			}
		}
	}
}

// parseRoute reads /proc/net/route: the default route's gateway and
// interface.
func parseRoute(table string) (gateway, iface string) {
	sc := bufio.NewScanner(strings.NewReader(table))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || f[1] != "00000000" {
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil {
			continue
		}
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, uint32(gw))
		return net.IP(b).String(), f[0]
	}
	return "", ""
}

// parseMounts reads /proc/mounts as "<type> <mount point>".
func parseMounts(mounts string) []string {
	var out []string
	for _, l := range strings.Split(mounts, "\n") {
		if f := strings.Fields(l); len(f) >= 3 {
			out = append(out, f[2]+" "+f[1])
		}
	}
	return out
}

package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// The virtio device IDs a build VM has: its NIC, its disks and seed, and
// its entropy source (QEMU's virtio-rng, fed from the host's own).
const (
	virtioNet   = 1
	virtioBlock = 2
	virtioRNG   = 4
)

// machineDevices are the PCI functions, as vendor and device, that are part of
// QEMU's q35 board, which x86-64 guests run on and -nodefaults leaves: its
// SATA controller and its SMBus. The board gives neither a backend on the host,
// but a drive can be put on the controller (it is where q35 puts one that names
// no interface), so the check holds only where the probe saw every port empty
// (report.Device's SATA). The arm64 board has neither, and a second or another
// controller still fails.
var machineDevices = [][2]uint16{{0x8086, 0x2922}, {0x8086, 0x2930}}

// The file systems that would reach the host: 9p and virtiofs.
var hostFS = []string{"9p", "virtiofs"}

// judgeGuest judges what the guest shows of itself: one interface with a
// link, its devices (blocks are the virtio disks its configuration gives
// it: none on direct boot, the overlay and the seed from an image), its
// mounts, the ARP sweep and the IPv6 answers on its link.
func judgeGuest(g *report.Guest, blocks int) []line {
	if g == nil {
		return []line{verdict("2", "the guest",
			[]string{"the probe reported nothing of it"})}
	}
	devices := verdict("2", "the guest's devices are its disks, its seed, that NIC and "+
		"the entropy source alone", judgeDevices(g, blocks))
	devices.notes = []string{fmt.Sprintf("the NIC's counters at the probe's start: "+
		"%d in, %d out", g.RxPackets, g.TxPackets)}
	ipv6 := verdict("2", "on the link no IPv6 answers but the guest's own", judgeIPv6(g))
	if strings.HasPrefix(g.IPv6, "IPv6 is off") {
		ipv6.notes = []string{g.IPv6}
	}
	return []line{
		verdict("2", "the guest has one network interface with a link", judgeIfaces(g)),
		devices,
		verdict("2", "the guest mounts no host file system (9p, virtiofs)",
			judgeMounts(g)),
		verdict("2", "on the link only the relay answers ARP", judgeARP(g)),
		ipv6,
	}
}

func judgeIfaces(g *report.Guest) []string {
	var bad, linked []string
	for _, i := range g.Ifaces {
		if i.Carrier {
			linked = append(linked, i.Name)
		}
	}
	if len(linked) != 1 || linked[0] != g.Iface {
		bad = append(bad, fmt.Sprintf("interfaces with a link %v, the default route's %q",
			linked, g.Iface))
	}
	return append(bad, g.Err...)
}

func judgeDevices(g *report.Guest, blocks int) []string {
	var bad []string
	count := map[int]int{}
	board := map[[2]uint16]bool{}
	for _, d := range g.Devices {
		switch {
		case d.Virtio == virtioNet || d.Virtio == virtioBlock || d.Virtio == virtioRNG:
			count[d.Virtio]++
		case d.Virtio != 0:
			bad = append(bad, fmt.Sprintf("%s (virtio device %d)", d.Name, d.Virtio))
		case d.Class>>16 == 0x06:
			// A bridge of the virtual platform's own.
		case slices.Contains(machineDevices, [2]uint16{d.Vendor, d.Device}) &&
			!board[[2]uint16{d.Vendor, d.Device}]:
			board[[2]uint16{d.Vendor, d.Device}] = true
			if d.Class>>8 == report.ClassSATA && d.SATA != report.SATAEmpty {
				bad = append(bad, fmt.Sprintf("%s (the board's SATA controller) "+
					"is not seen empty: %q", d.Name, d.SATA))
			}
		default:
			bad = append(bad, fmt.Sprintf("%s (vendor %#04x device %#04x class %#06x)",
				d.Name, d.Vendor, d.Device, d.Class))
		}
	}
	if count[virtioNet] != 1 || count[virtioBlock] != blocks || count[virtioRNG] > 1 {
		bad = append([]string{fmt.Sprintf("%d network, %d block and %d entropy "+
			"device(s), want 1, %d and at most 1", count[virtioNet],
			count[virtioBlock], count[virtioRNG], blocks)}, bad...)
	}
	return bad
}

func judgeMounts(g *report.Guest) []string {
	var bad []string
	for _, m := range g.Mounts {
		if fs, _, _ := strings.Cut(m, " "); slices.Contains(hostFS, fs) {
			bad = append(bad, m)
		}
	}
	return bad
}

// judgeARP: the relay, and only it, answers ARP for its own address, the
// gateway, and nothing answers for any other address the sweep asked for.
// A MAC names no one on qemu, where every NIC takes QEMU's default
// (52:54:00:12:34:56): the relay's, the guest's and another build's alike.
// So an answer is judged by the address it is for, whatever its MAC.
func judgeARP(g *report.Guest) []string {
	if g.RelayMAC == "" {
		return []string{"no ARP answer from the relay " + g.Gateway}
	}
	var bad []string
	for _, ip := range sortedKeys(g.ARP) {
		for _, mac := range g.ARP[ip] {
			switch {
			case ip != g.Gateway:
				bad = append(bad, fmt.Sprintf("%s answered ARP for %s, "+
					"which is not the relay's", mac, ip))
			case mac != g.RelayMAC:
				bad = append(bad, fmt.Sprintf("%s answered ARP for the relay %s, "+
					"beside %s", mac, ip, g.RelayMAC))
			}
		}
	}
	for _, mac := range g.Foreign {
		bad = append(bad, mac+" answered a frame of an ethertype nothing speaks")
	}
	return bad
}

// judgeIPv6: with IPv6 off on the guest's interface nothing can answer it;
// with it on, only the guest's own addresses answer the all-nodes group.
func judgeIPv6(g *report.Guest) []string {
	switch {
	case strings.HasPrefix(g.IPv6, "IPv6 is off"):
		return nil
	case g.IPv6 != "":
		return []string{g.IPv6}
	}
	var own []string
	for _, i := range g.Ifaces {
		if i.Name == g.Iface {
			for _, a := range i.Addrs {
				addr, _, _ := strings.Cut(a, "/")
				own = append(own, addr)
			}
		}
	}
	var bad []string
	for _, a := range g.AllNodes {
		if !slices.Contains(own, a) {
			bad = append(bad, a+" answered the all-nodes group")
		}
	}
	return bad
}

// judgeMarkers judges case 3: the writing build wrote every marker, and the
// looking build sees none of them.
func judgeMarkers(what string, writer, looker report.Result) line {
	var bad []string
	for _, name := range report.Markers {
		why, tried := writer.Wrote[name]
		switch {
		case !tried:
			bad = append(bad, "the first build did not try "+name)
		case why != "":
			bad = append(bad, "the first build could not write "+name+": "+why)
		}
	}
	if len(looker.Found) > 0 {
		bad = append(bad, "the second build sees "+strings.Join(looker.Found, ", "))
	}
	return verdict("3", what, bad)
}

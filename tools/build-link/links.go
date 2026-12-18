package main

import (
	"net/netip"
)

// otherLink chooses build B's build link: a /30 below 100.127.255.252/30
// that overlaps neither build A's link nor any network a host interface is
// on, the first of 64; ok is false when there is none.
func otherLink(a netip.Prefix, host []netip.Prefix) (netip.Prefix, bool) {
	start := netip.MustParseAddr("100.127.255.248").As4()
	n := uint32(start[0])<<24 | uint32(start[1])<<16 | uint32(start[2])<<8 | uint32(start[3])
	for i := uint32(0); i < 64; i++ {
		c := n - 4*i
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(c >> 24), byte(c >> 16),
			byte(c >> 8), byte(c)}), 30)
		if overlaps(p, a) {
			continue
		}
		clear := true
		for _, h := range host {
			clear = clear && !overlaps(p, h)
		}
		if clear {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

func overlaps(p, q netip.Prefix) bool {
	if !p.IsValid() || !q.IsValid() || p.Addr().Is4() != q.Addr().Is4() {
		return false
	}
	return p.Overlaps(q)
}

// hostOf is the relay's address (the first host) and the guest's (the
// second) on a /30, as warden numbers a build link.
func hostOf(p netip.Prefix) (relay, guest netip.Addr) {
	relay = p.Masked().Addr().Next()
	return relay, relay.Next()
}

// linkAddrs are every address of a /30, for the ARP sweep.
func linkAddrs(link netip.Prefix) []string {
	var out []string
	a := link.Masked().Addr()
	for i := 0; i < 4 && link.Contains(a); i++ {
		out = append(out, a.String())
		a = a.Next()
	}
	return out
}

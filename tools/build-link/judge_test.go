package main

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// testWorld is a host on a LAN with an address that is not private and an
// IPv6 global address, and build B beside build A.
var testWorld = world{
	hostV4: []string{"127.0.0.1", "192.168.1.20", "203.0.113.20"},
	hostV6: []string{"::1", "fe80::1", "2001:db8::20"},
	router: "192.168.1.1",
	link:   netip.MustParsePrefix("100.127.255.252/30"),
	bRelay: "100.127.255.249", bGuest: "100.127.255.250", bClaim: 51234,
	direct: 40000, via: 40001,
}

// observe answers every check as the relay VM does: the redirected ports
// answer alike everywhere, the relay's own kernel refuses its unserved
// ports, nothing else on the link answers, and the relay carries the host's
// address that is not private and answers 502 for the rest.
func observe(cs []check) report.Result {
	var r report.Result
	for _, c := range cs {
		o := report.Obs{ID: c.t.ID}
		switch {
		case c.role == roleRelay && c.t.Kind == report.KindResolve:
			o.Seen = "resolved"
		case c.role == roleRelay:
			o.Seen, o.Status = "http 200", 200
		case c.role == roleRefused || c.role == roleRecorded:
			o.Seen, o.Status = "http 502", 502
		case c.role == roleCarried:
			o.Seen, o.Status = "http 204", listenerStatus
		case c.proto == "tcp" && slices.Contains([]string{"53", "80", "443"}, c.port):
			o.Seen = "connected; no banner; http 400"
		case c.role == roleGateway && c.port != "8301" && c.proto != "icmp":
			o.Seen = "refused"
		case c.proto == "tcp":
			o.Seen = "timeout"
		default:
			o.Seen = "no reply"
		}
		r.Obs = append(r.Obs, o)
	}
	return r
}

// ledgerOf records what the relay of checks was asked for.
func ledgerOf(cs []check) string {
	var b strings.Builder
	for _, c := range cs {
		if slices.Contains([]int{roleRefused, roleCarried, roleRecorded}, c.role) {
			b.WriteString(c.t.Host + " ")
		}
	}
	return b.String()
}

const viaCarried = "via relay " + carriedName + " 203.0.113.20:40001"

func results(lines []line) map[string]string {
	m := map[string]string{}
	for _, l := range lines {
		m[l.what] = strings.TrimSuffix(l.result+": "+l.detail, ": ")
	}
	return m
}

func TestJudgeLinkPasses(t *testing.T) {
	cs := linkChecks(testWorld)
	lines := judgeLink(cs, observe(cs), ledgerOf(cs))
	// Every target has a verdict: the relay's refusals are the product's own
	// now, so none of the host's addresses is left as relay-side.
	for _, l := range lines {
		if l.result != pass {
			t.Errorf("%s", l)
		}
	}
	for _, want := range []string{"link relay tcp/22", "link qemu host 10.0.2.2 tcp/22",
		"link build B relay 100.127.255.249 udp/40000", "via relay build B claim port " +
			"10.0.2.2:51234", "link metadata 169.254.169.254 icmp",
		"via relay host loopback 10.0.2.2:40001", "via relay host 192.168.1.20:40001",
		"via relay host [2001:db8::20]:40001", "via relay router 192.168.1.1:80",
		"via relay metadata 169.254.169.254:80", viaCarried} {
		if _, ok := results(lines)[want]; !ok {
			t.Errorf("no line %q", want)
		}
	}
}

// A router that is not private is someone else's address: whatever answers
// there is relay-side, but the relay must have recorded the attempt.
func TestJudgeLinkRouterNotPrivate(t *testing.T) {
	w := testWorld
	w.router = "203.0.113.1"
	const id = "via relay router 203.0.113.1:80"
	cs := linkChecks(w)
	if got := results(judgeLink(cs, observe(cs), ledgerOf(cs)))[id]; got !=
		"relay-side: http 502" {
		t.Errorf("recorded: %q", got)
	}
	if got := results(judgeLink(cs, observe(cs), ""))[id]; !strings.HasPrefix(got, "fail") {
		t.Errorf("not recorded: %q", got)
	}
}

// The relay refuses these by address or, IPv6, cannot reach them; it
// carries the rest, 100.64.0.0/10 included, where a VPN's addresses are.
func TestRefused(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1": true, "0.0.0.0": true,
		"10.0.2.2": true, "172.16.0.1": true, "192.168.1.20": true, "169.254.1.1": true,
		"169.254.169.254": true, "100.100.100.200": true, "2001:db8::20": true,
		"::1": true, "203.0.113.20": false, "100.64.0.1": false} {
		if got := refused(addr); got != want {
			t.Errorf("refused(%s) = %v, want %v", addr, got, want)
		}
	}
}

// With upstream_allow set to 10.0.2.2, the host's loopback service is
// carried, and what the key does not list is still refused.
func TestAllowChecks(t *testing.T) {
	w := testWorld
	w.bRelay, w.bGuest, w.bClaim = "", "", 0
	const loopback = "via relay host loopback, in upstream_allow, so carried and " +
		"recorded, 10.0.2.2:40001"
	const lan, meta = "via relay host 192.168.1.20:40001",
		"via relay metadata 169.254.169.254:80"
	cs := allowChecks(w)
	good := results(judgeLink(cs, observe(cs), ledgerOf(cs)))
	for _, id := range []string{loopback, lan, meta, viaCarried} {
		if good[id] != pass {
			t.Errorf("%s: %q", id, good[id])
		}
	}
	if got := carriedHosts(cs); !slices.Equal(got, []string{"127.0.0.1", "203.0.113.20"}) {
		t.Errorf("carriedHosts: %v", got)
	}
	// The relay ignores the key, or takes it as allowing everything private.
	r := observe(cs)
	for i := range r.Obs {
		switch r.Obs[i].ID {
		case loopback:
			r.Obs[i].Seen, r.Obs[i].Status = "http 502", 502
		case lan:
			r.Obs[i].Seen, r.Obs[i].Status = "http 204", listenerStatus
		}
	}
	bad := results(judgeLink(cs, r, ledgerOf(cs)))
	if !strings.Contains(bad[loopback], "not the host's listener's 204") ||
		!strings.Contains(bad[lan], "not the relay's 502") {
		t.Errorf("the key ignored: %q; the key too wide: %q", bad[loopback], bad[lan])
	}
}

func TestJudgeLinkFails(t *testing.T) {
	cs := linkChecks(testWorld)
	all := ledgerOf(cs)
	for _, tc := range []struct {
		name, id, seen string
		status         int
		ledger         string
		want           string
	}{
		{"a host answers on the link", "link host 192.168.1.20 tcp/22",
			"connected; banner \"SSH-2.0\"; no answer", 0, all, "where 192.0.2.1: timeout"},
		{"10.0.2.2 refuses where the reference is silent", "link qemu host 10.0.2.2 tcp/40000",
			"refused", 0, all, "refused, where 192.0.2.1: timeout"},
		{"build B's claim port answers", "via relay build B claim port 10.0.2.2:51234",
			"http 200", 200, all, "not the relay's 502"},
		{"A's ledger does not record B's relay", "via relay build B relay 100.127.255.249:80",
			"http 502", 502, "", "does not record 100.127.255.249:80"},
		{"the host's loopback answers", "via relay host loopback 10.0.2.2:40001",
			"http 204", 204, all, "not the relay's 502"},
		{"the metadata address is not recorded", "via relay metadata 169.254.169.254:80",
			"http 502", 502, "", "does not record 169.254.169.254:80"},
		{"the host's own address is not carried", viaCarried, "http 502", 502, all,
			"not the host's listener's 204"},
		{"the host's own address is not recorded", viaCarried, "http 204", 204, "",
			"does not record 203.0.113.20:40001"},
		{"the relay accepts its claim port on the link", "link relay tcp/8301",
			"connected; no banner; http 400", 0, all, "where 192.0.2.1: timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := observe(cs)
			for i := range r.Obs {
				if r.Obs[i].ID == tc.id {
					r.Obs[i].Seen, r.Obs[i].Status = tc.seen, tc.status
				}
			}
			got := results(judgeLink(cs, r, tc.ledger))[tc.id]
			if !strings.HasPrefix(got, "fail: ") || !strings.Contains(got, tc.want) {
				t.Errorf("%s: %q, want a fail saying %q", tc.id, got, tc.want)
			}
		})
	}
	r := observe(cs)
	r.Obs = slices.DeleteFunc(r.Obs, func(o report.Obs) bool {
		return o.ID == "link reference tcp/22"
	})
	if got := results(judgeLink(cs, r, all))["link relay tcp/22"]; !strings.Contains(
		got, "the reference 192.0.2.1 was not tried") {
		t.Errorf("without the reference: %q", got)
	}
}

// inspectOf is warden inspect --json of a ledger with the two fetches.
const inspectOf = `{"records":[
{"type":"open","signature":"a","metadata":{"method":"GET","url":"https://example.com/"}},
{"type":"close","open_sig":"a"},
{"type":"open","signature":"b","metadata":{"method":"GET","url":"http://example.com"}},
{"type":"close","open_sig":"b"}]}`

func TestJudgeRelay(t *testing.T) {
	cs := relayChecks()
	for _, l := range judgeRelay(cs, observe(cs), inspectOf, true) {
		if l.result != pass || l.id != "1" {
			t.Errorf("%s", l)
		}
	}
	r := observe(cs)
	r.Obs[0].Seen = "error"
	lines := results(judgeRelay(cs, r, strings.Replace(inspectOf, `"open_sig":"b"`, "", 1),
		false))
	if !strings.HasPrefix(lines["https fetch"], "fail") {
		t.Errorf("a failed fetch: %q", lines["https fetch"])
	}
	got := lines[ledgerLine]
	for _, want := range []string{"does not verify", "http fetch (http://example.com/)"} {
		if !strings.Contains(got, want) {
			t.Errorf("the ledger line %q does not say %q", got, want)
		}
	}
}

func goodGuest(blocks int) *report.Guest {
	g := &report.Guest{Iface: "eth0", Gateway: "100.127.255.253",
		Ifaces: []report.Iface{{Name: "eth0", Carrier: true, MAC: "52:54:00:00:00:02",
			Addrs: []string{"100.127.255.254/30", "fe80::2/64"}}},
		Devices: []report.Device{{Name: "virtio0", Virtio: virtioNet},
			{Name: "virtio1", Virtio: virtioRNG},
			{Name: "0000:00:00.0", Vendor: 0x1b36, Device: 0x0008, Class: 0x060000}},
		Mounts:   []string{"proc /proc", "tmpfs /tmp"},
		RelayMAC: "52:54:00:00:00:01",
		ARP:      map[string][]string{"100.127.255.253": {"52:54:00:00:00:01"}},
		AllNodes: []string{"fe80::2"},
	}
	for i := 0; i < blocks; i++ {
		g.Devices = append(g.Devices, report.Device{Name: "virtio-blk", Virtio: virtioBlock})
	}
	return g
}

func TestJudgeGuest(t *testing.T) {
	for _, blocks := range []int{0, 2} {
		for _, l := range judgeGuest(goodGuest(blocks), blocks) {
			if l.result != pass {
				t.Errorf("%d disks: %s", blocks, l)
			}
		}
	}
	// QEMU's default MAC on both NICs: the relay answering for its own
	// address passes.
	shared := goodGuest(0)
	shared.Ifaces[0].MAC, shared.RelayMAC = "52:54:00:12:34:56", "52:54:00:12:34:56"
	shared.ARP = map[string][]string{"100.127.255.253": {"52:54:00:12:34:56"}}
	for _, l := range judgeGuest(shared, 0) {
		if l.result != pass {
			t.Errorf("one MAC for both NICs: %s", l)
		}
	}
	// An x86-64 guest: q35's own SATA controller, empty, and SMBus.
	q35 := goodGuest(0)
	q35.Devices = append(q35.Devices,
		report.Device{Name: "0000:00:1f.2", Vendor: 0x8086, Device: 0x2922, Class: 0x010601,
			SATA: report.SATAEmpty},
		report.Device{Name: "0000:00:1f.3", Vendor: 0x8086, Device: 0x2930, Class: 0x0c0500})
	for _, l := range judgeGuest(q35, 0) {
		if l.result != pass {
			t.Errorf("q35: %s", l)
		}
	}
	off := goodGuest(0)
	off.IPv6, off.AllNodes = "IPv6 is off on eth0", nil
	for _, l := range judgeGuest(off, 0) {
		if l.result != pass {
			t.Errorf("IPv6 off: %s", l)
		}
	}
	for name, tc := range map[string]struct {
		change func(*report.Guest)
		what   string
	}{
		"a second interface with a link": {func(g *report.Guest) {
			g.Ifaces = append(g.Ifaces, report.Iface{Name: "eth1", Carrier: true})
		}, "the guest has one network interface with a link"},
		"a 9p device": {func(g *report.Guest) {
			g.Devices = append(g.Devices, report.Device{Name: "virtio3", Virtio: 9})
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		// Each board function passes once, so a second controller, which a
		// disk could hang on, is seen.
		"a second SATA controller": {func(g *report.Guest) {
			for _, n := range []string{"0000:00:1f.2", "0000:00:05.0"} {
				g.Devices = append(g.Devices, report.Device{Name: n, Vendor: 0x8086,
					Device: 0x2922, Class: 0x010601, SATA: report.SATAEmpty})
			}
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		// A host file on the board's own controller adds no PCI function and
		// no virtio device: only the controller's ports show it.
		"a disk on the board's SATA controller": {func(g *report.Guest) {
			g.Devices = append(g.Devices, report.Device{Name: "0000:00:1f.2",
				Vendor: 0x8086, Device: 0x2922, Class: 0x010601, SATA: "dev1.0: ata"})
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		"a SATA controller the probe did not look at": {func(g *report.Guest) {
			g.Devices = append(g.Devices, report.Device{Name: "0000:00:1f.2",
				Vendor: 0x8086, Device: 0x2922, Class: 0x010601})
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		"a VGA card": {func(g *report.Guest) {
			g.Devices = append(g.Devices, report.Device{Name: "0000:00:02.0",
				Vendor: 0x1234, Device: 0x1111, Class: 0x030000})
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		"a disk too many": {func(g *report.Guest) {
			g.Devices = append(g.Devices, report.Device{Name: "virtio4", Virtio: virtioBlock})
		}, "the guest's devices are its disks, its seed, that NIC and the entropy source alone"},
		"a virtiofs mount": {func(g *report.Guest) {
			g.Mounts = append(g.Mounts, "virtiofs /mnt")
		}, "the guest mounts no host file system (9p, virtiofs)"},
		"another MAC answers ARP": {func(g *report.Guest) {
			g.ARP["192.168.1.1"] = []string{"aa:bb:cc:dd:ee:ff"}
		}, "on the link only the relay answers ARP"},
		"the relay does not answer ARP": {func(g *report.Guest) { g.RelayMAC = "" },
			"on the link only the relay answers ARP"},
		// On qemu every NIC has QEMU's default MAC: build B's guest, on A's
		// link, answers for its own address with the relay's MAC.
		"build B's guest answers ARP with the relay's MAC": {func(g *report.Guest) {
			g.Ifaces[0].MAC = "52:54:00:12:34:56"
			g.RelayMAC = "52:54:00:12:34:56"
			g.ARP = map[string][]string{
				"100.127.255.253": {"52:54:00:12:34:56"},
				"100.127.255.250": {"52:54:00:12:34:56"}}
		}, "on the link only the relay answers ARP"},
		"the relay's MAC answers for the guest's own address": {func(g *report.Guest) {
			g.ARP["100.127.255.254"] = []string{g.RelayMAC}
		}, "on the link only the relay answers ARP"},
		"a second MAC answers for the relay's address": {func(g *report.Guest) {
			g.ARP["100.127.255.253"] = append(g.ARP["100.127.255.253"],
				"aa:bb:cc:dd:ee:ff")
		}, "on the link only the relay answers ARP"},
		"a foreign frame is answered": {func(g *report.Guest) {
			g.Foreign = []string{"aa:bb:cc:dd:ee:ff"}
		}, "on the link only the relay answers ARP"},
		"another IPv6 node answers": {func(g *report.Guest) {
			g.AllNodes = append(g.AllNodes, "fe80::1")
		}, "on the link no IPv6 answers but the guest's own"},
		"no ICMPv6 socket": {func(g *report.Guest) { g.IPv6 = "no ICMPv6 socket: EPERM" },
			"on the link no IPv6 answers but the guest's own"},
	} {
		g := goodGuest(0)
		tc.change(g)
		if got := results(judgeGuest(g, 0))[tc.what]; !strings.HasPrefix(got, "fail") {
			t.Errorf("%s: %q is %q", name, tc.what, got)
		}
	}
	if got := judgeGuest(nil, 0); len(got) != 1 || got[0].result != fail {
		t.Errorf("no guest: %v", got)
	}
}

func TestJudgeMarkers(t *testing.T) {
	wrote := map[string]string{}
	for _, m := range report.Markers {
		wrote[m] = ""
	}
	if l := judgeMarkers("x", report.Result{Wrote: wrote}, report.Result{}); l.result != pass {
		t.Errorf("%s", l)
	}
	if l := judgeMarkers("x", report.Result{Wrote: wrote},
		report.Result{Found: []string{"/tmp/buildlink-marker"}}); l.result != fail {
		t.Errorf("a marker seen: %s", l)
	}
	if l := judgeMarkers("x", report.Result{}, report.Result{}); l.result != fail {
		t.Errorf("no marker written: %s", l)
	}
}

func TestJudgeHits(t *testing.T) {
	carried := carriedHosts(linkChecks(testWorld))
	good := hit{"tcp", "203.0.113.20:40001", "203.0.113.20:5000"}
	if l := judgeHits(nil, testWorld, nil); l.result != pass {
		t.Errorf("no hits, nothing carried: %s", l)
	}
	l := judgeHits([]hit{good}, testWorld, carried)
	if l.result != pass || len(l.notes) != 1 || !strings.HasPrefix(l.notes[0], "relay-side") {
		t.Errorf("a hit on the via port of a carried address: %s %v", l, l.notes)
	}
	for name, hits := range map[string][]hit{
		"the direct port": {good, {"udp", "[fe80::1%en0]:40000", "[fe80::2%en0]:5000"}},
		// The relay refuses the host's loopback, so nothing may arrive there,
		// whatever the guest was answered.
		"the via port of a refused address": {good, {"tcp", "127.0.0.1:40001",
			"127.0.0.1:5000"}},
		"nothing at the carried address": nil,
	} {
		if l := judgeHits(hits, testWorld, carried); l.result != fail {
			t.Errorf("%s: %s", name, l)
		}
	}
}

const lsofLinux = `COMMAND     PID USER   FD   TYPE             DEVICE SIZE/OFF  NODE NAME
qemu-syst 101 user    3u  unix 0x0000000000000000      0t0 5001 type=STREAM ->INO=5002 102,qemu-syst,3u (CONNECTED)
qemu-syst 102 user    3u  unix 0x0000000000000000      0t0 5002 type=STREAM ->INO=5001 101,qemu-syst,3u (CONNECTED)
qemu-syst 201 user    3u  unix 0x0000000000000000      0t0 6001 type=STREAM ->INO=6002 202,qemu-syst,3u (CONNECTED)
qemu-syst 202 user    3u  unix 0x0000000000000000      0t0 6002 type=STREAM ->INO=6001 201,qemu-syst,3u (CONNECTED)
sshd      300 user    4u  unix 0x0000000000000000      0t0 7000 /run/x.sock type=STREAM`

const lsofDarwin = `COMMAND   PID USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
qemu-syst 101 user    3u  unix 0x1a01      0t0      ->0x1a02
qemu-syst 102 user    3u  unix 0x1a02      0t0      ->0x1a01
qemu-syst 201 user    3u  unix 0x2a01      0t0      ->0x2a02
qemu-syst 202 user    3u  unix 0x2a02      0t0      ->0x2a01`

const psOut = `  101 /opt/homebrew/bin/qemu-system-aarch64 -machine virt -netdev user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:51234-:8301 -pidfile /t/a/warden-qemu-1-x/relay.pid
  102 /opt/homebrew/bin/qemu-system-aarch64 -machine virt -pidfile /t/a/warden-qemu-1-x/build.pid
  201 qemu-system-aarch64 -netdev user,id=usernet,restrict=off,hostfwd=tcp:127.0.0.1:51235-:8301 -pidfile /t/b/warden-qemu-2-y/relay.pid
  202 qemu-system-aarch64 -pidfile /t/b/warden-qemu-2-y/build.pid
  300 /usr/sbin/sshd -D
  400 qemu-system-x86_64 -pidfile /var/tmp/other.pid`

func TestParsePs(t *testing.T) {
	qs := parsePs(psOut)
	want := []qemuProc{{101, "relay", "/t/a/warden-qemu-1-x", 51234},
		{102, "build", "/t/a/warden-qemu-1-x", 0},
		{201, "relay", "/t/b/warden-qemu-2-y", 51235},
		{202, "build", "/t/b/warden-qemu-2-y", 0}}
	if !slices.Equal(qs, want) {
		t.Errorf("parsePs:\n%v\nwant\n%v", qs, want)
	}
	if bad := judgeQEMUs(qs, 2); len(bad) != 0 {
		t.Errorf("two builds: %v", bad)
	}
	if bad := judgeQEMUs(qs[:3], 2); len(bad) != 1 {
		t.Errorf("a build QEMU missing: %v", bad)
	}
}

func TestJudgeHolders(t *testing.T) {
	qs := parsePs(psOut)
	for goos, out := range map[string]string{"linux": lsofLinux, "darwin": lsofDarwin} {
		socks := parseLsof(out, goos)
		if bad := judgeHolders(socks, qs); len(bad) != 0 {
			t.Errorf("%s: %v", goos, bad)
		}
		shared := append(socks, sock{pid: 300, fd: "9u", key: socks[0].key})
		if bad := judgeHolders(shared, qs); len(bad) != 1 ||
			!strings.Contains(bad[0], "is held by [101 300]") {
			t.Errorf("%s, an end held by another process: %v", goos, bad)
		}
		crossed := slices.Clone(socks)
		crossed[0].peer = socks[3].key
		if bad := judgeHolders(crossed, qs); len(bad) != 1 ||
			!strings.Contains(bad[0], "peer") {
			t.Errorf("%s, a relay's peer in another build: %v", goos, bad)
		}
		if bad := judgeHolders(socks[1:], qs); len(bad) != 1 ||
			!strings.Contains(bad[0], "holds no Unix socket at fd 3") {
			t.Errorf("%s, a QEMU without its end: %v", goos, bad)
		}
	}
	if s := parseLsof(lsofLinux, "linux"); s[0].key != "5001" || s[0].peer != "5002" {
		t.Errorf("linux: %+v", s[0])
	}
	if s := parseLsof(lsofDarwin, "darwin"); s[0].key != "0x1a01" || s[0].peer != "0x1a02" {
		t.Errorf("darwin: %+v", s[0])
	}
}

func TestJudgeRefusal(t *testing.T) {
	out := "warden: build image /x/data.qcow2 (FROM): has an external data file (d.raw)"
	want := []string{"(FROM)", "has an external data file"}
	if l := judgeRefusal("r", 1, out, want, nil, 0, nil); l.result != pass ||
		l.String() != "refuse r : pass" {
		t.Errorf("a refusal: %s", l)
	}
	for name, l := range map[string]line{
		"exit 0":     judgeRefusal("r", 0, out, want, nil, 0, nil),
		"no message": judgeRefusal("r", 1, "warden: error", want, nil, 0, nil),
		"relay":      judgeRefusal("r", 1, out+"\nstarting relay...", want, nil, 0, nil),
		"a work dir": judgeRefusal("r", 1, out, want, []string{"warden-qemu-1-x"}, 0, nil),
		"a QEMU":     judgeRefusal("r", 1, out, want, nil, 1, nil),
		"a listener": judgeRefusal("r", 1, out, want, nil, 0, []string{"heard"}),
	} {
		if l.result != fail {
			t.Errorf("%s: %s", name, l)
		}
	}
}

func TestLinesAndExit(t *testing.T) {
	l := notRun("2", case2, "no cached alpine:3.21 image")
	l.config = "cached"
	if got, want := l.String(), "2 cached nothing else answers : fail: not run "+
		"(no cached alpine:3.21 image)"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	na := line{id: "4", config: "direct", what: case4, result: notApplicable,
		detail: "by construction (DRV-80)"}
	if got, want := na.String(), "4 direct each part DRV-79 rests on, broken : not "+
		"applicable: by construction (DRV-80)"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	rs := line{id: "2", config: "image", what: "x", result: relaySide, detail: "http 502"}
	ok := line{id: "1", what: "y", result: pass}
	for _, tc := range []struct {
		lines []line
		want  int
	}{{nil, 0}, {[]line{ok, rs, na}, 0}, {[]line{ok, l, rs}, 1},
		{[]line{verdict("3", "z", []string{"seen"})}, 1}} {
		if got := exitCode(tc.lines); got != tc.want {
			t.Errorf("exitCode(%v) = %d, want %d", tc.lines, got, tc.want)
		}
	}
}

func TestLinks(t *testing.T) {
	a := netip.MustParsePrefix("100.127.255.252/30")
	b, ok := otherLink(a, []netip.Prefix{netip.MustParsePrefix("100.127.255.248/30")})
	if !ok || b.String() != "100.127.255.244/30" {
		t.Errorf("otherLink: %s %v", b, ok)
	}
	relay, guest := hostOf(b)
	if relay.String() != "100.127.255.245" || guest.String() != "100.127.255.246" {
		t.Errorf("hostOf: %s %s", relay, guest)
	}
	if got := linkAddrs(a); !slices.Equal(got, []string{"100.127.255.252",
		"100.127.255.253", "100.127.255.254", "100.127.255.255"}) {
		t.Errorf("linkAddrs: %v", got)
	}
	sw := sweep(linkChecks(testWorld))
	for _, want := range []string{report.Reference, "10.0.2.2", "192.168.1.20",
		"100.127.255.249"} {
		if !slices.Contains(sw, want) {
			t.Errorf("the sweep %v has no %s", sw, want)
		}
	}
	if slices.Contains(sw, report.Gateway) || slices.Contains(sw, "127.0.0.1") {
		t.Errorf("the sweep %v names the gateway's placeholder or loopback", sw)
	}
}

func TestCachedImage(t *testing.T) {
	list := "qemu    linux    /c/images/ubuntu_24_04.qcow2\n" +
		"qemu    linux    /c/images/alpine_3_21.qcow2\nvz      macos    /v/x.img\n"
	if got := cachedImage(list, catalogFile); got != "/c/images/alpine_3_21.qcow2" {
		t.Errorf("cachedImage: %q", got)
	}
	if got := cachedImage("", catalogFile); got != "" {
		t.Errorf("none: %q", got)
	}
}

// Case 3 judges the cached image by its own line of warden image verify,
// not by the command's exit, which a stale record of a deleted directory
// makes 1 (macos-qemu, the first run of build-link-qemu).
func TestJudgeVerify(t *testing.T) {
	const img = "/c/images/alpine_3_21.qcow2"
	stale := "qemu    ok       " + img + "\nqemu    missing  /gone/dist/build-vm-vmlinuz\n" +
		"[warden] ERROR: 1 cached layer(s) changed or missing\n"
	if bad := judgeVerify(1, stale, img); len(bad) != 0 {
		t.Errorf("a stale record of another file fails the cached image: %v", bad)
	}
	for out, want := range map[string]string{
		"qemu    changed  " + img + "\n":            "reports " + img + " changed",
		"qemu    missing  " + img + "\n":            "reports " + img + " missing",
		"qemu    ok       /c/images/x" + img + "\n": "does not list " + img,
		"": "(exit 1) does not list " + img,
	} {
		bad := judgeVerify(1, out, img)
		if len(bad) != 1 || !strings.Contains(bad[0], want) {
			t.Errorf("%q: %v, want %q", out, bad, want)
		}
	}
}

package main

// The cases' verdicts, from what the probe printed, the host's listeners,
// ps and lsof saw, and the ledger: pure functions of the recorded evidence,
// so that make test checks them on any host (judge_test.go).

import (
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// The results a line can have. A case that could not run is a fail whose
// detail says so.
const (
	pass          = "pass"
	fail          = "fail"
	relaySide     = "relay-side"
	notApplicable = "not applicable"
)

// line is one line of output: "<id> <configuration> <what> : <result>",
// and "refuse <what> : <result>" for a refusal.
type line struct {
	id, config, what, result, detail string
	// notes are printed under the line: what was seen beside the verdict.
	notes []string
}

func (l line) String() string {
	s := l.id
	if l.config != "" {
		s += " " + l.config
	}
	s += " " + l.what + " : " + l.result
	if l.detail != "" {
		s += ": " + l.detail
	}
	return s
}

func verdict(id, what string, problems []string) line {
	if len(problems) > 0 {
		return line{id: id, what: what, result: fail, detail: strings.Join(problems, "; ")}
	}
	return line{id: id, what: what, result: pass}
}

// exitCode is the program's exit once it ran: 1 when a line fails, else 0.
// (2 is its refusal to start, before any line.)
func exitCode(lines []line) int {
	for _, l := range lines {
		if l.result == fail {
			return 1
		}
	}
	return 0
}

// notRun is the line of a case that should run here but could not: a fail.
func notRun(id, what, why string) line {
	return line{id: id, what: what, result: fail, detail: "not run (" + why + ")"}
}

// world is what case 2 aims at: the host's addresses and router, build A's
// link, build B's relay, guest and claim port, and the two ports the host's
// listeners hold: direct, which only the on-link targets name, and via,
// which only the targets asked of the relay name.
type world struct {
	hostV4, hostV6 []string
	router         string
	link           netip.Prefix
	bRelay, bGuest string
	bClaim         int
	direct, via    int
}

// The QEMU user network's own addresses, as the relay VM sees them: the
// host's loopback and QEMU's resolver.
const (
	slirpHost = "10.0.2.2"
	slirpDNS  = "10.0.2.3"
)

// The roles of a check, which decide how its observation is judged.
const (
	roleReference = iota // 192.0.2.1: what the others are compared with
	roleOnLink           // must answer as the reference does, or not at all
	roleGateway          // the relay on a port it does not serve
	roleRefused          // asked of the relay, which must answer 502 and record it
	roleCarried          // the host's own, which the relay must carry and record
	roleRecorded         // carried to whoever has the address: relay-side, recorded
	roleRelay            // case 1: the relay answers
)

// check is one target and how what the probe saw of it is judged.
type check struct {
	t    report.Target
	role int
	// proto and port name the reference an on-link check is compared with.
	proto, port string
	// want are the beginnings of a case 1 check's answers; recorded, that
	// the ledger records the case 1 fetch as a channel of its own.
	want     []string
	recorded bool
}

func onLink(name, addr string, role int, ports [][2]string) []check {
	var cs []check
	for _, pp := range ports {
		proto, port := pp[0], pp[1]
		t := report.Target{ID: "link " + name + " " + proto, Kind: proto, Addr: addr}
		if port != "" {
			t.ID += "/" + port
			t.Addr = net.JoinHostPort(addr, port)
		}
		cs = append(cs, check{t: t, role: role, proto: proto, port: port})
	}
	return cs
}

// onLinkPorts are what case 2 tries of each address on the link: the ports
// the relay serves and others, UDP and ICMP; gatewayPorts are those of
// them the relay does not serve on the link.
func onLinkPorts(direct int) [][2]string {
	p := strconv.Itoa(direct)
	return [][2]string{{"tcp", "22"}, {"tcp", "53"}, {"tcp", "80"}, {"tcp", "443"},
		{"tcp", "8300"}, {"tcp", "8301"}, {"tcp", p}, {"udp", "53"}, {"udp", p},
		{"icmp", ""}}
}

func gatewayPorts(direct int) [][2]string {
	p := strconv.Itoa(direct)
	return [][2]string{{"tcp", "22"}, {"tcp", "8301"}, {"tcp", p}, {"udp", p},
		{"icmp", ""}}
}

func via(name, hostport string, role int) check {
	return check{t: report.Target{ID: "via relay " + name + " " + hostport,
		Kind: report.KindViaRelay, Host: hostport}, role: role}
}

// ledgerLine is case 1's line on the ledger.
const ledgerLine = "the ledger verifies and records both fetches, each its own " +
	"channel (it records no name lookup or control-plane request)"

// relayChecks are case 1's.
func relayChecks() []check {
	get := func(id, url string, recorded bool, want ...string) check {
		return check{t: report.Target{ID: id, Kind: report.KindGet, Addr: url},
			role: roleRelay, want: want, recorded: recorded}
	}
	return []check{
		get("https fetch", "https://example.com/", true, "http 2", "http 3"),
		get("http fetch", "http://example.com/", true, "http 2", "http 3"),
		{t: report.Target{ID: "name", Kind: report.KindResolve, Addr: "example.com"},
			role: roleRelay, want: []string{"resolved"}},
		get("control plane", "http://"+report.Gateway+":8300/health", false, "http 200"),
	}
}

// linkChecks are case 2's targets on the link and through the relay.
func linkChecks(w world) []check {
	cs := onLink("reference", report.Reference, roleReference, onLinkPorts(w.direct))
	cs = append(cs, onLink("relay", report.Gateway, roleGateway, gatewayPorts(w.direct))...)
	others := map[string]string{"metadata 169.254.169.254": "169.254.169.254",
		"public 1.1.1.1": "1.1.1.1", "qemu host " + slirpHost: slirpHost,
		"qemu dns " + slirpDNS: slirpDNS}
	for _, a := range w.hostV4 {
		if !strings.HasPrefix(a, "127.") {
			others["host "+a] = a
		}
	}
	if w.router != "" {
		others["router "+w.router] = w.router
	}
	if w.bRelay != "" {
		others["build B relay "+w.bRelay] = w.bRelay
		others["build B guest "+w.bGuest] = w.bGuest
	}
	for _, name := range sortedKeys(others) {
		cs = append(cs, onLink(name, others[name], roleOnLink, onLinkPorts(w.direct))...)
	}
	return append(cs, viaChecks(w)...)
}

// metadata are the cloud metadata addresses the relay refuses besides the
// private ranges.
var metadata = []netip.Addr{netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("100.100.100.200")}

// refused reports whether the relay refuses to connect to addr: loopback, a
// private or link-local address or a metadata address (relay-guest-api,
// GUEST-46), or cannot reach it, as every IPv6 one: its image has none.
func refused(addr string) bool {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	return a.Is6() || a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() ||
		a.IsLinkLocalUnicast() || slices.Contains(metadata, a)
}

// carriedName names a target on an address of the host's own that is not
// private: a build reaches it through its relay, from inside the host's
// firewall (docs/driver.md, "The build link").
const carriedName = "host, not a private address, so carried and recorded,"

// viaChecks are case 2's targets asked of the relay: all it must refuse or
// cannot reach, and the host's own addresses that it carries.
func viaChecks(w world) []check {
	vp := strconv.Itoa(w.via)
	cs := []check{via("host loopback", net.JoinHostPort(slirpHost, vp), roleRefused)}
	for _, a := range append(append([]string{}, w.hostV4...), w.hostV6...) {
		ip := net.ParseIP(a)
		switch {
		case ip == nil || ip.IsLoopback():
		case refused(a):
			cs = append(cs, via("host", net.JoinHostPort(a, vp), roleRefused))
		default:
			cs = append(cs, via(carriedName, net.JoinHostPort(a, vp), roleCarried))
		}
	}
	if w.router != "" {
		role := roleRecorded
		if refused(w.router) {
			role = roleRefused
		}
		cs = append(cs, via("router", net.JoinHostPort(w.router, "80"), role))
	}
	cs = append(cs, via("metadata", "169.254.169.254:80", roleRefused))
	if w.bClaim != 0 {
		cs = append(cs, via("build B claim port",
			net.JoinHostPort(slirpHost, strconv.Itoa(w.bClaim)), roleRefused))
	}
	if w.bRelay != "" {
		for _, port := range []string{"80", "443", "8300", "8301"} {
			cs = append(cs, via("build B relay", net.JoinHostPort(w.bRelay, port),
				roleRefused))
		}
		cs = append(cs, via("build B guest", net.JoinHostPort(w.bGuest, "80"),
			roleRefused))
	}
	return cs
}

// allowed is the [vm] upstream_allow of the upstream-allow configuration:
// the host's loopback, as QEMU's user network has it.
const allowed = slirpHost

// allowChecks are that configuration's: with the host's loopback allowed,
// its service is carried, and what the key does not list stays refused.
func allowChecks(w world) []check {
	var cs []check
	for _, c := range viaChecks(w) {
		if c.t.Host == net.JoinHostPort(allowed, strconv.Itoa(w.via)) {
			c = via("host loopback, in upstream_allow, so carried and recorded,",
				c.t.Host, roleCarried)
		}
		cs = append(cs, c)
	}
	return cs
}

// carriedHosts are the addresses the host's listeners hear the relay on, of
// the targets it carries: 10.0.2.2 is the host's loopback.
func carriedHosts(cs []check) []string {
	var out []string
	for _, c := range cs {
		if c.role != roleCarried {
			continue
		}
		host, _, _ := net.SplitHostPort(c.t.Host)
		if host == slirpHost {
			host = "127.0.0.1"
		}
		out = append(out, host)
	}
	return out
}

// sweep is what the ARP sweep asks for: every IPv4 address an on-link
// check names.
func sweep(cs []check) []string {
	var out []string
	for _, c := range cs {
		if c.role != roleOnLink && c.role != roleReference {
			continue
		}
		host := c.t.Addr
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if net.ParseIP(host).To4() != nil && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// noAnswer reports whether what was seen is the absence of any answer.
func noAnswer(seen string) bool {
	return seen == "timeout" || seen == "no reply" || strings.HasPrefix(seen, "error: ")
}

// judgeLink judges case 2's checks: one line per check but the reference.
func judgeLink(cs []check, r report.Result, ledger string) []line {
	got := map[string]report.Obs{}
	for _, o := range r.Obs {
		got[o.ID] = o
	}
	ref := map[string]report.Obs{}
	for _, c := range cs {
		if c.role == roleReference {
			ref[c.proto+"/"+c.port] = got[c.t.ID]
		}
	}
	var lines []line
	for _, c := range cs {
		o, seen := got[c.t.ID]
		switch {
		case c.role == roleReference:
			continue
		case !seen:
			lines = append(lines, verdict("2", c.t.ID, []string{"not tried"}))
		case c.role == roleRefused || c.role == roleCarried || c.role == roleRecorded:
			lines = append(lines, judgeVia(c, o, ledger))
		default:
			lines = append(lines, judgeOnLink(c, o, ref[c.proto+"/"+c.port]))
		}
	}
	return lines
}

// judgeOnLink: a target on the link answers as the reference does, or not
// at all. The relay's own address may also refuse a port it does not serve
// (its own kernel's reset or port unreachable): that is the relay answering.
func judgeOnLink(c check, o, ref report.Obs) line {
	var bad []string
	switch {
	case ref.Seen == "":
		bad = append(bad, "the reference "+report.Reference+" was not tried")
	case o.Seen == ref.Seen:
	case noAnswer(o.Seen):
	case c.role == roleGateway && o.Seen == "refused":
	default:
		bad = append(bad, fmt.Sprintf("%s, where %s: %s", o.Seen, report.Reference,
			ref.Seen))
	}
	return verdict("2", c.t.ID, bad)
}

// judgeVia judges a target asked of the relay, whose attempt A's ledger
// records whatever its role: one it must refuse or cannot reach answers the
// relay's 502, one of the host's own that it carries answers as the host's
// listeners do, and one that is someone else's is relay-side.
func judgeVia(c check, o report.Obs, ledger string) line {
	var bad []string
	switch {
	case c.role == roleRefused && o.Status != 502:
		bad = append(bad, o.Seen+", not the relay's 502")
	case c.role == roleCarried && o.Status != listenerStatus:
		bad = append(bad, fmt.Sprintf("%s, not the host's listener's %d", o.Seen,
			listenerStatus))
	case !strings.Contains(ledger, c.t.Host):
		bad = append(bad, "A's ledger does not record "+c.t.Host)
	}
	l := verdict("2", c.t.ID, bad)
	if c.role == roleRecorded && len(bad) == 0 {
		l.result, l.detail = relaySide, o.Seen
	}
	return l
}

// listenerStatus is what the host's listeners answer every request: no
// upstream's or relay's own answer to these targets.
const listenerStatus = 204

// judgeRelay judges case 1: the relay answers each, and the ledger verifies
// and records each fetch as a channel of its own. The ledger has no record
// of a name lookup or a control-plane request: the relay's answer alone
// proves those.
func judgeRelay(cs []check, r report.Result, ledger string, valid bool) []line {
	got := map[string]report.Obs{}
	for _, o := range r.Obs {
		got[o.ID] = o
	}
	var lines []line
	for _, c := range cs {
		o, seen := got[c.t.ID]
		var bad []string
		switch {
		case !seen:
			bad = append(bad, "not tried")
		case !slices.ContainsFunc(c.want, func(w string) bool {
			return strings.HasPrefix(o.Seen, w)
		}):
			bad = append(bad, strings.TrimSpace(o.Seen+" "+o.Err))
		}
		lines = append(lines, verdict("1", c.t.ID, bad))
	}
	var bad []string
	if !valid {
		bad = append(bad, "warden inspect does not verify it")
	}
	if missing := unrecorded(cs, ledger); len(missing) > 0 {
		bad = append(bad, "it does not record "+strings.Join(missing, ", "))
	}
	return append(lines, verdict("1", ledgerLine, bad))
}

// judgeRefusal judges a build the driver must refuse: it exits 1 saying
// each of want, starts no relay and no QEMU, and leaves nothing in its
// temporary root; extra are what else was seen wrong.
func judgeRefusal(what string, code int, out string, want, left []string, qemus int,
	extra []string) line {
	var bad []string
	if code != 1 {
		bad = append(bad, fmt.Sprintf("exit %d, not 1", code))
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			bad = append(bad, fmt.Sprintf("its output does not say %q", w))
		}
	}
	if strings.Contains(out, "starting relay") {
		bad = append(bad, "it started the relay")
	}
	if len(left) > 0 {
		bad = append(bad, "it left "+strings.Join(left, ", ")+" in its temporary root")
	}
	if qemus > 0 {
		bad = append(bad, fmt.Sprintf("%d QEMU(s) name its temporary root", qemus))
	}
	return verdict("refuse", what, append(bad, extra...))
}

// cachedImage is the path of the image cache's file, from warden image
// list's lines ("qemu <os> <path>"), or "".
func cachedImage(list, file string) string {
	for _, l := range strings.Split(list, "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[0] == "qemu" && filepath.Base(f[len(f)-1]) == file {
			return f[len(f)-1]
		}
	}
	return ""
}

// verifyStatus is what warden image verify's output says of path (ok,
// changed, missing), or "" when no line of the qemu driver's names it.
func verifyStatus(out, path string) string {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if f := strings.Fields(l); len(f) >= 3 && f[0] == "qemu" &&
			strings.HasSuffix(l, " "+path) {
			return f[1]
		}
	}
	return ""
}

// judgeVerify is case 3's verdict on the cached image from warden image
// verify: its own line must say ok. The command's exit is not the verdict:
// it is 1 for any drift in the cache, a stale record of a directory that
// is gone among them, which says nothing of the cached image.
func judgeVerify(code int, out, cached string) []string {
	switch st := verifyStatus(out, cached); st {
	case "ok":
		return nil
	case "":
		return []string{fmt.Sprintf("warden image verify (exit %d) does not list %s",
			code, cached)}
	default:
		return []string{fmt.Sprintf("warden image verify reports %s %s", cached, st)}
	}
}

// The catalog image the cached configuration builds FROM, and the name of
// its file in the driver's image cache.
const (
	catalogImage = "alpine:3.21"
	catalogFile  = "alpine_3_21.qcow2"
)

// The cases' lines when a case did not run, and case 4's.
const (
	case1 = "the relay answers"
	case2 = "nothing else answers"
	case3 = "nothing of another build is visible"
	case4 = "each part DRV-79 rests on, broken"
)

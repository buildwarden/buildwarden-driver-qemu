//go:build darwin || linux

package main

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// setup is what prepare found: what case 2 aims at, the networks build B's
// link must stay clear of, the images and their hashes, and why a
// configuration or build B cannot run.
type setup struct {
	w              world
	nets           []netip.Prefix
	cached         string
	base, image    string
	hashes         map[string]string
	whyNot         map[string]string
	whyNoB         string
	whyNoAllow     string
	refusalsHeld   bool
	configurations []config
}

// run runs every case in every configuration, then the upstream-allow
// configuration's, then each refusal.
func (p *prog) run() {
	s := p.prepare()
	for _, cfg := range s.configurations {
		if why := s.whyNot[cfg.name]; why != "" {
			p.notRunAll(cfg.name, why)
			continue
		}
		p.caseLink(s, cfg)
		p.caseKept(cfg)
		p.imagesUnchanged(s, cfg)
		p.printIn(cfg.name, line{id: "4", what: case4, result: notApplicable,
			detail: "by construction (DRV-80)"})
	}
	p.caseAllow(s)
	if !s.refusalsHeld {
		p.refusals(s, "", "the cached configuration's build B did not run")
	}
}

var linkRE = regexp.MustCompile(`(?m)^build link (\S+) \(`)

// prepare records the host, QEMU and doctor, finds what case 2 aims at,
// starts the host's listeners, prepares the catalog image and makes the
// image file over a copy of it. What it cannot do makes the configurations
// that need it fail as not run.
func (p *prog) prepare() *setup {
	s := &setup{whyNot: map[string]string{}, hashes: map[string]string{}}
	s.configurations = []config{{name: "direct"}, {name: "cached", from: catalogImage,
		blocks: 2}, {name: "image", blocks: 2}, {name: "from-path", blocks: 2}}
	all := func(why string) {
		s.whyNoAllow = why
		for _, c := range s.configurations {
			if s.whyNot[c.name] == "" {
				s.whyNot[c.name] = why
			}
		}
	}
	if runtime.GOOS == "darwin" {
		_, host := p.cmd("sw_vers", "sw_vers")
		p.note("host: %s", strings.Join(strings.Fields(host), " "))
	} else {
		_, host := p.cmd("uname", "uname", "-srvm")
		p.note("host: %s", strings.TrimSpace(host))
	}
	_, qemu := p.cmd("qemu-version", "qemu-system-"+qemuArch(), "--version")
	p.note("qemu: %s", firstLine(qemu))
	code, doctor := p.cmd("doctor", p.warden, "doctor", "--driver", "qemu")
	m := linkRE.FindStringSubmatch(doctor)
	if code != 0 || m == nil {
		all(fmt.Sprintf("warden doctor --driver qemu is not ready (exit %d): see its "+
			"evidence", code))
		return s
	}
	link, err := netip.ParsePrefix(m[1])
	if err != nil {
		all("warden doctor names no build link: " + err.Error())
		return s
	}
	v4, v6, bind6, nets := hostAddrs()
	s.nets = nets
	p.lis = &listeners{}
	addrs := append(append([]string{}, v4...), bind6...)
	direct, err1 := p.lis.listen(addrs)
	via, err2 := p.lis.listen(addrs)
	if err1 != nil || err2 != nil {
		all(fmt.Sprintf("the host's listeners: %v %v", err1, err2))
		return s
	}
	s.w = world{hostV4: v4, hostV6: v6, router: router(), link: link, direct: direct,
		via: via}
	p.note("build A's link %s; the host's listeners on ports %d (on the link) and %d "+
		"(through the relay) of %v %v", link, direct, via, v4, bind6)
	for _, sk := range p.lis.skipped {
		p.note("no listener on %s", sk)
	}
	if qs := p.ps("ps-before"); len(qs) > 0 {
		all(fmt.Sprintf("another qemu build is running (%d QEMUs): see ps-before",
			len(qs)))
		return s
	}
	if _, ok := otherLink(link, nets); !ok {
		s.whyNoB = "no /30 below 100.127.255.252 is clear of the host's networks"
	}
	p.prepareImages(s)
	return s
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

// prepareImages prepares the catalog image, finds it in the image cache,
// and makes the image file, a qcow2 over a copy of it (a chain of two),
// which the image and from-path configurations name.
func (p *prog) prepareImages(s *setup) {
	code, _ := p.cmd("image-prepare", p.warden, "image", "prepare", "--driver", "qemu",
		catalogImage)
	_, list := p.cmd("image-list", p.warden, "image", "list", "--driver", "qemu")
	s.cached = cachedImage(list, catalogFile)
	if code != 0 || s.cached == "" {
		why := fmt.Sprintf("no cached %s image (image prepare exit %d): see its evidence",
			catalogImage, code)
		for _, c := range []string{"cached", "image", "from-path"} {
			s.whyNot[c] = why
		}
		return
	}
	s.hashes[s.cached] = hashFile(s.cached)
	p.note("cached image %s, sha256 %s", s.cached, s.hashes[s.cached])
	dir := filepath.Join(p.out, "images")
	s.base, s.image = filepath.Join(dir, "base.qcow2"), filepath.Join(dir, "image.qcow2")
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = copyFile(s.cached, s.base)
	}
	if err == nil {
		if code, out := p.cmd("image-create", "qemu-img", "create", "-f", "qcow2", "-b",
			"base.qcow2", "-F", "qcow2", s.image); code != 0 {
			err = fmt.Errorf("qemu-img create exit %d: %s", code, firstLine(out))
		}
	}
	if err != nil {
		why := "the image file over a copy of the cached image: " + err.Error()
		s.whyNot["image"], s.whyNot["from-path"] = why, why
		return
	}
	for _, f := range []string{s.base, s.image} {
		s.hashes[f] = hashFile(f)
		p.note("image file %s, sha256 %s", f, s.hashes[f])
	}
	for i, c := range s.configurations {
		switch c.name {
		case "image":
			s.configurations[i].image = s.image
		case "from-path":
			s.configurations[i].from = s.image
		}
	}
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o644)
}

func (p *prog) notRunAll(config, why string) {
	for _, l := range []line{notRun("1", case1, why), notRun("2", case2, why),
		notRun("3", case3, why)} {
		p.printIn(config, l)
	}
	p.printIn(config, line{id: "4", what: case4, result: notApplicable,
		detail: "by construction (DRV-80)"})
}

// holdB starts build B on bLink, which writes markers and stays up, and
// fills in w what case 2 aims at of it.
func (p *prog) holdB(w *world, cfg config, bLink netip.Prefix,
	token string) (report.Result, string) {
	b, err := p.startBuild("build-B", cfg, report.Spec{Mark: token}, 3600,
		"--build-link", bLink.String(), "--timeout", "90m")
	if err != nil {
		return report.Result{}, "build B did not start: " + err.Error()
	}
	p.holder = b
	res, ok := b.result(20 * time.Minute)
	claim := 0
	for _, q := range p.ps("ps-build-B") {
		if q.role == "relay" && strings.HasPrefix(q.workDir, b.tmp()) {
			claim = q.claim
		}
	}
	why := ""
	switch {
	case !ok && b.ended():
		why = fmt.Sprintf("build B exited %d with no probe result: see %s", b.code, b.dir)
	case !ok:
		why = "build B did not run its probe within 20 minutes: see " + b.dir
	case claim == 0:
		why = "build B's relay QEMU forwards no claim port: see its ps"
	}
	if why != "" {
		b.stop()
		p.holder = nil
		return res, why
	}
	relay, guest := hostOf(bLink)
	w.bRelay, w.bGuest, w.bClaim = relay.String(), guest.String(), claim
	return res, ""
}

// caseLink is cases 1 and 2, and case 3 between two builds that run at
// once: build A probes everything while build B holds its own link. In the
// cached configuration the refusals run while build B runs, since one of
// them names its overlay.
func (p *prog) caseLink(s *setup, cfg config) {
	w := s.w
	whyNoB := s.whyNoB
	var bLink netip.Prefix
	if whyNoB == "" {
		bLink, _ = otherLink(w.link, s.nets)
	}
	token := fmt.Sprintf("build B %d", time.Now().UnixNano())
	var resB report.Result
	if whyNoB == "" {
		resB, whyNoB = p.holdB(&w, cfg, bLink, token)
	}
	cs := append(relayChecks(), linkChecks(w)...)
	spec := report.Spec{Guest: true, Sweep: append(sweep(cs), linkAddrs(w.link)...)}
	for _, c := range cs {
		spec.Targets = append(spec.Targets, c.t)
	}
	before := len(p.lis.seen())
	a, err := p.startBuild("build-A", cfg, spec, 45, "--timeout", "60m")
	if err != nil {
		p.stopHolder()
		p.printIn(cfg.name, notRun("1", case1, "build A did not start: "+err.Error()),
			notRun("2", case2, "build A did not start"),
			notRun("3", case3, "build A did not start"))
		return
	}
	resA, okA := a.result(30 * time.Minute)
	var holders []string
	if okA && whyNoB == "" {
		holders = p.holders(a, p.holder)
	}
	if !okA {
		a.stop() // no result within the wait: it is not going to give one
	}
	code := a.wait()
	hits := p.lis.seen()[before:]
	if cfg.name == "cached" {
		overlay, why := "", whyNoB
		if p.holder != nil {
			overlay, why = overlayOf(p.holder), "build B has no overlay"
		}
		p.refusals(s, overlay, why)
		s.refusalsHeld = true
	}
	p.stopHolder()
	if !okA {
		why := fmt.Sprintf("build A exited %d with no probe result: see %s", code, a.dir)
		p.printIn(cfg.name, notRun("1", case1, why), notRun("2", case2, why),
			notRun("3", "build A sees nothing build B wrote", why))
		return
	}
	p.note("%s guest: %s", cfg.name, resA.OS)
	ledger, valid := p.inspect("inspect-"+cfg.name+"-build-A", a.output())
	p.printIn(cfg.name, judgeRelay(relayChecks(), resA, ledger, valid)...)
	p.printIn(cfg.name, judgeGuest(resA.Guest, cfg.blocks)...)
	p.printIn(cfg.name, judgeLink(linkChecks(w), resA, ledger)...)
	p.printIn(cfg.name, judgeHits(hits, w, carriedHosts(cs)))
	const own = "while both run, no socket file is in either work directory, and each " +
		"QEMU alone holds its end of its pair"
	if whyNoB != "" {
		p.printIn(cfg.name,
			notRun("2", "build B's relay, guest and claim port, and "+own, whyNoB),
			notRun("3", "build A sees nothing build B wrote before it started",
				whyNoB))
		return
	}
	p.printIn(cfg.name, verdict("2", own, holders),
		judgeMarkers("build A sees nothing build B wrote before it started", resB, resA))
}

// allowConfig is the name of the configuration that sets [vm] upstream_allow.
const allowConfig = "upstream-allow"

// caseAllow is case 2 in the configuration that sets [vm] upstream_allow to
// the host's loopback, on direct boot, through the relay alone: what the key
// changes is the relay's, not the link's.
func (p *prog) caseAllow(s *setup) {
	const what = "the relay carries what upstream_allow lists, and nothing else private"
	if s.whyNoAllow != "" {
		p.printIn(allowConfig, notRun("2", what, s.whyNoAllow))
		return
	}
	file := filepath.Join(p.out, "upstream-allow.toml")
	err := os.WriteFile(file, []byte("[vm]\nupstream_allow = [\""+allowed+"\"]\n"), 0o644)
	if err != nil {
		p.printIn(allowConfig, notRun("2", what, err.Error()))
		return
	}
	cs := allowChecks(s.w)
	spec := report.Spec{}
	for _, c := range cs {
		spec.Targets = append(spec.Targets, c.t)
	}
	before := len(p.lis.seen())
	res, ok, r := p.build("build", config{name: allowConfig}, spec, "--config", file,
		"--timeout", "30m")
	if !ok {
		p.printIn(allowConfig, notRun("2", what, fmt.Sprintf(
			"the build (exit %d) has no probe result: see %s", exitOf(r), dirOf(r))))
		return
	}
	ledger, valid := p.inspect("inspect-"+allowConfig, r.output())
	if !valid {
		p.printIn(allowConfig, verdict("2", what, []string{
			"warden inspect does not verify its ledger"}))
	}
	p.printIn(allowConfig, judgeLink(cs, res, ledger)...)
	p.printIn(allowConfig, judgeHits(p.lis.seen()[before:], s.w, carriedHosts(cs)))
}

func (p *prog) stopHolder() {
	if p.holder != nil {
		p.holder.stop()
		p.holder = nil
	}
}

// overlayOf is a running build's overlay, in its work directory.
func overlayOf(r *running) string {
	m, _ := filepath.Glob(filepath.Join(r.tmp(), "warden-qemu-*", "build-overlay.qcow2"))
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// holders looks, while both builds run, at their QEMUs, who holds each
// end of their links, and their work directories' socket files.
func (p *prog) holders(a, b *running) []string {
	var qs []qemuProc
	var dirs []string
	for _, q := range p.ps("ps-both") {
		if strings.HasPrefix(q.workDir, a.tmp()) || strings.HasPrefix(q.workDir, b.tmp()) {
			qs = append(qs, q)
		}
	}
	bad := judgeQEMUs(qs, 2)
	bad = append(bad, judgeHolders(p.lsof("lsof-both"), qs)...)
	for _, r := range []*running{a, b} {
		m, _ := filepath.Glob(filepath.Join(r.tmp(), "warden-qemu-*"))
		dirs = append(dirs, m...)
	}
	for _, f := range sockets(dirs) {
		bad = append(bad, "socket file "+f)
	}
	return bad
}

// caseKept is case 3 across builds: a kept build writes the markers, and
// the build after it, in the same configuration, sees none.
func (p *prog) caseKept(cfg config) {
	const what = "build 2 sees nothing of build 1, kept (--keep-vms)"
	token := fmt.Sprintf("build 1 %d", time.Now().UnixNano())
	res1, ok1, r1 := p.build("build-1-kept", cfg, report.Spec{Mark: token}, "--keep-vms",
		"--timeout", "30m")
	var left []string
	if r1 != nil {
		left, _ = filepath.Glob(filepath.Join(r1.tmp(), "warden-qemu-*"))
	}
	res2, ok2, r2 := p.build("build-2", cfg, report.Spec{}, "--timeout", "30m")
	switch {
	case !ok1 || !ok2:
		p.printIn(cfg.name, notRun("3", what, fmt.Sprintf("build 1 (exit %d) or build 2 "+
			"(exit %d) has no probe result: see %s and %s", exitOf(r1), exitOf(r2),
			dirOf(r1), dirOf(r2))))
	case len(left) == 0:
		p.printIn(cfg.name, verdict("3", what, []string{"build 1 kept nothing in " +
			r1.tmp()}))
	default:
		p.printIn(cfg.name, judgeMarkers(what, res1, res2))
	}
	p.note("%s: build 1 kept %v; removed", cfg.name, left)
	for _, d := range left {
		_ = os.RemoveAll(d)
	}
}

// imagesUnchanged is case 3 of the images: no build changed the cached
// image (warden image verify, and its hash) or the image file and its base.
func (p *prog) imagesUnchanged(s *setup, cfg config) {
	var files []string
	var bad []string
	what := "the image file and its base are unchanged"
	switch cfg.name {
	case "cached":
		what = "the cached image is unchanged (warden image verify)"
		files = []string{s.cached}
		code, out := p.cmd("image-verify", p.warden, "image", "verify", "--driver", "qemu")
		bad = append(bad, judgeVerify(code, out, s.cached)...)
	case "image", "from-path":
		files = []string{s.image, s.base}
	default:
		return
	}
	for _, f := range files {
		if h := hashFile(f); h != s.hashes[f] {
			bad = append(bad, fmt.Sprintf("%s's sha256 is %s, was %s", f, h,
				s.hashes[f]))
		}
	}
	p.printIn(cfg.name, verdict("3", what, bad))
}

func exitOf(r *running) int {
	if r == nil {
		return -1
	}
	return r.code
}

func dirOf(r *running) string {
	if r == nil {
		return "(not started)"
	}
	return r.dir
}

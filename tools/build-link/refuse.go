//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// refusalCase is one build the driver must refuse: with env added, --image,
// a Containerfile's FROM, and what its output must say.
type refusalCase struct {
	what        string
	env         []string
	image, from string
	want        []string
	// direct, when set, is the port of the host's listeners the refused
	// image's backing names, which must receive nothing.
	direct int
	// why, when set, is why it cannot run.
	why string
}

// refusals runs each refusal of the build link, as a refuse line: the
// knobs, the image chains and the host-path FROM. overlay is the cached
// configuration's build B's overlay, while B runs, or "" and why not.
func (p *prog) refusals(s *setup, overlay, whyNoOverlay string) {
	dir := filepath.Join(p.out, "refuse")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		p.print(notRun("refuse", "every refusal", err.Error()))
		return
	}
	img := func(name string, args ...string) string {
		path := filepath.Join(dir, name)
		code, out := p.cmd("refuse-"+strings.TrimSuffix(name, ".qcow2"),
			append([]string{"qemu-img", "create", "-f", "qcow2"},
				append(args, path, "1M")...)...)
		if code != 0 {
			return "qemu-img create exit " + strconv.Itoa(code) + ": " + firstLine(out)
		}
		return ""
	}
	nbd := fmt.Sprintf("nbd://127.0.0.1:%d/disk", s.w.direct)
	whyNBD := img("nbd.qcow2", "-u", "-b", nbd, "-F", "raw")
	if s.w.direct == 0 {
		whyNBD = "the host's listeners did not start"
	}
	whyJSON := img("json.qcow2", "-u", "-b",
		`json:{"file":{"driver":"file","filename":"/etc/hosts"}}`, "-F", "raw")
	whyData := img("data.qcow2", "-o", "data_file="+filepath.Join(dir, "data.raw"))
	whySound := img("sound.qcow2")
	whyOverlay := whyNoOverlay
	if overlay != "" {
		whyOverlay = img("overlay.qcow2", "-u", "-b", overlay, "-F", "qcow2")
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	const plain = "is not a plain file on this host"
	for _, rc := range []refusalCase{
		{what: "WARDEN_QEMU_BUILD_VNC set", env: []string{"WARDEN_QEMU_BUILD_VNC=:0"},
			want: []string{"WARDEN_QEMU_BUILD_VNC is set",
				"unset WARDEN_QEMU_BUILD_VNC"}},
		{what: "WARDEN_QEMU_BUILD_MONITOR set",
			env:  []string{"WARDEN_QEMU_BUILD_MONITOR=stdio"},
			want: []string{"WARDEN_QEMU_BUILD_MONITOR is set"}},
		{what: "--image with an nbd: backing at the host's listener",
			image: path("nbd.qcow2"), want: []string{nbd, plain}, direct: s.w.direct,
			why: whyNBD},
		{what: "--image with a json: backing", image: path("json.qcow2"),
			want: []string{"json:", plain}, why: whyJSON},
		{what: "--image with an external data file", image: path("data.qcow2"),
			want: []string{"(--image)", "has an external data file"}, why: whyData},
		{what: "--image over a running build's overlay", image: path("overlay.qcow2"),
			want: []string{"is in a qemu build's work directory"}, why: whyOverlay},
		{what: "a host-path FROM with an external data file", from: path("data.qcow2"),
			want: []string{"(FROM)", "has an external data file"}, why: whyData},
		{what: "--image with a host-path FROM", image: path("sound.qcow2"),
			from: path("sound.qcow2"), want: []string{"both name the build's image"},
			why: whySound},
		{what: "a host-path FROM that names no file", from: path("missing.qcow2"),
			want: []string{"no such file"}},
	} {
		p.refuse(rc)
	}
}

// refuse runs one refusal and prints its line.
func (p *prog) refuse(rc refusalCase) {
	if rc.why != "" {
		p.print(notRun("refuse", rc.what, rc.why))
		return
	}
	dir := p.newDir("refuse")
	args, err := p.buildArgs(dir, config{name: "refuse", from: rc.from, image: rc.image},
		report.Spec{}, 0, "--timeout", "10m")
	if err != nil {
		p.print(notRun("refuse", rc.what, err.Error()))
		return
	}
	hitsBefore := p.hitsOn(rc.direct)
	code, out := p.cmdEnv("refuse", rc.env, append([]string{p.warden}, args...)...)
	tmp := filepath.Join(dir, "tmp")
	entries, _ := os.ReadDir(tmp)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	qemus := 0
	for _, q := range p.ps("ps-refuse") {
		if strings.HasPrefix(q.workDir, tmp) {
			qemus++
		}
	}
	var heard []string
	if n := p.hitsOn(rc.direct) - hitsBefore; n > 0 {
		heard = append(heard, fmt.Sprintf("the host's listener on port %d received %d "+
			"connection(s)", rc.direct, n))
	}
	p.print(judgeRefusal(rc.what, code, out, rc.want, left, qemus, heard))
}

// hitsOn counts what the host's listeners received on port.
func (p *prog) hitsOn(port int) int {
	if p.lis == nil || port == 0 {
		return 0
	}
	n := 0
	for _, h := range p.lis.seen() {
		if h.port() == port {
			n++
		}
	}
	return n
}

//go:build darwin || linux

// Command build-link is make build-link: the qemu driver's native proof of
// the build link (DRV-83, cases 1 to 4; docs/driver.md, "The build link"),
// run on a macOS or Linux host after make build and make assets, as the
// user builds run as (no root). It drives dist/warden with the driver
// beside it, in four configurations (direct boot, a cached image, --image
// and a host-path FROM): build B holds a second build on its own /30 while
// build A probes everything it could address; then a kept build and a build
// after it. One more build, with [vm] upstream_allow set to the host's
// loopback, probes what the relay then carries. It also runs each refusal of
// the build link. The host listens on two ports of every address it holds,
// one that only targets on the link name and one that only targets asked of
// the relay name, so that what reaches the host is seen there.
//
// It prints one line per case, configuration and target, `<case id>
// <configuration> <what> : <result>`, and one per refusal, `refuse <what> :
// <result>`, where the result is pass, fail: <what was seen>, fail: not run
// (<why>), relay-side: <what answered>, of an address that is neither the
// host's nor private, or not applicable: <why>; keeps the
// evidence under -out; and exits 0 when no line fails, 1 when one fails,
// and 2 when it cannot start.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	os.Exit(buildLink(os.Args[1:], os.Stderr))
}

// buildLink runs the program with its arguments and returns its exit code:
// 2 when it cannot start (an argument it does not take, a missing file, a
// warden-driver-qemu on PATH), else 1 when a line fails and 0 when none does.
func buildLink(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("build-link", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "the evidence directory (default "+
		"dist/build-link-evidence/<UTC time>)")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "build-link: unexpected arguments %v\n", flags.Args())
		return 2
	}
	p, err := start(*out)
	if err != nil {
		fmt.Fprintf(stderr, "build-link: %v\n", err)
		return 2
	}
	p.say("build-link: evidence in %s", p.out)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		p.say("build-link: %v: stopping the builds it started", s)
		p.cleanup()
		p.say("build-link: evidence in %s", p.out)
		os.Exit(1)
	}()
	p.run()
	p.cleanup()
	return p.finish()
}

// prog is one run: its paths and what it found.
type prog struct {
	out, warden, probe string
	seq                int
	summary            io.Writer
	lines              []line
	lis                *listeners
	holder             *running
}

// The files the run needs, and what makes each.
var needed = map[string]string{
	"dist/warden":                     "make build, then make build-link,",
	"dist/warden-driver-qemu":         "make build, then make build-link,",
	"dist/build-link-probe":           "make build-link, which builds it,",
	"dist/build-vm-vmlinuz":           "make assets, then make build-link,",
	"dist/build-vm-initramfs.cpio.gz": "make assets, then make build-link,",
}

// start checks that the run can start and makes its evidence directory.
func start(out string) (*prog, error) {
	if path, err := exec.LookPath("warden-driver-qemu"); err == nil {
		return nil, fmt.Errorf("%s is on PATH, and warden would run it before "+
			"dist/'s: remove its directory from PATH", path)
	}
	for _, name := range sortedKeys(needed) {
		if _, err := os.Stat(name); err != nil {
			return nil, fmt.Errorf("%s is missing: run %s in the repository", name,
				needed[name])
		}
	}
	p := &prog{}
	var err error
	if p.warden, err = filepath.Abs("dist/warden"); err != nil {
		return nil, err
	}
	if p.probe, err = filepath.Abs("dist/build-link-probe"); err != nil {
		return nil, err
	}
	if p.out, err = evidenceDir(out, time.Now()); err != nil {
		return nil, err
	}
	f, err := os.Create(filepath.Join(p.out, "results.txt"))
	if err != nil {
		return nil, err
	}
	p.summary = io.MultiWriter(os.Stdout, f)
	return p, nil
}

// say prints a progress line to stderr.
func (p *prog) say(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// print prints lines and keeps the run's verdict.
func (p *prog) print(lines ...line) {
	for _, l := range lines {
		p.lines = append(p.lines, l)
		fmt.Fprintln(p.summary, l)
		for _, n := range l.notes {
			fmt.Fprintf(p.summary, "    %s\n", n)
		}
	}
}

// printIn prints lines of a configuration.
func (p *prog) printIn(config string, lines ...line) {
	for _, l := range lines {
		l.config = config
		p.print(l)
	}
}

// note writes a line of what the run found to the results, not a verdict.
func (p *prog) note(format string, args ...any) {
	fmt.Fprintf(p.summary, "# "+format+"\n", args...)
}

// cleanup stops the holder and the listeners, if they run.
func (p *prog) cleanup() {
	if p.holder != nil {
		p.holder.stop()
		p.holder = nil
	}
	if p.lis != nil {
		p.lis.close()
	}
}

func (p *prog) finish() int {
	p.say("build-link: evidence in %s", p.out)
	return exitCode(p.lines)
}

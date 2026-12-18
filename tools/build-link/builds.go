//go:build darwin || linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

// script is every build's: warden-io (in /bin on direct boot, in
// /opt/warden from a cloud image) fetches the probe and its spec from the
// build's context, and the build runs it, then stays up for hold seconds,
// so that the host can be looked at while it runs. The direct-boot
// initramfs links no chmod, so the probe is made executable by busybox's
// there (TestScriptRunsOnDirectBoot).
const script = `#!/bin/sh
set -e
IO=/opt/warden/warden-io
[ -x "$IO" ] || IO=/bin/warden-io
"$IO" fetch build-link-probe -o /tmp/build-link-probe
"$IO" fetch spec.json -o /tmp/build-link-spec.json
chmod 0755 /tmp/build-link-probe 2>/dev/null || busybox chmod 0755 /tmp/build-link-probe
/tmp/build-link-probe /tmp/build-link-spec.json
sleep %d
`

// config is one configuration of the build VM the cases run in: from, when
// set, is the FROM line of the build's Containerfile, and image the --image
// flag's value; blocks is how many virtio disks the guest has.
type config struct {
	name, from, image string
	blocks            int
}

// running is a warden build started in the background.
type running struct {
	name, dir string // the build's evidence directory
	c         *exec.Cmd
	log       string
	done      chan struct{}
	code      int
}

// buildArgs writes a build's context (the probe, its spec, its script and,
// with from, a Containerfile) under dir and returns warden's arguments for
// it: its own --tmpdir, its output, its script, extra, and the context.
func (p *prog) buildArgs(dir string, cfg config, spec report.Spec, hold int,
	extra ...string) ([]string, error) {
	ctx := filepath.Join(dir, "context")
	tmp := filepath.Join(dir, "tmp")
	for _, d := range []string{ctx, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	probe, err := os.ReadFile(p.probe)
	if err != nil {
		return nil, err
	}
	js, _ := json.MarshalIndent(spec, "", "  ")
	files := map[string][]byte{"build-link-probe": probe, "spec.json": js,
		"build.sh": []byte(fmt.Sprintf(script, hold))}
	if cfg.from != "" {
		files["Containerfile"] = []byte("FROM " + cfg.from + "\n")
	}
	for f, b := range files {
		if err := os.WriteFile(filepath.Join(ctx, f), b, 0o755); err != nil {
			return nil, err
		}
	}
	args := []string{"build", "--driver", "qemu", "--no-compress", "--tmpdir", tmp,
		"--output", filepath.Join(dir, "output"), "--script",
		filepath.Join(ctx, "build.sh")}
	if cfg.image != "" {
		args = append(args, "--image", cfg.image)
	}
	return append(append(args, extra...), ctx), nil
}

// newDir is the evidence directory of the run's next build or refusal.
func (p *prog) newDir(name string) string {
	p.seq++
	return filepath.Join(p.out, fmt.Sprintf("%03d-%s", p.seq, name))
}

// startBuild starts `warden build --driver qemu` of a context buildArgs
// writes.
func (p *prog) startBuild(name string, cfg config, spec report.Spec, hold int,
	extra ...string) (*running, error) {
	dir := p.newDir(cfg.name + "-" + name)
	args, err := p.buildArgs(dir, cfg, spec, hold, extra...)
	if err != nil {
		return nil, err
	}
	r := &running{name: name, dir: dir, log: filepath.Join(dir, "warden.log"),
		done: make(chan struct{})}
	log, err := os.Create(r.log)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(log, "$ %s %s\n", p.warden, strings.Join(args, " "))
	r.c = exec.Command(p.warden, args...)
	r.c.Stdout, r.c.Stderr = log, log
	if err := r.c.Start(); err != nil {
		log.Close()
		return nil, err
	}
	go func() {
		err := r.c.Wait()
		r.code = 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			r.code = ee.ExitCode()
		} else if err != nil {
			r.code = -1
		}
		fmt.Fprintf(log, "exit %d\n", r.code)
		log.Close()
		close(r.done)
	}()
	return r, nil
}

// result waits until the build's probe has printed its result, the build
// has ended, or within has passed.
func (r *running) result(within time.Duration) (report.Result, bool) {
	deadline := time.After(within)
	for {
		if res, ok := r.probeResult(); ok {
			return res, true
		}
		select {
		case <-r.done:
			return r.probeResult()
		case <-deadline:
			return report.Result{}, false
		case <-time.After(2 * time.Second):
		}
	}
}

// ended reports whether the build has ended.
func (r *running) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// wait waits for the build's end and returns its exit code.
func (r *running) wait() int {
	<-r.done
	return r.code
}

// stop ends the build as Ctrl-C would and waits for it.
func (r *running) stop() {
	_ = r.c.Process.Signal(syscall.SIGINT)
	select {
	case <-r.done:
	case <-time.After(3 * time.Minute):
		_ = r.c.Process.Kill()
		<-r.done
	}
}

// probeResult is the probe's result, from warden's output, which echoes
// the guest's console, else from the console's own log.
func (r *running) probeResult() (report.Result, bool) {
	if res, ok := readResult(r.log); ok {
		return res, true
	}
	return readResult(filepath.Join(r.output(), "build-output.log"))
}

// output is the build's output directory, tmp its temporary root.
func (r *running) output() string { return filepath.Join(r.dir, "output") }
func (r *running) tmp() string    { return filepath.Join(r.dir, "tmp") }

func readResult(path string) (report.Result, bool) {
	var res report.Result
	f, err := os.Open(path)
	if err != nil {
		return res, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if _, js, ok := strings.Cut(sc.Text(), report.Marker); ok {
			return res, json.Unmarshal([]byte(js), &res) == nil
		}
	}
	return res, false
}

// build runs one build to its end and returns the probe's result.
func (p *prog) build(name string, cfg config, spec report.Spec,
	extra ...string) (report.Result, bool, *running) {
	r, err := p.startBuild(name, cfg, spec, 0, extra...)
	if err != nil {
		return report.Result{Err: err.Error()}, false, nil
	}
	r.wait()
	res, ok := r.probeResult()
	return res, ok, r
}

// inspect verifies a build's ledger with warden inspect --json and returns
// its JSON and whether the ledger is valid.
func (p *prog) inspect(name, dir string) (string, bool) {
	code, out := p.cmd(name, p.warden, "inspect", "--json", dir)
	var doc struct {
		Header struct {
			Valid bool `json:"valid"`
		} `json:"header"`
	}
	start := strings.Index(out, "{")
	if code != 0 || start < 0 || json.Unmarshal([]byte(out[start:]), &doc) != nil {
		return out, false
	}
	return out, doc.Header.Valid
}

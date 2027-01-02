//go:build linux

// Command build-link-probe runs inside a qemu build that dist/build-link
// starts, as root in the Linux guest: it looks for case 3's markers and
// writes them, reports what the guest shows of itself, tries the endpoints
// its spec names, and prints what it saw on one line after report.Marker.
// It decides nothing: dist/build-link judges the result. It is static and
// needs nothing of the guest's own tools.
//
// Usage: build-link-probe <spec.json>
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/buildwarden/buildwarden-driver-qemu/tools/build-link/report"
)

func main() {
	var res report.Result
	spec, err := readSpec(os.Args[1:])
	if err != nil {
		res.Err = err.Error()
	} else {
		res = run(spec)
	}
	b, _ := json.Marshal(res)
	fmt.Println(report.Marker + string(b))
}

func readSpec(args []string) (report.Spec, error) {
	var spec report.Spec
	if len(args) != 1 {
		return spec, errors.New("usage: build-link-probe <spec.json>")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return spec, err
	}
	return spec, json.Unmarshal(b, &spec)
}

// run looks for the markers before it writes any, reads the guest's
// counters before it sends anything, then tries the targets.
func run(spec report.Spec) report.Result {
	res := report.Result{Found: look(), OS: osName()}
	if spec.Mark != "" {
		res.Wrote = mark(spec.Mark)
	}
	var g *report.Guest
	if spec.Guest {
		g = guestBefore()
	}
	gateway, _ := defaultRoute()
	res.Obs = probeAll(spec.Targets, gateway)
	if g != nil {
		guestAfter(g, spec.Sweep)
		res.Guest = g
	}
	return res
}

func look() []string {
	found := []string{}
	for _, p := range report.Markers {
		if _, err := os.Lstat(p); err == nil {
			found = append(found, p)
		}
	}
	return found
}

func mark(token string) map[string]string {
	wrote := map[string]string{}
	for _, p := range report.Markers {
		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err == nil {
			err = os.WriteFile(p, []byte(token), 0o644)
		}
		wrote[p] = ""
		if err != nil {
			wrote[p] = err.Error()
		}
	}
	unix.Sync()
	return wrote
}

func osName() string {
	name := "linux"
	if f, err := os.Open("/etc/os-release"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
				name = strings.Trim(v, `"`)
			}
		}
		f.Close()
	}
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		name += ", kernel " + unix.ByteSliceToString(u.Release[:])
	}
	return name
}

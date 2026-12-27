// Command statement prints what the driver's describe states when it is built
// for a platform of a release, named as <os>/<arch>:
//
//	statement [-version <version>] <os>/<arch>
//
// A release makes a file's registry entry from the file's own describe where it
// can run the file. The Mac's is built on Linux, which cannot, and its entry is
// made from this (docs/releasing.md); a test in cmd/warden-driver-qemu holds
// the two to be the same. It exits 0, 1 for a platform no release has, and 2
// when it is called wrongly.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu"
)

// platforms are the hosts a release has a file for, those docs/installation.md
// names.
var platforms = []string{"darwin/arm64", "linux/amd64", "linux/arm64"}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("statement", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&qemu.Version, "version", qemu.Version, "the driver's version, as make "+
		"build's VERSION")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: statement [-version <version>] <os>/<arch>")
		return 2
	}
	platform := flags.Arg(0)
	if !slices.Contains(platforms, platform) {
		fmt.Fprintf(stderr, "statement: no release has a file for %s: want one of %s\n",
			platform, strings.Join(platforms, ", "))
		return 1
	}
	goos, goarch, _ := strings.Cut(platform, "/")
	st, err := qemu.Statement(goos, goarch)
	if err != nil {
		fmt.Fprintf(stderr, "statement: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err != nil {
		fmt.Fprintf(stderr, "statement: %v\n", err)
		return 1
	}
	return 0
}

//go:build !darwin && !linux

// Command build-link is make build-link: the qemu driver's native proof of
// the build link, which runs on macOS and Linux hosts.
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(buildLink(os.Args[1:], os.Stderr))
}

// buildLink cannot start on this host: it says so and returns 2.
func buildLink(_ []string, stderr io.Writer) int {
	fmt.Fprintln(stderr, refusal)
	return 2
}

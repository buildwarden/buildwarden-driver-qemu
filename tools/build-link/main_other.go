//go:build !darwin && !linux

// Command build-link is make build-link: the qemu driver's native proof of
// the build link, which runs on macOS and Linux hosts.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, refusal)
	os.Exit(2)
}

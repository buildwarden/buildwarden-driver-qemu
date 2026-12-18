//go:build !linux

// Command build-link-probe runs only inside a qemu build's Linux guest.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "build-link-probe runs inside a qemu build's Linux guest")
	os.Exit(2)
}

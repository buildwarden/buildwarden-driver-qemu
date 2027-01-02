package qemu

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/winguest"
)

// isWindowsGuest reports whether the build target is a Windows guest.
func isWindowsGuest(req *driver.BuildRequest) bool {
	return strings.EqualFold(req.GuestOS, "windows")
}

// windowsSeedDir builds the WARDEN seed directory: wardenIO as warden-io.exe,
// plus the first-boot bootstrap the prepared image's startup task runs.
func windowsSeedDir(workDir string, wardenIO []byte, link buildlink.Link) (string, error) {
	seedDir := filepath.Join(workDir, "wardenseed")
	if err := os.MkdirAll(seedDir, 0755); err != nil {
		return "", err
	}

	if err := os.WriteFile(
		filepath.Join(seedDir, "warden-io.exe"), wardenIO, 0755); err != nil {
		return "", fmt.Errorf("writing warden-io.exe to seed: %w", err)
	}

	runPS := filepath.Join(seedDir, "warden-run.ps1")
	if err := os.WriteFile(runPS, []byte(winguest.WardenRunPS1(link)), 0644); err != nil {
		return "", err
	}
	return seedDir, nil
}

// WindowsImagePath is where `warden image prepare --driver qemu --os
// windows` installs the base image for a guest arch ("" = host arch).
func WindowsImagePath(arch string) string {
	if arch == "" {
		arch = runtime.GOARCH
	}
	return filepath.Join(driver.CacheDir(), "images", "windows-"+arch+".qcow2")
}

//go:build guestfiles

package guestfiles

import _ "embed"

// The files make assets wrote here. With the tag and one of them absent, the
// build stops.
var (
	//go:embed warden-io-linux
	linuxWardenIO []byte
	//go:embed warden-io-windows.exe
	windowsWardenIO []byte
	//go:embed vmlinuz
	kernel []byte
	//go:embed initramfs.cpio.gz
	initramfs []byte
	//go:embed link-channel
	stamp []byte
)

var embedded = &Files{LinuxWardenIO: linuxWardenIO, WindowsWardenIO: windowsWardenIO,
	Kernel: kernel, Initramfs: initramfs, Stamp: stamp}

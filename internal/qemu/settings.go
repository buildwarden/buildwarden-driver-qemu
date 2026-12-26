package qemu

import "github.com/buildwarden/buildwarden/driver/drivercmd"

// relayCommands are the commands that read the relay's keys.
var relayCommands = []string{drivercmd.CmdRun, drivercmd.CmdDoctor}

// Settings are the qemu driver's flags and keys
// (specs/driver-contract/v1.md, Configuration): the two common keys of the
// prepared Windows layer, read in [driver.qemu] and then in [driver], each
// with its old name in [vm] read until 1.0; the five of the relay's release
// and its VM's size; and image prepare's flags for Windows media.
var Settings = []drivercmd.Setting{
	{Name: "image-refresh-after", Type: drivercmd.Age,
		Common: "image_refresh_after", Aliases: []string{"vm.image_refresh_after"},
		Commands: []string{drivercmd.CmdRun},
		Usage:    "age at which a prepared Windows layer is refreshed in the background"},
	{Name: "image-min-grace", Type: drivercmd.Age,
		Common: "image_min_grace", Aliases: []string{"vm.image_min_grace"},
		Commands: []string{drivercmd.CmdRun},
		Usage:    "least evaluation grace a prepared Windows layer must still have"},
	{Name: "relay-source", Type: drivercmd.String, Common: "relay_source",
		Commands: relayCommands,
		Usage: "where the relay's release comes from, a path or an https URL " +
			"(default " + defaultRelaySource + ")"},
	{Name: "relay-shapes", Type: drivercmd.StringList, Common: "relay_shapes",
		Commands: relayCommands,
		Usage: "what to take from the relay's release, in order (default [\"" +
			relayEntry + "\"], the one entry this driver runs)"},
	{Name: "relay-verify", Type: drivercmd.String, Common: "relay_verify",
		Commands: relayCommands,
		Usage: "what to check of the relay's release: none (default), manifest or " +
			"sha256:<hex>"},
	{Name: "relay-memory", Type: drivercmd.Int, Common: "relay_memory_mb",
		Commands: relayCommands,
		Usage: "the relay VM's memory in MiB (default and least: what the relay's " +
			"release states)"},
	{Name: "relay-cpus", Type: drivercmd.Int, Common: "relay_cpus",
		Commands: relayCommands,
		Usage: "the relay VM's CPUs, 1 to 32 (default 4, or half this host's, " +
			"rounded up, whichever is lower)"},
	{Name: "force", Type: drivercmd.Bool, Flag: "force",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "re-acquire even if a valid cached copy exists"},
	{Name: "edition", Type: drivercmd.String, Flag: "edition",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "Windows edition / install.wim image name (windows)"},
	{Name: "virtio", Type: drivercmd.String, Flag: "virtio",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "virtio-win driver ISO path or URL (windows)"},
	{Name: "arch", Type: drivercmd.String, Flag: "arch",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "guest arch: arm64 or amd64 (default host arch)"},
	{Name: "keep-vms", Type: drivercmd.Bool, Flag: "keep-vms",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "leave the prepare VM and its disk for inspection"},
}

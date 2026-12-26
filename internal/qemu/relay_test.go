package qemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// settingsOf are command's settings from a config file with body, read
// through the kit as a build reads them, and the file.
func settingsOf(t *testing.T, command, body string) (driver.Settings, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "warden.toml")
	writeFile(t, file, body)
	set, err := drivercmd.ResolveRelay("qemu", Settings,
		drivercmd.RelayKeys{Compatible: []string{relayEntry}}, command, nil, file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return set, file
}

// useHostMemory makes the host's memory n MiB.
func useHostMemory(t *testing.T, n int) {
	t.Helper()
	old := hostMemoryMiB
	hostMemoryMiB = func() (int, error) { return n, nil }
	t.Cleanup(func() { hostMemoryMiB = old })
}

// With nothing set the relay is the pinned release's Linux VM, of which
// nothing is checked (GLOBAL-12) and whose VM's size is the kit's to decide.
// Each key is read from [driver.qemu] before [driver], for run and doctor
// alike, and replaces no default but its own.
func TestRelaySettings(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	byDefaults := relayChoice{source: defaultRelaySource, where: byDefault,
		shapes: relaysource.Preference{Entries: []string{"linux-vm/v1"}, Where: byDefault}}
	if got, err := relaySettings(nil); err != nil || !reflect.DeepEqual(got, byDefaults) {
		t.Errorf("no settings: %+v, %v", got, err)
	}
	for _, command := range []string{drivercmd.CmdRun, drivercmd.CmdDoctor} {
		set, _ := settingsOf(t, command, "")
		if got, err := relaySettings(set); err != nil || !reflect.DeepEqual(got, byDefaults) {
			t.Errorf("%s, nothing set: %+v, %v", command, got, err)
		}

		set, file := settingsOf(t, command, "[driver]\nrelay_source = \"/other\"\n"+
			"relay_verify = \"manifest\"\nrelay_cpus = 3\nrelay_memory_mb = 700\n"+
			"[driver.qemu]\nrelay_source = \"/srv/relay\"\n"+
			"relay_shapes = [\"linux-vm/v1\"]\nrelay_verify = \"sha256:"+digest+"\"\n"+
			"relay_memory_mb = 900\n")
		got, err := relaySettings(set)
		want := relayChoice{source: "/srv/relay", where: "in " + file,
			shapes: relaysource.Preference{Entries: []string{"linux-vm/v1"}, Where: "in " + file},
			check: relaysource.Check{Kind: relaysource.CheckSHA256, Digest: digest,
				Asked: "relay_verify = sha256:" + digest + " in " + file},
			memory: relaysource.VMSetting{Set: true, Value: 900,
				Where: file + " [driver.qemu] relay_memory_mb"},
			cpus: relaysource.VMSetting{Set: true, Value: 3,
				Where: file + " [driver] relay_cpus"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s, the keys set:\n%+v, %v\nwant\n%+v", command, got, err, want)
		}
	}
}

// describe lists the relay's five keys for run and doctor, with no flag, and
// each key's help states its default.
func TestDescribeRelayKeys(t *testing.T) {
	desc, err := Command().Description()
	if err != nil {
		t.Fatal(err)
	}
	help := map[string]string{"driver.relay_source": defaultRelaySource,
		"driver.relay_shapes": `["linux-vm/v1"]`, "driver.relay_verify": "none (default)",
		"driver.relay_memory_mb": "default and least: what the relay's release states",
		"driver.relay_cpus": "1 to 32 (default 4, or half this host's, rounded up, " +
			"whichever is lower)"}
	for _, k := range desc.Keys {
		want, ok := help[k.Key]
		if !ok {
			continue
		}
		delete(help, k.Key)
		if !strings.Contains(k.Usage, want) ||
			!slices.Equal(k.Commands, []string{"run", "doctor"}) {
			t.Errorf("%s for %v: %q does not say %q", k.Key, k.Commands, k.Usage, want)
		}
	}
	if len(help) != 0 {
		t.Errorf("describe lists no %v", help)
	}
	for _, f := range desc.Flags {
		if strings.HasPrefix(f.Name, "relay") {
			t.Errorf("the flag --%s", f.Name)
		}
	}
}

// The relay is asked of the kit for this host's architecture, into the
// build's directory, as the one entry the driver runs.
func TestGetRelayRequest(t *testing.T) {
	hermeticCache(t)
	var got relaysource.Request
	old := getRelay
	getRelay = func(_ context.Context, q relaysource.Request) (*relaysource.Relay, error) {
		q.Log("Downloading")
		got = q
		return nil, errors.New("stop")
	}
	t.Cleanup(func() { getRelay = old })
	c, _ := relaySettings(nil)
	c.check = relaysource.Check{Kind: relaysource.CheckManifest}
	var logged string
	if _, err := c.get(context.Background(), "/w", func(s string) { logged = s }); err == nil {
		t.Error("the kit's error is lost")
	}
	got.Log = nil
	want := relaysource.Request{Source: defaultRelaySource, Where: byDefault,
		Shapes: c.shapes, Compatible: []string{"linux-vm/v1"}, Arch: runtime.GOARCH,
		Check: c.check, Dir: "/w", CacheDir: driver.CacheDir()}
	if !reflect.DeepEqual(got, want) || logged != "Downloading" {
		t.Errorf("asked %+v (logged %q), want %+v", got, logged, want)
	}
}

// The VM's size is what the kit decides from the two keys, the release's
// figure and this driver's two limits; without a relay, a memory nobody set
// is left open, and what is set is judged already.
func TestRelayVMSize(t *testing.T) {
	useHostMemory(t, 2048)
	rel := &relaysource.Relay{Entry: relayEntry, MemoryMiB: 512, Version: "9", Origin: "/r"}
	set := func(n int, where string) relaysource.VMSetting {
		return relaysource.VMSetting{Set: true, Value: n, Where: where}
	}
	halfUp := min(4, (runtime.NumCPU()+1)/2)
	for _, tc := range []struct {
		name  string
		c     relayChoice
		relay *relaysource.Relay
		want  relaysource.VMSize
		msg   string
		fix   string
	}{
		{name: "unset", relay: rel, want: relaysource.VMSize{MemoryMiB: 512, CPUs: halfUp}},
		{name: "unset, before the relay", want: relaysource.VMSize{CPUs: halfUp}},
		{name: "set, at the limits", c: relayChoice{memory: set(2048, "m"), cpus: set(32, "c")},
			relay: rel, want: relaysource.VMSize{MemoryMiB: 2048, CPUs: 32}},
		{name: "too many CPUs", c: relayChoice{cpus: set(128, "f [driver] relay_cpus")},
			msg: "f [driver] relay_cpus: 128 is more than the 32 CPUs that the qemu driver " +
				"gives a relay VM", fix: "set it to 32 or less"},
		{name: "more memory than the host's",
			c: relayChoice{memory: set(65536, "f [driver] relay_memory_mb")},
			msg: "f [driver] relay_memory_mb: 65536 is more than the 2048 MiB that this " +
				"host has", fix: "set it to 2048 or less"},
		{name: "below the release's figure", c: relayChoice{memory: set(256, "f")}, relay: rel,
			msg: "f: 256 MiB is below the floor of 512 MiB, which the relay release 9 from " +
				"/r states for linux-vm/v1", fix: "set it to 512 or more, or remove it to " +
				"use 512"},
	} {
		got, err := tc.c.size(tc.relay)
		if got != tc.want || msg(err) != tc.msg || fix(err) != tc.fix {
			t.Errorf("%s: %+v, %q (%s)", tc.name, got, msg(err), fix(err))
		}
	}
}

// The host's memory is read, on the systems builds run on.
func TestHostMemory(t *testing.T) {
	n, err := physicalMemoryMiB()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if err == nil {
			t.Errorf("%s: %d MiB and no error", runtime.GOOS, n)
		}
		return
	}
	if err != nil || n < 256 {
		t.Errorf("%d MiB, %v", n, err)
	}
}

// onPath puts empty programs of these names, alone, on PATH.
func onPath(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// noKVM is a host without /dev/kvm.
func noKVM(t *testing.T) {
	t.Helper()
	useKVM(t, filepath.Join(t.TempDir(), "none"))
}

func useKVM(t *testing.T, path string) {
	t.Helper()
	old := kvmDevice
	kvmDevice = path
	t.Cleanup(func() { kvmDevice = old })
}

// The probe of run and doctor refuse a relay VM's size this host or the
// driver cannot give, with no relay asked for; and neither looks for a relay
// VM's assets any more.
func TestSizeRefusedBeforeTheRelay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the driver refuses a Windows host first")
	}
	onPath(t, "qemu-system-"+hostQEMUArch(), "qemu-img")
	noKVM(t)
	useHostMemory(t, 2048)
	old := getRelay
	getRelay = func(context.Context, relaysource.Request) (*relaysource.Relay, error) {
		t.Error("the relay was asked for")
		return nil, errors.New("asked")
	}
	t.Cleanup(func() { getRelay = old })
	for body, want := range map[string]string{
		"":                                   "",
		"[driver]\nrelay_cpus = 33\n":        "the 32 CPUs that the qemu driver gives a relay VM",
		"[driver]\nrelay_memory_mb = 4096\n": "the 2048 MiB that this host has",
	} {
		vm := &driver.StartVM{DNS: []string{"9.9.9.9"}}
		run, _ := settingsOf(t, drivercmd.CmdRun, body)
		probe := preflightCommand(context.Background(), &driver.Start{GuestOS: "linux",
			VM: vm, Settings: run})
		doc, _ := settingsOf(t, drivercmd.CmdDoctor, body)
		_, doctor := doctorCommand(context.Background(), &drivercmd.DoctorRequest{VM: vm,
			Settings: doc, Streams: drivercmd.Streams{Stdout: &strings.Builder{}}})
		for name, err := range map[string]error{"probe": probe, "doctor": doctor} {
			if want == "" && err != nil || want != "" && !strings.Contains(msg(err), want) {
				t.Errorf("%s with %q: %v, want %q", name, body, err, want)
			}
		}
	}
}

// A /dev/kvm that is there and cannot be opened is refused, with the fix,
// where QEMU would have failed; one that is absent is not.
func TestKVM(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("KVM is Linux's")
	}
	noKVM(t)
	if err := New().checkKVM(); err != nil {
		t.Errorf("no /dev/kvm: %v", err)
	}
	dir := t.TempDir() // opens for writing for no user, root included
	useKVM(t, dir)
	err := New().checkKVM()
	if msg(err) != dir+" is not usable by this user: is a directory" ||
		fix(err) != "add your user to the kvm group (sudo usermod -aG kvm $USER) and log "+
			"in again" {
		t.Errorf("%q (%s)", msg(err), fix(err))
	}
	onPath(t, "qemu-system-"+hostQEMUArch(), "qemu-img")
	if err := New().Preflight(&driver.BuildRequest{GuestOS: "linux"}); msg(err) == "" ||
		!strings.Contains(msg(err), "is not usable by this user") {
		t.Errorf("the probe: %v", err)
	}
	file := filepath.Join(dir, "kvm")
	writeFile(t, file, "")
	useKVM(t, file)
	if err := New().checkKVM(); err != nil {
		t.Errorf("a /dev/kvm that opens: %v", err)
	}
}

// claimHost is a warden whose claim of the relay ends as claim says; it
// records what the driver reports as exited.
type claimHost struct {
	driver.Host
	claim  func(h *claimHost) error
	exited chan string
}

func (h *claimHost) ClaimRelay(context.Context, driver.RelayStarted) error { return h.claim(h) }

func (h *claimHost) Exited(which driver.ExitedPart, detail string) {
	h.exited <- string(which) + ": " + detail
}

// fakeQEMU is a program in place of the relay's QEMU, which runs script.
func fakeQEMU(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "qemu-system-test")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// startFakeRelay boots a relay whose QEMU is script, with the token "tok",
// and returns what startAndClaimRelay did and the directory of relay.log.
func startFakeRelay(t *testing.T, script string, h *claimHost) (*vmProcess, string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the driver starts no QEMU on Windows")
	}
	relayEnd, buildEnd, err := newLink()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { buildEnd.Close() })
	d := &Driver{Accel: "tcg", QEMUBinary: fakeQEMU(t, script)}
	out := t.TempDir()
	p, err := d.startAndClaimRelay(context.Background(), h, &driver.BuildRequest{},
		relayBoot{workDir: t.TempDir(), logDir: out, token: "tok", relayEnd: relayEnd})
	return p, out, err
}

func relayLogOf(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "relay.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A relay VM that ends before its claim is reported once, with how it ended,
// the last its console said and where the whole of it is, the token replaced
// in both; QEMU's own errors are part of it.
func TestRelayStopsBeforeItsClaim(t *testing.T) {
	for _, tc := range []struct{ name, script, how string }{
		{"a power-off", "echo cmdline tok; echo init: stopped: no lease; exit 0",
			"it powered off"},
		{"a QEMU that refuses to start", "echo cmdline tok; echo init: stopped: no lease >&2; " +
			"exit 1", "QEMU exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := &claimHost{exited: make(chan string, 2)}
			h.claim = func(h *claimHost) error { // warden cancels the claim
				select {
				case got = <-h.exited:
				case <-time.After(20 * time.Second):
				}
				return errors.New("the relay exited before it was claimed")
			}
			_, out, err := startFakeRelay(t, tc.script, h)
			if err == nil {
				t.Error("no error from a relay that was not claimed")
			}
			want := "relay: the relay VM stopped (" + tc.how + "): cmdline <claim token> / " +
				"init: stopped: no lease; its console is in " + filepath.Join(out, "relay.log")
			if got != want {
				t.Errorf("exited %q, want %q", got, want)
			}
			if log := relayLogOf(t, out); log !=
				"cmdline <claim token>\ninit: stopped: no lease\n" {
				t.Errorf("relay.log is %q", log)
			}
			if len(h.exited) != 0 {
				t.Errorf("exited again: %q", <-h.exited)
			}
		})
	}
}

// Once the claim has returned, whichever way, the end of the relay VM, which
// the driver itself brings about, is not reported.
func TestNoExitReportedAfterTheClaim(t *testing.T) {
	const script = "echo relay started; exec sleep 60"
	for name, claim := range map[string]error{"claimed": nil,
		"refused": errors.New("claim refused")} {
		t.Run(name, func(t *testing.T) {
			h := &claimHost{exited: make(chan string, 2),
				claim: func(*claimHost) error { return claim }}
			p, _, err := startFakeRelay(t, script, h)
			if !errors.Is(err, claim) {
				t.Fatalf("%v, want %v", err, claim)
			}
			if p != nil {
				p.stop()
			}
			if len(h.exited) != 0 {
				t.Errorf("exited %q", <-h.exited)
			}
		})
	}
}

// Once the release is here, its figure is the floor: a build whose size is
// below it is refused with no QEMU started, and its work directory removed.
func TestRunRefusesTheSizeBeforeQEMU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the driver refuses a Windows host first")
	}
	hermeticCache(t)
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	binary := "qemu-system-" + hostQEMUArch()
	onPath(t, binary, "qemu-img")
	noKVM(t)
	useHostMemory(t, 2048)
	haveBuildAssets(t)
	old := getRelay
	getRelay = func(_ context.Context, q relaysource.Request) (*relaysource.Relay, error) {
		if q.Dir == "" || !strings.HasPrefix(q.Dir, dir) {
			t.Errorf("the relay's files go to %q, not the build's directory", q.Dir)
		}
		return &relaysource.Relay{Entry: relayEntry, MemoryMiB: 512}, nil
	}
	t.Cleanup(func() { getRelay = old })
	set, _ := settingsOf(t, drivercmd.CmdRun, "[driver]\nrelay_memory_mb = 256\n")
	relay, err := relaySettings(set)
	if err != nil {
		t.Fatal(err)
	}
	d := &Driver{relay: relay, QEMUBinary: fakeQEMU(t, "touch "+started)}
	req := &driver.BuildRequest{GuestOS: "linux", TempDir: dir,
		DNS: addrs("9.9.9.9")}
	_, err = d.Run(context.Background(), req, &driver.Start{BuildID: "b1",
		StateFile: filepath.Join(t.TempDir(), "state"), DiagnosticsDir: dir}, nil)
	if !strings.Contains(msg(err), "256 MiB is below the floor of 512 MiB") {
		t.Errorf("%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Errorf("the build left %v", left)
	}
}

// haveBuildAssets gives the driver its direct-boot assets, with a current
// stamp, and returns their directory.
func haveBuildAssets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := assetsDir
	assetsDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { assetsDir = old })
	writeFile(t, filepath.Join(dir, buildKernel), "k")
	writeFile(t, filepath.Join(dir, buildInitrd), "i")
	writeFile(t, filepath.Join(dir, buildInitrd+".link-channel"), "WARDEN_LINK_CHANNEL=1\n")
	return dir
}

// The direct-boot assets are the driver's own, beside it: with either gone
// they are not found, and a stamp that is not current is refused.
func TestBuildAssetsBesideTheDriver(t *testing.T) {
	dir := haveBuildAssets(t)
	kernel, initrd := filepath.Join(dir, "build-vm-vmlinuz"),
		filepath.Join(dir, "build-vm-initramfs.cpio.gz")
	if k, i, err := New().resolveBuildAssets(); err != nil || k != kernel || i != initrd {
		t.Errorf("%q, %q, %v", k, i, err)
	}
	_ = os.Remove(initrd + ".link-channel")
	if _, _, err := New().resolveBuildAssets(); fix(err) != rebuildDirectBoot {
		t.Errorf("no stamp: %v", err)
	}
	_ = os.Remove(initrd)
	if _, _, err := New().resolveBuildAssets(); !strings.Contains(msg(err),
		"qemu build VM boot assets (kernel + initramfs) not found") ||
		!strings.Contains(fix(err), "make assets") {
		t.Errorf("no initramfs: %q (%s)", msg(err), fix(err))
	}
}

package qemu

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
)

// qimg is a qcow2 file's header as a test writes it.
type qimg struct {
	version             uint32 // 3 when 0
	backing, backingFmt string
	dataFile            string // an external data file's name, "" for none
}

// writeQCOW2 writes a qcow2 header as QEMU's docs/interop/qcow2.txt lays it
// out: enough for the chain check, which reads nothing else.
func writeQCOW2(t *testing.T, path string, q qimg) {
	t.Helper()
	if q.version == 0 {
		q.version = 3
	}
	be := binary.BigEndian
	hdrLen := 104
	if q.version == 2 {
		hdrLen = 72
	}
	b := append([]byte(nil), make([]byte, hdrLen)...)
	be.PutUint32(b[0:], qcow2Magic)
	be.PutUint32(b[4:], q.version)
	be.PutUint32(b[20:], 16)
	be.PutUint64(b[24:], 1<<20)
	if q.version == 3 {
		if q.dataFile != "" {
			be.PutUint64(b[72:], qcow2IncompatDataFile)
		}
		be.PutUint32(b[96:], 4)
		be.PutUint32(b[100:], uint32(hdrLen))
	}
	ext := func(typ uint32, data string) {
		h := make([]byte, 8)
		be.PutUint32(h, typ)
		be.PutUint32(h[4:], uint32(len(data)))
		b = append(append(b, h...), data...)
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
	}
	if q.backingFmt != "" {
		ext(extBackingFormat, q.backingFmt)
	}
	if q.dataFile != "" {
		ext(extDataFile, q.dataFile)
	}
	ext(extEnd, "")
	if q.backing != "" {
		be.PutUint64(b[8:], uint64(len(b)))
		be.PutUint32(b[16:], uint32(len(q.backing)))
		b = append(b, q.backing...)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeRaw(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
}

// linkDeeper makes dir/sub/deeper and dir/lnk, a symbolic link to it, so
// that dir/lnk/.. is dir/sub, as the kernel and QEMU resolve it, where
// cleaning the path lexically gives dir.
func linkDeeper(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("sub", "deeper"), filepath.Join(dir, "lnk")); err != nil {
		t.Fatal(err)
	}
}

// A chain of plain local qcow2 and raw files, by relative and by absolute
// backing names, outside every work directory, is sound; so is one reached
// through a symbolic link, whose relative backing name QEMU takes against
// the link's directory; so is one whose backing name passes through a linked
// directory and "..", judged where QEMU opens it (dir/sub) and not where the
// path cleans to (dir, where it is missing).
func TestJudgeChainSound(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, filepath.Join(dir, "base.raw"))
	writeQCOW2(t, filepath.Join(dir, "mid.qcow2"), qimg{backing: "base.raw",
		backingFmt: "raw"})
	writeQCOW2(t, filepath.Join(dir, "img", "top.qcow2"), qimg{
		backing: filepath.Join(dir, "mid.qcow2"), backingFmt: "qcow2"})
	writeQCOW2(t, filepath.Join(dir, "v2.qcow2"), qimg{version: 2, backing: "mid.qcow2",
		backingFmt: "qcow2"})
	writeQCOW2(t, filepath.Join(dir, "single.qcow2"), qimg{})
	if err := os.Symlink(filepath.Join(dir, "v2.qcow2"),
		filepath.Join(dir, "link.qcow2")); err != nil {
		t.Fatal(err)
	}
	linkDeeper(t, dir)
	writeRaw(t, filepath.Join(dir, "sub", "phys.raw"))
	writeQCOW2(t, filepath.Join(dir, "sub", "phys.qcow2"), qimg{backing: "phys.raw",
		backingFmt: "raw"})
	writeQCOW2(t, filepath.Join(dir, "dotdot.qcow2"), qimg{backing: "lnk/../phys.qcow2",
		backingFmt: "qcow2"})
	for _, top := range []string{"img/top.qcow2", "v2.qcow2", "single.qcow2",
		"link.qcow2", "dotdot.qcow2"} {
		if bad := judgeChain(filepath.Join(dir, top)); bad != nil {
			t.Errorf("%s: %s", top, bad.msg)
		}
	}
}

// refusal is one image whose chain is refused, made in dir, and the part of
// the message that names its cause.
type refusal struct {
	name string
	make func(t *testing.T, dir string) string // returns the image's path
	want string
}

// listener holds an address a backing file names and reports a connection.
type listener struct {
	addr string
	got  chan string
}

func listen(t *testing.T) *listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ln := &listener{addr: l.Addr().String(), got: make(chan string, 8)}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			ln.got <- c.RemoteAddr().String()
			c.Close()
		}
	}()
	return ln
}

func refusals(lis *listener) []refusal {
	top := func(t *testing.T, dir string, q qimg) string {
		p := filepath.Join(dir, "top.qcow2")
		writeQCOW2(t, p, q)
		return p
	}
	return []refusal{
		{"nbd backing", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{backing: "nbd://" + lis.addr + "/disk", backingFmt: "raw"})
		}, `"nbd://` + lis.addr + `/disk", the backing file of `},
		{"http backing", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{backing: "http://" + lis.addr + "/disk.qcow2",
				backingFmt: "qcow2"})
		}, "is not a plain file on this host"},
		{"json backing", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{backing: `json:{"driver":"raw","file":{"driver":` +
				`"nbd","server":{"type":"inet","host":"127.0.0.1"}}}`})
		}, "is not a plain file on this host"},
		{"file: backing", func(t *testing.T, dir string) string {
			writeRaw(t, filepath.Join(dir, "base.raw"))
			return top(t, dir, qimg{backing: "file:" + filepath.Join(dir, "base.raw"),
				backingFmt: "raw"})
		}, "is not a plain file on this host"},
		{"vmdk element", func(t *testing.T, dir string) string {
			writeRaw(t, filepath.Join(dir, "base.vmdk"))
			return top(t, dir, qimg{backing: "base.vmdk", backingFmt: "vmdk"})
		}, "base.vmdk in its backing chain is in vmdk format, and only qcow2 and raw " +
			"are accepted"},
		{"data file", func(t *testing.T, dir string) string {
			writeRaw(t, filepath.Join(dir, "data.raw"))
			return top(t, dir, qimg{dataFile: "data.raw"})
		}, "top.qcow2 has an external data file (data.raw)"},
		{"data file below", func(t *testing.T, dir string) string {
			writeQCOW2(t, filepath.Join(dir, "base.qcow2"), qimg{dataFile: "/dev/sda"})
			return top(t, dir, qimg{backing: "base.qcow2", backingFmt: "qcow2"})
		}, "base.qcow2 in its backing chain has an external data file (/dev/sda)"},
		{"work-directory element", func(t *testing.T, dir string) string {
			writeQCOW2(t, filepath.Join(dir, "warden-qemu-0123abcd-77", "build-overlay.qcow2"),
				qimg{})
			return top(t, dir, qimg{backing: "warden-qemu-0123abcd-77/build-overlay.qcow2",
				backingFmt: "qcow2"})
		}, "build-overlay.qcow2 in its backing chain is in a qemu build's work directory"},
		{"work-directory element by a link", func(t *testing.T, dir string) string {
			wd := filepath.Join(dir, "tmp", "warden-qemu-0123abcd-78")
			writeQCOW2(t, filepath.Join(wd, "build-overlay.qcow2"), qimg{})
			if err := os.Symlink(filepath.Join(wd, "build-overlay.qcow2"),
				filepath.Join(dir, "innocent.qcow2")); err != nil {
				t.Fatal(err)
			}
			return top(t, dir, qimg{backing: "innocent.qcow2", backingFmt: "qcow2"})
		}, "innocent.qcow2 in its backing chain is in a qemu build's work directory ("},
		{"image in a work directory", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "warden-qemu-0123abcd-79", "build-overlay.qcow2")
			writeQCOW2(t, p, qimg{})
			return p
		}, "build-overlay.qcow2 is in a qemu build's work directory"},
		{"backing through a linked directory and ..", func(t *testing.T, dir string) string {
			// lnk/.. is sub, as the kernel resolves it and QEMU opens it,
			// not dir, where a sound decoy lies.
			linkDeeper(t, dir)
			writeQCOW2(t, filepath.Join(dir, "evil.qcow2"), qimg{})
			writeQCOW2(t, filepath.Join(dir, "sub", "evil.qcow2"), qimg{
				backing: "nbd://" + lis.addr + "/evil", backingFmt: "raw"})
			return top(t, dir, qimg{backing: "lnk/../evil.qcow2", backingFmt: "qcow2"})
		}, `"nbd://` + lis.addr + `/evil", the backing file of `},
		{"format QEMU would probe", func(t *testing.T, dir string) string {
			writeRaw(t, filepath.Join(dir, "base.raw"))
			return top(t, dir, qimg{backing: "base.raw"})
		}, "base.raw in its backing chain has no format that "},
		{"named qcow2, raw inside", func(t *testing.T, dir string) string {
			writeRaw(t, filepath.Join(dir, "base.qcow2"))
			return top(t, dir, qimg{backing: "base.qcow2", backingFmt: "qcow2"})
		}, "base.qcow2 in its backing chain is not in qcow2 format, which "},
		{"missing backing file", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{backing: "gone.qcow2", backingFmt: "qcow2"})
		}, "gone.qcow2 in its backing chain: no such file or directory"},
		{"device backing", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{backing: "/dev/null", backingFmt: "raw"})
		}, "/dev/null in its backing chain is not a regular file"},
		{"loop", func(t *testing.T, dir string) string {
			writeQCOW2(t, filepath.Join(dir, "a.qcow2"), qimg{backing: "top.qcow2",
				backingFmt: "qcow2"})
			return top(t, dir, qimg{backing: "a.qcow2", backingFmt: "qcow2"})
		}, "top.qcow2 appears twice in its backing chain"},
		{"not qcow2", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "disk.raw")
			writeRaw(t, p)
			return p
		}, ": not a qcow2 image"},
		{"qcow version 1", func(t *testing.T, dir string) string {
			return top(t, dir, qimg{version: 1})
		}, "qcow2 version 1"},
	}
}

// Each refusal of the chain check names the image, its source, the element
// and the cause, with the fix; and nothing the chain names is connected to.
func TestJudgeImageRefusals(t *testing.T) {
	lis := listen(t)
	for _, r := range refusals(lis) {
		t.Run(r.name, func(t *testing.T) {
			path := r.make(t, t.TempDir())
			_, err := judgeImage(path, sourceImage)
			var fe *driver.FixableError
			if !errors.As(err, &fe) || fe.Fix == "" {
				t.Fatalf("judgeImage = %v, want a fixable error", err)
			}
			prefix := "build image " + path + " (--image): "
			if !strings.HasPrefix(fe.Msg, prefix) || !strings.Contains(fe.Msg, r.want) {
				t.Errorf("message %q, want %q then %q", fe.Msg, prefix, r.want)
			}
			if !strings.Contains(fe.Fix, "qemu-img convert -O qcow2 "+path) {
				t.Errorf("fix %q does not name the conversion of %s", fe.Fix, path)
			}
		})
	}
	select {
	case from := <-lis.got:
		t.Errorf("the listener a backing file names was connected to from %s", from)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestJudgeImageMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone.qcow2")
	_, err := judgeImage(path, sourceFrom)
	var fe *driver.FixableError
	if !errors.As(err, &fe) || fe.Msg != "build image "+path+" (FROM): no such file" ||
		fe.Fix != relativeFix {
		t.Errorf("judgeImage = %#v", err)
	}
}

// Only a FROM argument that starts with "." or "/" is a host path.
func TestIsHostPath(t *testing.T) {
	for from, want := range map[string]bool{"/x.qcow2": true, "./x.qcow2": true,
		"../x.qcow2": true, ".x.qcow2": true, "base.qcow2": false, "alpine:3.21": false,
		"": false, "scratch": false, "dir/x.qcow2": false} {
		if got := isHostPath(from); got != want {
			t.Errorf("isHostPath(%q) = %v, want %v", from, got, want)
		}
	}
}

// fakeDisk replaces the overlay and the seed, which need qemu-img and an ISO
// tool, with files of their names, and gives the driver its guest files.
func fakeDisk(t *testing.T) {
	t.Helper()
	haveGuestFiles(t)
	overlay, seed := createOverlay, linuxSeed
	t.Cleanup(func() { createOverlay, linuxSeed = overlay, seed })
	createOverlay = func(_, path string) error { return os.WriteFile(path, nil, 0o644) }
	linuxSeed = func(workDir string, _ []byte, _ buildlink.Link) (string, string, error) {
		return filepath.Join(workDir, "seed"), filepath.Join(workDir, "seed.iso"), nil
	}
}

// A host-path FROM means exactly what --image with the same path means:
// absolute, ./, ../ and .x alike, the same verdict, the same build VM
// command line, and the same message but for the source it names.
func TestHostPathFromIsImage(t *testing.T) {
	haveFirmware(t)
	fakeDisk(t)
	lis := listen(t)
	sound := func(t *testing.T, dir string) string {
		writeRaw(t, filepath.Join(dir, "base.raw"))
		p := filepath.Join(dir, "top.qcow2")
		writeQCOW2(t, p, qimg{backing: "base.raw", backingFmt: "raw"})
		return p
	}
	cases := append([]refusal{{"sound", sound, ""}}, refusals(lis)...)
	for _, form := range []struct{ name, dir, file string }{
		{"/abs.qcow2", "cwd", "abs.qcow2"},
		{"./here.qcow2", "cwd", "here.qcow2"},
		{"../up.qcow2", ".", "up.qcow2"},
		{".hidden.qcow2", "cwd", ".hidden.qcow2"},
	} {
		for _, r := range cases {
			if r.name == "image in a work directory" {
				continue // its place is the point: it cannot move
			}
			t.Run(form.name+" "+r.name, func(t *testing.T) {
				// The chain is made in the directory the form names, and
				// the image renamed there, so that its relative backing
				// names still mean what they did.
				root := t.TempDir()
				cwd := filepath.Join(root, "cwd")
				if err := os.MkdirAll(cwd, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Chdir(cwd)
				dir := filepath.Join(root, form.dir)
				at := filepath.Join(dir, form.file)
				if err := os.Rename(r.make(t, dir), at); err != nil {
					t.Fatal(err)
				}
				ref := form.name
				if ref == "/abs.qcow2" {
					ref = at
				}
				imgRes, imgErr := hostImage(&driver.BuildRequest{Image: ref})
				fromRes, fromErr := hostImage(&driver.BuildRequest{BaseImage: ref})
				if imgRes != fromRes {
					t.Errorf("--image gives %q, FROM %q", imgRes, fromRes)
				}
				if msg(imgErr) != strings.Replace(msg(fromErr), "(FROM)", "(--image)", 1) ||
					fix(imgErr) != fix(fromErr) {
					t.Errorf("--image: %q (%s)\nFROM:    %q (%s)", msg(imgErr), fix(imgErr),
						msg(fromErr), fix(fromErr))
				}
				if (imgErr == nil) != (r.want == "") {
					t.Errorf("verdict %v, want a refusal: %v", imgErr, r.want != "")
				}
				if imgErr == nil {
					workDir := filepath.Join(t.TempDir(), "warden-qemu-x-1")
					a, b := commandLine(t, workDir, ref, ""), commandLine(t, workDir, "", ref)
					if !slices.Equal(a, b) {
						t.Errorf("build VM command lines differ:\n%q\n%q", a, b)
					}
				}
			})
		}
	}
}

func msg(err error) string {
	var fe *driver.FixableError
	if errors.As(err, &fe) {
		return fe.Msg
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func fix(err error) string {
	var fe *driver.FixableError
	if errors.As(err, &fe) {
		return fe.Fix
	}
	return ""
}

// commandLine is the build VM's command line for a Linux build with image
// and base (FROM), in workDir.
func commandLine(t *testing.T, workDir, image, base string) []string {
	t.Helper()
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	d := &Driver{Accel: "tcg", QEMUBinary: "qemu-system-test"}
	cfg, err := d.resolveBuildVMConfig(&driver.BuildRequest{Image: image, BaseImage: base,
		GuestOS: "linux"}, workDir)
	if err != nil {
		t.Fatal(err)
	}
	args := d.buildVMCommand(cfg, workDir, os.NewFile(101, "build link")).Args
	return append(append([]string{}, args...), "base="+cfg.BaseImage)
}

// --image is the image beside a FROM that is not a host path; beside one that
// is, the build is refused; a bare name is never a path, even with that file
// in the directory warden runs in.
func TestImageBesideFrom(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeQCOW2(t, filepath.Join(dir, "base.qcow2"), qimg{})
	img := filepath.Join(dir, "base.qcow2")

	got, err := hostImage(&driver.BuildRequest{Image: img, BaseImage: "alpine:3.21"})
	if err != nil || got != img {
		t.Errorf("--image beside a catalog FROM: %q, %v; want %q", got, err, img)
	}
	got, err = hostImage(&driver.BuildRequest{BaseImage: "base.qcow2"})
	if err != nil || got != "" {
		t.Errorf("FROM base.qcow2: %q, %v; want no host image", got, err)
	}
	_, err = hostImage(&driver.BuildRequest{Image: img, BaseImage: "./base.qcow2"})
	if msg(err) != "--image "+img+" and the Containerfile's FROM ./base.qcow2 both name "+
		"the build's image" || fix(err) != "drop --image, or the host path from the FROM line" {
		t.Errorf("--image beside a host-path FROM: %q (%s)", msg(err), fix(err))
	}
}

// Every refusal of the image, the knobs and the host comes in the probe and
// in run before a work directory or an overlay exists.
func TestRefusalsComeFirst(t *testing.T) {
	lis := listen(t)
	type setup func(t *testing.T, req *driver.BuildRequest)
	cases := map[string]setup{
		"vnc": func(t *testing.T, _ *driver.BuildRequest) {
			t.Setenv("WARDEN_QEMU_BUILD_VNC", "127.0.0.1:1")
		},
		"monitor": func(t *testing.T, _ *driver.BuildRequest) {
			t.Setenv("WARDEN_QEMU_BUILD_MONITOR", "/tmp/m.sock")
		},
		"image and FROM": func(t *testing.T, req *driver.BuildRequest) {
			p := filepath.Join(t.TempDir(), "a.qcow2")
			writeQCOW2(t, p, qimg{})
			req.Image, req.BaseImage = p, p
		},
		"missing FROM": func(_ *testing.T, req *driver.BuildRequest) {
			req.BaseImage = "/nonexistent/base.qcow2"
		},
	}
	for _, r := range refusals(lis) {
		cases["--image "+r.name] = func(t *testing.T, req *driver.BuildRequest) {
			req.Image = r.make(t, t.TempDir())
		}
		cases["FROM "+r.name] = func(t *testing.T, req *driver.BuildRequest) {
			req.BaseImage = r.make(t, t.TempDir())
		}
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("WARDEN_QEMU_BUILD_VNC", "")
			t.Setenv("WARDEN_QEMU_BUILD_MONITOR", "")
			root := filepath.Join(t.TempDir(), "tmp")
			req := &driver.BuildRequest{GuestOS: "linux", TempDir: root}
			set(t, req)
			if err := New().Preflight(req); fix(err) == "" {
				t.Errorf("probe: %v, want a fixable refusal", err)
			}
			state := filepath.Join(t.TempDir(), "state")
			_, err := New().Run(context.Background(), req, &driver.Start{BuildID: "b1",
				StateFile: state}, nil)
			if fix(err) == "" {
				t.Errorf("run: %v, want a fixable refusal", err)
			}
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("run made %s (%v) before it refused", root, err)
			}
			if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("run saved its state before it refused")
			}
		})
	}
}

// Only Windows is refused, with the fix that names the hyperv driver.
func TestHostRefusal(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		if err := hostRefusal(goos); err != nil {
			t.Errorf("%s: %v", goos, err)
		}
	}
	err := hostRefusal("windows")
	if msg(err) != "the qemu driver runs builds on macOS and Linux only: on Windows it "+
		"cannot give the build VM its link to the relay as an inherited socket" ||
		fix(err) != "use the hyperv driver on Windows (--driver hyperv)" {
		t.Errorf("windows: %q (%s)", msg(err), fix(err))
	}
}

// Each debug knob set and not empty is refused, naming each one set.
func TestKnobRefusal(t *testing.T) {
	for _, tc := range []struct {
		env       map[string]string
		msg, fix  string
		refusesIt bool
	}{
		{env: map[string]string{}},
		{env: map[string]string{"WARDEN_QEMU_BUILD_VNC": ""}},
		{env: map[string]string{"WARDEN_QEMU_BUILD_VNC": "unix:v.sock"}, refusesIt: true,
			msg: "WARDEN_QEMU_BUILD_VNC is set: a VNC display reaches into the build VM " +
				"from the host, which the build link does not allow",
			fix: "unset WARDEN_QEMU_BUILD_VNC"},
		{env: map[string]string{"WARDEN_QEMU_BUILD_MONITOR": "m.sock"}, refusesIt: true,
			msg: "WARDEN_QEMU_BUILD_MONITOR is set: a QEMU monitor reaches into the build " +
				"VM from the host, which the build link does not allow",
			fix: "unset WARDEN_QEMU_BUILD_MONITOR"},
		{env: map[string]string{"WARDEN_QEMU_BUILD_VNC": "127.0.0.1:1",
			"WARDEN_QEMU_BUILD_MONITOR": "m.sock"}, refusesIt: true,
			msg: "WARDEN_QEMU_BUILD_VNC and WARDEN_QEMU_BUILD_MONITOR are set: a VNC " +
				"display and a QEMU monitor reach into the build VM from the host, which " +
				"the build link does not allow",
			fix: "unset WARDEN_QEMU_BUILD_VNC and WARDEN_QEMU_BUILD_MONITOR"},
	} {
		err := knobRefusal(func(k string) string { return tc.env[k] })
		if (err != nil) != tc.refusesIt || msg(err) != tc.msg || fix(err) != tc.fix {
			t.Errorf("%v: %q (%s)", tc.env, msg(err), fix(err))
		}
	}
}

// The chain check reads what qemu-img itself writes the same way: a chain
// of two with a relative backing name, a data file and an nbd: backing made
// without opening it (-u). It runs where qemu-img is on PATH.
func TestJudgeQEMUImgImages(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img is not on PATH")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("qemu-img", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("qemu-img %v: %s %v", args, out, err)
		}
	}
	run("create", "-f", "raw", "base.raw", "1M")
	run("create", "-f", "qcow2", "-b", "base.raw", "-F", "raw", "mid.qcow2")
	run("create", "-f", "qcow2", "-b", "mid.qcow2", "-F", "qcow2", "top.qcow2")
	run("create", "-f", "qcow2", "-o", "data_file=data.raw", "data.qcow2", "1M")
	run("create", "-f", "qcow2", "-u", "-b", "nbd://127.0.0.1:1/disk", "-F", "raw",
		"nbd.qcow2", "1M")
	if bad := judgeChain(filepath.Join(dir, "top.qcow2")); bad != nil {
		t.Errorf("top.qcow2: %s", bad.msg)
	}
	// Through a linked directory and "..", QEMU opens sub/evil.qcow2 (whose
	// backing is phys.raw), not the decoy evil.qcow2 the cleaned path names
	// (whose backing is decoy.raw); the check judges the same file.
	linkDeeper(t, dir)
	run("create", "-f", "raw", "sub/phys.raw", "1M")
	run("create", "-f", "qcow2", "-b", "phys.raw", "-F", "raw", "sub/evil.qcow2")
	run("create", "-f", "qcow2", "-u", "-b", "decoy.raw", "-F", "raw", "evil.qcow2", "1M")
	run("create", "-f", "qcow2", "-u", "-b", "lnk/../evil.qcow2", "-F", "qcow2",
		"dotdot.qcow2", "1M")
	info := exec.Command("qemu-img", "info", "--backing-chain", "-U", "dotdot.qcow2")
	info.Dir = dir
	if out, err := info.CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "backing file: phys.raw") {
		t.Errorf("qemu-img info of dotdot.qcow2 (%v) does not read sub/evil.qcow2:\n%s",
			err, out)
	}
	if bad := judgeChain(filepath.Join(dir, "dotdot.qcow2")); bad != nil {
		t.Errorf("dotdot.qcow2: %s", bad.msg)
	}
	for name, want := range map[string]string{
		"data.qcow2": "has an external data file (data.raw)",
		"nbd.qcow2":  `"nbd://127.0.0.1:1/disk", the backing file of `,
	} {
		bad := judgeChain(filepath.Join(dir, name))
		if bad == nil || !strings.Contains(bad.msg, want) {
			t.Errorf("%s: %v, want %q", name, bad, want)
		}
	}
}

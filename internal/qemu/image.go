package qemu

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// A build's image file on the host is the one --image names, else the one a
// Containerfile's FROM names when its argument is a host path. Either is
// judged the same way before anything of the build exists (docs/driver.md,
// "The build link"): its backing chain, read element by element as files,
// must be plain local qcow2 or raw files, none with an external data file
// and none in a qemu build's work directory. Past that check the chain is
// only read, as a cached image is.

// The sources of a build's image file, as its refusals name them.
const (
	sourceImage = "--image"
	sourceFrom  = "FROM"
)

// maxChain is the most elements a backing chain judged here may have.
const maxChain = 16

// isHostPath reports whether a FROM argument is a host path: one that starts
// with "." or "/", which no image reference does. A bare name (base.qcow2)
// never is.
func isHostPath(from string) bool {
	return strings.HasPrefix(from, ".") || strings.HasPrefix(from, "/")
}

// hostImage returns the absolute path of the build's image file on the host,
// --image or else a host-path FROM, once its chain is judged; "" when the
// build names neither, and its image (a catalog FROM, direct boot or the
// prepared Windows layer) is resolved as before. --image beside a host-path
// FROM is refused; --image beside any other FROM is the image.
func hostImage(req *driver.BuildRequest) (string, error) {
	fromPath := isHostPath(req.BaseImage)
	switch {
	case req.Image != "" && fromPath:
		return "", driver.Fixable("drop --image, or the host path from the FROM line",
			"--image %s and the Containerfile's FROM %s both name the build's image",
			req.Image, req.BaseImage)
	case req.Image != "":
		return judgeImage(req.Image, sourceImage)
	case fromPath:
		return judgeImage(req.BaseImage, sourceFrom)
	}
	return "", nil
}

// judgeImage judges the image file path, named by source, and returns its
// absolute path. A relative path is the directory warden runs in's, which
// the driver shares.
func judgeImage(path, source string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", driver.Fixable(relativeFix, "build image %s (%s): %v", path, source,
			err)
	}
	if _, err := os.Stat(abs); errors.Is(err, fs.ErrNotExist) {
		return "", driver.Fixable(relativeFix, "build image %s (%s): no such file", path,
			source)
	}
	if bad := judgeChain(abs); bad != nil {
		return "", driver.Fixable(bad.fix(path),
			"build image %s (%s): %s", path, source, bad.msg)
	}
	return abs, nil
}

// relativeFix is the fix of an image path that names no file.
const relativeFix = "correct the path (a relative path is taken against the directory " +
	"warden runs in)"

// chainFault is what is wrong with an image's chain.
type chainFault struct {
	msg string
	// notQCOW2 is set when the image itself is not qcow2, whose fix is to
	// convert it; workDir when an element is in a qemu build's work directory.
	notQCOW2, workDir bool
}

func (c *chainFault) fix(path string) string {
	switch {
	case c.notQCOW2:
		return "qemu-img convert -O qcow2 " + path + " <new file>"
	case c.workDir:
		return "pass a single local file outside any work directory, which qemu-img " +
			"convert -O qcow2 " + path + " <new file> makes"
	}
	return "pass a single local file, which qemu-img convert -O qcow2 " + path +
		" <new file> makes"
}

func fault(format string, args ...any) *chainFault {
	return &chainFault{msg: fmt.Sprintf(format, args...)}
}

// element is one file of a backing chain: its name as its parent's header
// gives it (the image's own absolute path for the first), the path QEMU
// opens it by, and the format its parent names ("" for none).
type element struct {
	name, path, format string
	// parent is the element that names this one, "" for the image.
	parent string
}

// what is how a refusal names e.
func (e element) what() string {
	if e.parent == "" {
		return e.path
	}
	return e.path + " in its backing chain"
}

// judgeChain reads the chain of the qcow2 file top, an absolute path, one
// element at a time, opening each file only once its name has been judged,
// and returns what is wrong, or nil.
func judgeChain(top string) *chainFault {
	e := element{name: top, path: top}
	seen := map[string]bool{}
	for n := 0; ; n++ {
		if n == maxChain {
			return fault("its backing chain has more than %d elements", maxChain)
		}
		real, bad := judgeName(e)
		if bad != nil {
			return bad
		}
		if seen[real] {
			return fault("%s appears twice in its backing chain", e.path)
		}
		seen[real] = true
		next, bad := judgeFile(e, real)
		if bad != nil || next == nil {
			return bad
		}
		e = *next
	}
}

// judgeName judges an element before it is opened: a plain path, to a regular
// file, outside every qemu build's work directory, symbolic links resolved.
// It returns the resolved path.
func judgeName(e element) (string, *chainFault) {
	if e.parent != "" && !plainPath(e.name) {
		return "", fault("%q, the backing file of %s, is not a plain file on this host",
			e.name, e.parent)
	}
	real, err := filepath.EvalSymlinks(e.path)
	if err != nil {
		return "", fault("%s: %v", e.what(), unwrapPath(err))
	}
	if dir, ok := workDirOf(real); ok {
		return "", &chainFault{workDir: true,
			msg: fmt.Sprintf("%s is in a qemu build's work directory (%s)", e.what(),
				dir)}
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", fault("%s: %v", e.what(), unwrapPath(err))
	}
	if !fi.Mode().IsRegular() {
		return "", fault("%s is not a regular file", e.what())
	}
	return real, nil
}

// unwrapPath is err without the path an *fs.PathError repeats.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// plainPath reports whether QEMU takes a backing file name as a path on the
// host: not empty, no NUL, and no protocol prefix, which QEMU sees where a
// ':' comes before any '/' (nbd:, http:, json:, file: alike).
func plainPath(name string) bool {
	if name == "" || strings.ContainsRune(name, 0) {
		return false
	}
	i := strings.IndexAny(name, ":/")
	return i < 0 || name[i] != ':'
}

// workDirOf returns the directory of path that is a qemu build's work
// directory (warden-qemu-<id>-<random>, under any temporary root), if any.
func workDirOf(path string) (string, bool) {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		name := filepath.Base(dir)
		if rest, ok := strings.CutPrefix(name, "warden-qemu-"); ok &&
			strings.Contains(rest, "-") {
			return dir, true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", false
		}
	}
}

// judgeFile opens the element at real, judges it in the format QEMU opens it
// in and returns the next element of the chain, or nil at its end.
func judgeFile(e element, real string) (*element, *chainFault) {
	switch {
	case e.parent == "":
		// The image: the overlay names it qcow2, so its header must be.
	case e.format == "":
		return nil, fault("%s has no format that %s names for it, so QEMU would "+
			"probe it", e.what(), e.parent)
	case e.format != "qcow2" && e.format != "raw":
		return nil, fault("%s is in %s format, and only qcow2 and raw are accepted",
			e.what(), e.format)
	}
	if e.format == "raw" {
		return nil, nil // raw names no other file
	}
	h, err := readQCOW2(real)
	switch {
	case errors.Is(err, errNotQCOW2) && e.parent == "":
		return nil, &chainFault{notQCOW2: true, msg: "not a qcow2 image"}
	case errors.Is(err, errNotQCOW2):
		return nil, fault("%s is not in qcow2 format, which %s names for it", e.what(),
			e.parent)
	case err != nil:
		return nil, fault("%s: %v", e.what(), err)
	case h.dataFile:
		name := h.dataFileName
		if name == "" {
			name = "unnamed"
		}
		return nil, fault("%s has an external data file (%s)", e.what(), name)
	case h.backing == "":
		return nil, nil
	}
	next := element{name: h.backing, path: h.backing, format: h.backingFormat,
		parent: e.path}
	if !filepath.IsAbs(next.path) {
		next.path = combine(e.path, next.path)
	}
	return &next, nil
}

// combine returns the path QEMU opens a relative backing file name by: the
// path of the file that names it, as it was opened, up to its last
// separator, then the name, uncleaned (QEMU's path_combine). The kernel
// resolves each ".." in it after the links before it, as judgeName's
// filepath.EvalSymlinks does; cleaning it first would judge another file
// than QEMU opens when a link to a directory precedes a "..".
func combine(parent, name string) string {
	i := strings.LastIndexAny(parent, "/"+string(filepath.Separator))
	return parent[:i+1] + name
}

// qcow2Header is what the chain check reads of a qcow2 header.
type qcow2Header struct {
	backing, backingFormat string
	dataFile               bool
	dataFileName           string
}

var errNotQCOW2 = errors.New("not a qcow2 image")

// The qcow2 header (QEMU's docs/interop/qcow2.txt).
const (
	qcow2Magic          = 0x514649fb // "QFI\xfb"
	qcow2V2HeaderLength = 72
	// incompatible feature bit 2: an external data file.
	qcow2IncompatDataFile = 1 << 2
	extEnd                = 0x00000000
	extBackingFormat      = 0xe2792aca
	extDataFile           = 0x44415441
	maxBackingName        = 1023
	maxHeader             = 1 << 16
)

// readQCOW2 reads the header of the qcow2 file at path, opening that file
// alone, as a file.
func readQCOW2(path string) (qcow2Header, error) {
	var h qcow2Header
	f, err := os.OpenFile(path, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return h, unwrapPath(err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return h, errors.New("not a regular file")
	}
	buf := make([]byte, maxHeader)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return h, err
	}
	return parseQCOW2(buf[:n], func(off int64, size int) ([]byte, error) {
		b := make([]byte, size)
		_, err := f.ReadAt(b, off)
		return b, err
	})
}

// parseQCOW2 parses a qcow2 header from its first bytes, reading the backing
// file name with readAt when it lies beyond them.
func parseQCOW2(b []byte, readAt func(off int64, size int) ([]byte, error)) (qcow2Header,
	error) {
	var h qcow2Header
	be := binary.BigEndian
	if len(b) < qcow2V2HeaderLength || be.Uint32(b) != qcow2Magic {
		return h, errNotQCOW2
	}
	version := be.Uint32(b[4:])
	if version != 2 && version != 3 {
		return h, fmt.Errorf("qcow2 version %d, where QEMU's qcow2 is 2 or 3", version)
	}
	extStart := uint64(qcow2V2HeaderLength)
	if version == 3 {
		if len(b) < 104 {
			return h, errors.New("its qcow2 header is cut short")
		}
		h.dataFile = be.Uint64(b[72:])&qcow2IncompatDataFile != 0
		extStart = uint64(be.Uint32(b[100:]))
	}
	if err := parseExtensions(b, extStart, &h); err != nil {
		return h, err
	}
	off, size := be.Uint64(b[8:]), be.Uint32(b[16:])
	if off == 0 || size == 0 {
		return h, nil
	}
	if size > maxBackingName {
		return h, fmt.Errorf("its backing file name is %d bytes, more than QEMU takes",
			size)
	}
	name, err := readAt(int64(off), int(size))
	if err != nil {
		return h, fmt.Errorf("its backing file name: %w", err)
	}
	h.backing = string(name)
	return h, nil
}

// parseExtensions reads the header extensions from start: the backing file's
// format and the external data file's name.
func parseExtensions(b []byte, start uint64, h *qcow2Header) error {
	be := binary.BigEndian
	for off := start; ; {
		if off+8 > uint64(len(b)) {
			return errors.New("its qcow2 header extensions run past its header")
		}
		typ, n := be.Uint32(b[off:]), uint64(be.Uint32(b[off+4:]))
		data := off + 8
		if data+n > uint64(len(b)) {
			return errors.New("its qcow2 header extensions run past its header")
		}
		switch typ {
		case extEnd:
			return nil
		case extBackingFormat:
			h.backingFormat = string(bytes.TrimRight(b[data:data+n], "\x00"))
		case extDataFile:
			h.dataFile = true
			h.dataFileName = string(bytes.TrimRight(b[data:data+n], "\x00"))
		}
		off = data + (n+7)/8*8
	}
}

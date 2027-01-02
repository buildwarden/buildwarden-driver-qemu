package qemu

import (
	"context"
	"os"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
)

// An update puts a new file in place of a prepared image by a rename, while
// another build may be starting from it: that build's record is made from one
// file, and its QEMU opens the path later. So the files a build boots are
// identified before they are recorded, and looked at again once its QEMU has
// opened them, after which a new file at the path does not reach it.

// bootFile is a file a build boots, as it was when it was identified.
type bootFile struct {
	path string
	was  os.FileInfo
}

// identify takes the identity of each of paths.
func identify(paths ...string) ([]bootFile, error) {
	var out []bootFile
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, driver.Fixable("", "build image: %v", err)
		}
		out = append(out, bootFile{path: p, was: fi})
	}
	return out, nil
}

// replaced is the error of a build one of whose files is another now. A file
// that is gone is left for QEMU to report, when it had not opened it yet.
func replaced(files []bootFile) error {
	for _, f := range files {
		now, err := os.Stat(f.path)
		if err != nil || os.SameFile(f.was, now) && f.was.Size() == now.Size() &&
			f.was.ModTime().Equal(now.ModTime()) {
			continue
		}
		what := linuxguest.ImageName(f.path)
		if what == "" {
			what = f.path
		}
		return driver.Fixable("run the build again",
			"the image %s was replaced while this build was starting", what)
	}
	return nil
}

// How long a QEMU is given to open its disks. It does so before its machine
// runs, whose firmware then writes to the console; what comes first may be a
// warning of QEMU's own, which it can write shortly before. A machine that
// writes nothing is judged at bootSilent.
const (
	bootSettle = time.Second
	bootSilent = 10 * time.Second
)

// opened waits until p's QEMU has opened its disks, has ended, or ctx ends.
func (p *vmProcess) opened(ctx context.Context) {
	wait := func(first <-chan struct{}, limit time.Duration) {
		t := time.NewTimer(limit)
		defer t.Stop()
		select {
		case <-first:
		case <-p.done:
		case <-t.C:
		case <-ctx.Done():
		}
	}
	wait(p.console.first, bootSilent)
	wait(nil, bootSettle)
}

// waitForStop waits for warden's stop, or for a sign that vm boots another file
// than one of files, which is its error.
func waitForStop(ctx context.Context, host driver.Host, vm stopper, files []bootFile) error {
	ctx, cancel := context.WithCancel(ctx)
	found := make(chan error, 1)
	go func() {
		if p, ok := vm.(interface{ opened(ctx context.Context) }); ok {
			p.opened(ctx)
		}
		var err error
		if ctx.Err() == nil { // else the build is over
			err = replaced(files)
		}
		found <- err
		if err != nil {
			cancel()
		}
	}()
	host.Wait(ctx)
	cancel()
	return <-found
}

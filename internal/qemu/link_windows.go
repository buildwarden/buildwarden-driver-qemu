//go:build windows

package qemu

import (
	"errors"
	"os"
)

// openNoBlock is nothing on Windows, which is no host the driver runs builds
// on (hostRefusal).
const openNoBlock = 0

// newLink cannot make an inheritable socket pair on Windows; Preflight
// refuses the host before a build gets here.
func newLink() (relayEnd, buildEnd *os.File, err error) {
	return nil, nil, errors.New("the qemu driver makes no build link on Windows")
}

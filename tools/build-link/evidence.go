package main

import (
	"os"
	"path/filepath"
	"time"
)

// evidenceDir makes the run's evidence directory and returns its absolute
// path: out when it is given, else dist/build-link-evidence/<UTC time>/
// under the directory the program runs in (the repository's, from make).
func evidenceDir(out string, now time.Time) (string, error) {
	if out == "" {
		out = filepath.Join("dist", "build-link-evidence",
			now.UTC().Format("20060102T150405Z"))
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	return abs, os.MkdirAll(abs, 0o755)
}

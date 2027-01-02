//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo makes, in a new directory that becomes the working directory, every
// file the run needs (empty), and empties PATH; it returns the directory.
func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", t.TempDir())
	for name := range needed {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// cannotStart runs the program with args and checks that it exits 2, says
// want on standard error and starts nothing: no evidence directory.
func cannotStart(t *testing.T, args []string, want string) {
	t.Helper()
	var stderr bytes.Buffer
	if code := buildLink(args, &stderr); code != 2 {
		t.Errorf("%v: exit %d, want 2 (%s)", args, code, stderr.String())
	}
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("%v: stderr %q, want %q", args, stderr.String(), want)
	}
	if _, err := os.Stat(filepath.Join("dist", "build-link-evidence")); err == nil {
		t.Errorf("%v: the evidence directory was made", args)
	}
}

// make build-link exits 2, "cannot start", before it starts anything: for an
// argument or a flag it does not take, for each file it needs that is
// missing, naming what makes it, and for a warden-driver-qemu on PATH.
func TestCannotStart(t *testing.T) {
	repo(t)
	cannotStart(t, []string{"extra"}, "build-link: unexpected arguments [extra]")
	cannotStart(t, []string{"-nosuch"}, "flag provided but not defined: -nosuch")
	for _, name := range sortedKeys(needed) {
		if err := os.Rename(name, name+".away"); err != nil {
			t.Fatal(err)
		}
		cannotStart(t, nil, "build-link: "+name+" is missing: run "+needed[name]+
			" in the repository")
		if err := os.Rename(name+".away", name); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	onPath := filepath.Join(bin, "warden-driver-qemu")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	cannotStart(t, nil, "build-link: "+onPath+" is on PATH, and warden would run it "+
		"before dist/'s: remove its directory from PATH")
}

// With every file it needs and nothing on PATH, the run starts: its paths
// are dist/'s, and its evidence directory holds results.txt.
func TestStart(t *testing.T) {
	dir := repo(t)
	out := filepath.Join(t.TempDir(), "evidence")
	p, err := start(out)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	real := func(path string) string {
		t.Helper()
		r, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if real(p.warden) != real(filepath.Join(dir, "dist", "warden")) ||
		real(p.probe) != real(filepath.Join(dir, "dist", "build-link-probe")) ||
		p.out != out {
		t.Errorf("start = warden %s, probe %s, out %s", p.warden, p.probe, p.out)
	}
	if _, err := os.Stat(filepath.Join(out, "results.txt")); err != nil {
		t.Errorf("results.txt: %v", err)
	}
}

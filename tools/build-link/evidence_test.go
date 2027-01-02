package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestEvidenceDir: without -out the evidence goes to
// dist/build-link-evidence/<UTC time>, beside a built dist/build-link; with
// -out it goes there.
func TestEvidenceDir(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	if err := os.Mkdir("dist", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("dist", "build-link"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 16, 37, 41, 0, time.FixedZone("CET", 3600))
	got, err := evidenceDir("", now)
	if err != nil {
		t.Fatalf("the default: %v", err)
	}
	real, _ := filepath.EvalSymlinks(repo)
	want := filepath.Join(real, "dist", "build-link-evidence", "20261218T153741Z")
	if g, _ := filepath.EvalSymlinks(got); g != want {
		t.Errorf("default %s, want %s", got, want)
	}
	given, err := evidenceDir(filepath.Join("out", "run"), now)
	if err != nil {
		t.Fatalf("-out: %v", err)
	}
	if fi, err := os.Stat(given); err != nil || !fi.IsDir() || !filepath.IsAbs(given) {
		t.Errorf("-out %s not made, or not absolute: %v", given, err)
	}
}

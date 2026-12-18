//go:build !darwin && !linux

package main

import (
	"bytes"
	"strings"
	"testing"
)

// On a host but macOS and Linux, make build-link cannot start: exit 2, with
// the refusal.
func TestCannotStartHere(t *testing.T) {
	var stderr bytes.Buffer
	if code := buildLink(nil, &stderr); code != 2 ||
		strings.TrimSpace(stderr.String()) != refusal {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
}

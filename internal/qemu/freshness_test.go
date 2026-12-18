package qemu

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// A due Windows layer refresh reports a lock error or a failed start with
// the error and the command that refreshes by hand, and a started one with
// the existing line; the build goes on in every case.
func TestEnsureFreshWindowsLayerReports(t *testing.T) {
	const ga = "amd64"
	layer := PreparedLayer{
		PreparedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		GraceEnd:   time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339),
	}
	req := &driver.BuildRequest{ImageRefreshAfter: time.Minute}
	freeLock := func(string) (func(), bool, error) { return func() {}, true, nil }
	notStarted := func(cause string) string {
		return "[warden] prepared Windows layer is 2h old, and its background " +
			"refresh did not start: " + cause + "; run `" + prepareFix(ga) +
			"` to refresh it\n"
	}
	tests := []struct {
		name     string
		lock     func(string) (func(), bool, error)
		startErr error
		want     string
		started  bool
	}{
		{
			name:     "start fails",
			lock:     freeLock,
			startErr: errors.New("exec format error"),
			want:     notStarted("exec format error"),
			started:  true,
		},
		{
			name: "lock fails",
			lock: func(string) (func(), bool, error) {
				return nil, false, errors.New("lock dir unwritable")
			},
			want: notStarted("lock dir unwritable"),
		},
		{
			name: "starts",
			lock: freeLock,
			want: "[warden] prepared Windows layer is 2h old; refreshing it in the " +
				"background (log: ",
			started: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hermeticCache(t)
			var started *refresh
			origStart, origLock := startRefresh, tryHostLock
			t.Cleanup(func() { startRefresh, tryHostLock = origStart, origLock })
			tryHostLock = tt.lock
			startRefresh = func(r refresh) error {
				started = &r
				return tt.startErr
			}

			var out bytes.Buffer
			if err := ensureFreshWindowsLayer(layer, ga, req, "", &out); err != nil {
				t.Fatalf("ensureFreshWindowsLayer: %v", err)
			}
			if !strings.HasPrefix(out.String(), tt.want) {
				t.Errorf("output = %q, want it to start %q", out.String(), tt.want)
			}
			if tt.started && (started == nil ||
				!slices.Equal(started.args, []string{"image-prepare"})) {
				t.Errorf("started %+v, want the driver's image-prepare", started)
			}
			if !tt.started && started != nil {
				t.Errorf("started %+v after a lock error", started)
			}
		})
	}
}

// A due refresh starts this driver's own executable, with no search, as
// image-prepare: its request, on standard input, is the contract's for a
// Windows layer of the arch with the run's config file; its result goes to
// the file WARDEN_DRIVER_RESULT names, and it is given no request file.
func TestRefreshRunsTheDriversOwnImagePrepare(t *testing.T) {
	hermeticCache(t)
	t.Setenv(drivercmd.EnvRequest, "/elsewhere/request.json")
	t.Setenv(drivercmd.EnvResult, "/elsewhere/result.json")
	const ga = "arm64"
	layer := PreparedLayer{
		PreparedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		GraceEnd:   time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339),
	}
	var started refresh
	origStart, origLock := startRefresh, tryHostLock
	t.Cleanup(func() { startRefresh, tryHostLock = origStart, origLock })
	tryHostLock = func(string) (func(), bool, error) { return func() {}, true, nil }
	startRefresh = func(r refresh) error {
		started = r
		return nil
	}
	req := &driver.BuildRequest{ImageRefreshAfter: time.Minute}
	var out bytes.Buffer
	if err := ensureFreshWindowsLayer(layer, ga, req, "/etc/warden.toml", &out); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	images := filepath.Join(driver.CacheDir(), "images")
	if started.exe != exe || !slices.Equal(started.args, []string{"image-prepare"}) {
		t.Errorf("started %s %q, want %s image-prepare", started.exe, started.args, exe)
	}
	if want := filepath.Join(images, "prepare-windows-arm64.log"); started.log != want ||
		!strings.Contains(out.String(), "(log: "+want+")") {
		t.Errorf("log %s, reported %q, want %s", started.log, out.String(), want)
	}
	var result []string
	for _, kv := range started.env {
		if strings.HasPrefix(kv, drivercmd.EnvRequest+"=") {
			t.Errorf("the refresh is given a request file: %s", kv)
		}
		if v, ok := strings.CutPrefix(kv, drivercmd.EnvResult+"="); ok {
			result = append(result, v)
		}
	}
	if want := filepath.Join(images, "prepare-windows-arm64.result.json"); len(result) != 1 ||
		result[0] != want {
		t.Errorf("WARDEN_DRIVER_RESULT is %q, want %s alone", result, want)
	}
	data, err := os.ReadFile(started.request)
	if err != nil {
		t.Fatal(err)
	}
	var got drivercmd.Request
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("the request %s: %v", data, err)
	}
	if got.Contract != 1 || got.OS != "windows" || got.Source != "" ||
		got.ConfigFile != "/etc/warden.toml" || !slices.Equal(got.Args, []string{"--arch=arm64"}) ||
		got.Verbose {
		t.Errorf("the request is %s", data)
	}
}

// startRefresh runs the request's command detached, the request on its
// standard input and its output in the log; one that cannot start is
// written to the log too.
func TestStartRefresh(t *testing.T) {
	dir := t.TempDir()
	request := filepath.Join(dir, "request.json")
	if err := os.WriteFile(request, []byte("{\"contract\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "prepare.log")
	err := startRefresh(refresh{exe: filepath.Join(dir, "missing"),
		args: []string{"image-prepare"}, request: request, log: log})
	if err == nil {
		t.Fatal("a missing executable started")
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "could not start") {
		t.Errorf("the log holds %q", data)
	}
}

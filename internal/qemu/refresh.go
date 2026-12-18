package qemu

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// A due refresh of the prepared Windows layer runs this driver's own
// image-prepare in the background (DRV-35): the kit's driver.StartDetached
// runs warden's command line, which a driver binary does not take.

// refreshRequest is the image-prepare request a refresh gives the driver:
// the contract's request for a Windows layer of one arch, with no source,
// read with the run's config file.
type refreshRequest struct {
	Contract   int      `json:"contract"`
	OS         string   `json:"os"`
	Source     string   `json:"source"`
	ConfigFile string   `json:"config_file,omitempty"`
	Args       []string `json:"args"`
	Verbose    bool     `json:"verbose"`
}

// refresh is the detached image-prepare a refresh starts: exe with args, the
// file request on its standard input, env its environment and its output in
// log.
type refresh struct {
	exe          string
	args, env    []string
	request, log string
}

// executable is os.Executable; tests replace it.
var executable = os.Executable

// newRefresh writes the image-prepare request for the arch ga, beside the
// layer's log in the cache, and returns the command that runs it: the file
// os.Executable names, with no search, with its result in the file
// WARDEN_DRIVER_RESULT names and no request file of its own.
func newRefresh(ga, configFile string) (refresh, error) {
	exe, err := executable()
	if err != nil {
		return refresh{}, err
	}
	dir := filepath.Join(driver.CacheDir(), "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return refresh{}, err
	}
	base := filepath.Join(dir, "prepare-windows-"+ga)
	data, err := json.Marshal(refreshRequest{Contract: 1, OS: "windows",
		ConfigFile: configFile, Args: []string{"--arch=" + ga}})
	if err != nil {
		return refresh{}, err
	}
	r := refresh{exe: exe, args: []string{drivercmd.CmdImagePrepare},
		request: base + ".request.json", log: base + ".log"}
	if err := os.WriteFile(r.request, append(data, '\n'), 0o600); err != nil {
		return refresh{}, err
	}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, drivercmd.EnvRequest+"=") &&
			!strings.HasPrefix(kv, drivercmd.EnvResult+"=") {
			r.env = append(r.env, kv)
		}
	}
	r.env = append(r.env, drivercmd.EnvResult+"="+base+".result.json")
	return r, nil
}

// startRefresh starts r as a process that outlives the driver, as
// driver.StartDetached detaches one, its output truncating the log, and
// returns once it has started. A start that fails is also written to the
// log. It uses os.StartProcess, as the kit does, so that no path is
// resolved through PATHEXT on Windows. Tests replace it.
var startRefresh = func(r refresh) error {
	in, err := os.Open(r.request)
	if err != nil {
		return err
	}
	defer in.Close()
	log, err := os.OpenFile(r.log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	p, err := os.StartProcess(r.exe, append([]string{r.exe}, r.args...), &os.ProcAttr{
		Files: []*os.File{in, log, log},
		Env:   r.env,
		Sys:   detachedAttr(),
	})
	if err != nil {
		fmt.Fprintf(log, "[warden] could not start %s: %v\n", r.exe, err)
		return err
	}
	return p.Release()
}

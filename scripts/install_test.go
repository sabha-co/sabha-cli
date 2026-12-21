// Package scripts_test runs the install script against a fake release.
package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sabha-co/sabha-cli/internal/testing/fakerelease"
)

func install(t *testing.T, tampered bool) (string, string, error) {
	t.Helper()
	updater := fakerelease.Serve(t, fakerelease.Release{Version: "9.0.0", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Binary: []byte("new sabha"), Tampered: tampered})
	dir := filepath.Join(t.TempDir(), "bin")

	script := exec.CommandContext(t.Context(), "sh", "install.sh")
	script.Env = append(os.Environ(), "SABHA_VERSION=9.0.0", "SABHA_INSTALL_DIR="+dir, "SABHA_DOWNLOAD_URL="+updater.Downloads)
	output, err := script.CombinedOutput()
	return dir, string(output), err
}

func TestTheInstallerPutsAVerifiedSabhaInTheMembersOwnFolder(t *testing.T) {
	dir, output, err := install(t, false)
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, output)
	}

	info, err := os.Stat(filepath.Join(dir, "sabha"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("installed sabha: %v, %v", info, err)
	}
	if contents, _ := os.ReadFile(filepath.Join(dir, "sabha")); string(contents) != "new sabha" { //nolint:gosec // the test's own install folder
		t.Errorf("installed %q", contents)
	}
	if !strings.Contains(output, "Installed sabha 9.0.0") {
		t.Errorf("output:\n%s", output)
	}
}

func TestTheInstallerRefusesADownloadThatDoesntMatchItsChecksum(t *testing.T) {
	dir, output, err := install(t, true)
	if err == nil {
		t.Fatalf("install.sh succeeded:\n%s", output)
	}
	if !strings.Contains(output, "didn't match its checksum") {
		t.Errorf("output:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(dir, "sabha")); !os.IsNotExist(err) {
		t.Error("a tampered sabha was installed")
	}
}

package upgrade_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sabha-co/sabha-cli/internal/testing/fakerelease"
	"github.com/sabha-co/sabha-cli/internal/upgrade"
)

func release(t *testing.T, version string, binary []byte, tamper bool) upgrade.Updater {
	t.Helper()
	return fakerelease.Serve(t, fakerelease.Release{Version: version, GOOS: "linux", GOARCH: "arm64", Binary: binary, Tampered: tamper})
}

func installed(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sabha")
	if err := os.WriteFile(path, []byte("old sabha"), 0o755); err != nil { //nolint:gosec // a test executable
		t.Fatal(err)
	}
	return path
}

func TestAVerifiedReleaseReplacesTheBinaryInPlace(t *testing.T) {
	updater := release(t, "0.2.0", []byte("new sabha"), false)
	latest, err := updater.Latest(context.Background())
	if err != nil || latest != "0.2.0" {
		t.Fatalf("Latest = %q, %v", latest, err)
	}

	binary, err := updater.Fetch(context.Background(), latest)
	if err != nil {
		t.Fatal(err)
	}
	path := installed(t)
	if err := upgrade.Replace(path, binary); err != nil {
		t.Fatal(err)
	}

	contents, _ := os.ReadFile(path) //nolint:gosec // the test's own temp folder
	info, _ := os.Stat(path)
	if string(contents) != "new sabha" || info.Mode().Perm() != 0o755 {
		t.Errorf("after the upgrade: %q, mode %v", contents, info.Mode().Perm())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".sabha-upgrade-*")); len(leftovers) != 0 {
		t.Errorf("left %v behind", leftovers)
	}
}

func TestADownloadThatDoesntMatchItsChecksumChangesNothing(t *testing.T) {
	updater := release(t, "0.2.0", []byte("new sabha"), true)

	if _, err := updater.Fetch(context.Background(), "0.2.0"); !errors.Is(err, upgrade.ErrChecksum) {
		t.Fatalf("Fetch = %v, want ErrChecksum", err)
	}
}

func TestAReleaseWithoutABuildForThisComputerSaysSo(t *testing.T) {
	updater := release(t, "0.2.0", []byte("new sabha"), false)
	updater.GOARCH = "riscv64"

	if _, err := updater.Fetch(context.Background(), "0.2.0"); err == nil {
		t.Fatal("fetched a build that doesn't exist")
	}
}

func TestReplacingThroughASymlinkReplacesItsTarget(t *testing.T) {
	target := installed(t)
	link := filepath.Join(t.TempDir(), "sabha")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := upgrade.Replace(link, []byte("new sabha")); err != nil {
		t.Fatal(err)
	}
	if contents, _ := os.ReadFile(target); string(contents) != "new sabha" { //nolint:gosec // the test's own temp folder
		t.Errorf("target = %q", contents)
	}
	if info, _ := os.Lstat(link); info.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced by a file")
	}
}

func TestNewerComparesReleasesNumerically(t *testing.T) {
	for _, c := range []struct {
		candidate, current string
		want               bool
	}{
		{"0.10.0", "0.9.0", true},
		{"0.1.0", "0.1.0", false},
		{"0.1.0", "0.2.0", false},
		{"1.0.0", "3a38685-dirty", true},
		{"nonsense", "0.1.0", false},
	} {
		if got := upgrade.Newer(c.candidate, c.current); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.candidate, c.current, got)
		}
	}
}

func TestManagedNamesWhatShouldUpgradeAPackagedSabha(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/homebrew/Caskroom/sabha/0.1.0/sabha": "Homebrew",
		"/usr/bin/sabha":              "your package manager",
		"/Users/ada/.local/bin/sabha": "",
	} {
		if got := upgrade.Managed(path); got != want {
			t.Errorf("Managed(%q) = %q, want %q", path, got, want)
		}
	}
}

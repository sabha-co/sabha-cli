package credential

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileStoreKeepsOneCredentialPerWorkspaceReadableOnlyByItsOwner(t *testing.T) {
	t.Setenv(NoKeyringEnv, "1")
	dir := filepath.Join(t.TempDir(), "sabha")
	store := Open(dir)

	if _, err := store.Load("https://sabha.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load before saving = %v, want ErrNotFound", err)
	}
	if err := store.Save("https://sabha.example.com", "not-a-device-credential"); err == nil {
		t.Fatal("Save took a value that isn't a device credential")
	}

	if err := store.Save("https://sabha.example.com", Prefix+"one"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save("https://other.example.com", Prefix+"two"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("credentials.json mode = %o, want 600", mode)
	}

	if got, _ := store.Load("https://sabha.example.com"); got != Prefix+"one" {
		t.Errorf("Load = %q, want the first workspace's credential", got)
	}
	if err := store.Delete("https://sabha.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("https://sabha.example.com"); err != nil {
		t.Errorf("deleting twice = %v, want nil", err)
	}
	if got, _ := store.Load("https://other.example.com"); got != Prefix+"two" {
		t.Errorf("deleting one workspace's credential touched another's: %q", got)
	}
}

func TestInstallIDIsMadeOnceAndKept(t *testing.T) {
	dir := t.TempDir()
	first, err := InstallID(dir)
	if err != nil || len(first) != 32 {
		t.Fatalf("InstallID = %q, %v", first, err)
	}
	second, _ := InstallID(dir)
	if second != first {
		t.Errorf("InstallID changed: %q then %q", first, second)
	}

	if err := os.WriteFile(filepath.Join(dir, "install_id"), []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if replaced, _ := InstallID(dir); replaced == first || strings.Contains(replaced, "tampered") {
		t.Errorf("a malformed install id was kept: %q", replaced)
	}
}

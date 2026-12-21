// Package credential keeps the device credential each workspace gave this
// computer, in the system keyring or, where there is none, in a file only its
// owner can read. It also keeps the install id that tells Sabha a re-paired
// computer is the one it already knows.
package credential

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/basecamp/cli/credstore"
)

// NoKeyringEnv forces the file store when set to anything.
const NoKeyringEnv = "SABHA_NO_KEYRING"

// Prefix starts every device credential Sabha mints.
const Prefix = "sabha_device_"

var ErrNotFound = errors.New("no credential saved for this workspace")

// A Store holds one credential per workspace URL.
type Store struct {
	store *credstore.Store
}

type entry struct {
	Credential string `json:"credential"`
}

// Open probes the keyring and falls back to credentials.json in dir.
func Open(dir string) *Store {
	return &Store{store: credstore.NewStore(credstore.StoreOptions{ServiceName: "sabha", DisableEnvVar: NoKeyringEnv, FallbackDir: dir})}
}

// Warning says where credentials went when there was no keyring, or nothing.
func (s *Store) Warning() string {
	return s.store.FallbackWarning()
}

func (s *Store) Save(workspaceURL, credential string) error {
	if !strings.HasPrefix(credential, Prefix) {
		return errors.New("Sabha sent something that isn't a device credential") //nolint:staticcheck // Sabha is a name, and members read this
	}

	data, err := json.Marshal(entry{Credential: credential})
	if err != nil {
		return err
	}

	if err := s.store.Save(workspaceURL, data); err != nil {
		return fmt.Errorf("saving the credential: %w", err)
	}

	return nil
}

func (s *Store) Load(workspaceURL string) (string, error) {
	data, err := s.store.Load(workspaceURL)
	if err != nil {
		return "", ErrNotFound
	}

	var saved entry
	if err := json.Unmarshal(data, &saved); err != nil || !strings.HasPrefix(saved.Credential, Prefix) {
		return "", ErrNotFound
	}

	return saved.Credential, nil
}

func (s *Store) Delete(workspaceURL string) error {
	if err := s.store.Delete(workspaceURL); err != nil {
		if _, loadErr := s.store.Load(workspaceURL); loadErr != nil {
			return nil
		}
		return fmt.Errorf("deleting the credential: %w", err)
	}

	return nil
}

var installIDFormat = regexp.MustCompile(`^[0-9a-f]{32}$`)

// InstallID reads this computer's install id from dir, making one the first
// time. It's the computer's own word, so Sabha only uses it to show that a
// pairing replaces a device it already has.
func InstallID(dir string) (string, error) {
	path := filepath.Join(dir, "install_id")

	if data, err := os.ReadFile(path); err == nil { //nolint:gosec // the install id in the connector's own config folder
		if id := strings.TrimSpace(string(data)); installIDFormat.MatchString(id) {
			return id, nil
		}
	}

	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	id := hex.EncodeToString(random)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}

	return id, nil
}

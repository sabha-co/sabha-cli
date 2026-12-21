// Package upgrade replaces the running sabha with the latest release, after
// checking the download against the release's checksums. Nothing is changed
// until the new binary is verified and written beside the old one.
package upgrade

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Repository is where sabha's releases are published.
const Repository = "sabha-co/sabha-cli"

// maxBinary bounds what a download may unpack to.
const maxBinary = 200 << 20

// ErrChecksum means the download didn't match the checksum its release lists.
var ErrChecksum = errors.New("the download didn't match its checksum")

// Updater finds and fetches releases.
type Updater struct {
	// API is the repository's GitHub API root; Downloads its release downloads.
	API, Downloads string
	HTTP           *http.Client
	GOOS, GOARCH   string
}

// New is the Updater for sabha's own releases on GitHub.
func New(client *http.Client, goos, goarch string) Updater {
	return Updater{
		API:       "https://api.github.com/repos/" + Repository,
		Downloads: "https://github.com/" + Repository + "/releases/download",
		HTTP:      client, GOOS: goos, GOARCH: goarch,
	}
}

// Latest is the version of the newest release, without its leading v.
func (u Updater) Latest(ctx context.Context) (string, error) {
	body, err := u.get(ctx, u.API+"/releases/latest")
	if err != nil {
		return "", err
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &release); err != nil || release.Tag == "" {
		return "", fmt.Errorf("reading the latest release: %w", errors.Join(err, errors.New("no tag")))
	}
	return strings.TrimPrefix(release.Tag, "v"), nil
}

// ArchiveName is the release archive built for goos and goarch.
func ArchiveName(version, goos, goarch string) string {
	return fmt.Sprintf("sabha_%s_%s_%s.tar.gz", version, goos, goarch)
}

// Fetch downloads version's archive for this platform, checks it against the
// release's checksums and returns the sabha binary inside it.
func (u Updater) Fetch(ctx context.Context, version string) ([]byte, error) {
	base := u.Downloads + "/v" + version + "/"
	name := ArchiveName(version, u.GOOS, u.GOARCH)

	sums, err := u.get(ctx, base+"checksums.txt")
	if err != nil {
		return nil, err
	}
	want, ok := checksumFor(sums, name)
	if !ok {
		return nil, fmt.Errorf("release %s has no build for %s/%s", version, u.GOOS, u.GOARCH)
	}

	archive, err := u.get(ctx, base+name)
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return nil, ErrChecksum
	}

	return binaryFrom(archive)
}

// Replace writes binary over executable: beside it first, then renamed into
// place, so a failure leaves the old one working.
func Replace(executable string, binary []byte) error {
	target, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(target), ".sabha-upgrade-*")
	if err != nil {
		return err
	}
	defer os.Remove(next.Name()) //nolint:errcheck // gone after a successful rename

	if _, err := next.Write(binary); err != nil {
		next.Close() //nolint:errcheck,gosec // the write error is the one to report
		return err
	}
	if err := next.Close(); err != nil {
		return err
	}
	if err := os.Chmod(next.Name(), 0o755); err != nil { //nolint:gosec // an executable must be runnable by its owner's shells
		return err
	}
	return os.Rename(next.Name(), target)
}

// Managed names what installed executable when something other than sabha
// should upgrade it: "Homebrew", or "your package manager" for a deb or rpm.
func Managed(executable string) string {
	target, err := filepath.EvalSymlinks(executable)
	if err != nil {
		target = executable
	}
	switch {
	case strings.Contains(target, "/Cellar/") || strings.Contains(target, "/Caskroom/"):
		return "Homebrew"
	case strings.HasPrefix(target, "/usr/bin/"):
		return "your package manager"
	}
	return ""
}

// Newer reports whether candidate is a later release than current. A current
// version that isn't a release, such as a local build, is always older.
func Newer(candidate, current string) bool {
	next, ok := parse(candidate)
	if !ok {
		return false
	}
	have, ok := parse(current)
	if !ok {
		return true
	}
	for i := range next {
		if next[i] != have[i] {
			return next[i] > have[i]
		}
	}
	return false
}

func parse(version string) ([3]int, bool) {
	var parts [3]int
	fields := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(fields) != 3 {
		return parts, false
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

func checksumFor(sums []byte, name string) (string, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

func binaryFrom(archive []byte) ([]byte, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	files := tar.NewReader(unzipped)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the release archive has no sabha binary")
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg || filepath.Base(header.Name) != "sabha" {
			continue
		}
		binary, err := io.ReadAll(io.LimitReader(files, maxBinary+1))
		if err != nil {
			return nil, err
		}
		if len(binary) > maxBinary {
			return nil, errors.New("the release's sabha binary is too large")
		}
		return binary, nil
	}
}

func (u Updater) get(ctx context.Context, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := u.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close() //nolint:errcheck // a read-only body

	if response.StatusCode != http.StatusOK {
		return nil, &StatusError{URL: url, Status: response.StatusCode}
	}
	return io.ReadAll(io.LimitReader(response.Body, maxBinary+1))
}

// StatusError is a release request GitHub answered with something but 200.
type StatusError struct {
	URL    string
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("GET %s: HTTP %d", e.URL, e.Status) }

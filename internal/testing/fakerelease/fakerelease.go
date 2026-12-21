// Package fakerelease serves a sabha release the way GitHub does: the latest
// release's tag, its checksums.txt and one archive.
package fakerelease

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sabha-co/sabha-cli/internal/upgrade"
)

// Release is what the server publishes.
type Release struct {
	Version, GOOS, GOARCH string
	Binary                []byte
	// Tampered serves an archive that doesn't match its listed checksum.
	Tampered bool
}

// Serve publishes release and returns an Updater pointed at it.
func Serve(t *testing.T, release Release) upgrade.Updater {
	t.Helper()
	name := upgrade.ArchiveName(release.Version, release.GOOS, release.GOARCH)
	archive := tarball(t, release.Binary)
	sum := sha256.Sum256(archive)
	if release.Tampered {
		archive = append(archive, 0)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"tag_name": "v` + release.Version + `"}`)) //nolint:errcheck,gosec // a test server
	})
	mux.HandleFunc("/download/v"+release.Version+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("0000  sabha_" + release.Version + "_plan9_386.tar.gz\n" + hex.EncodeToString(sum[:]) + "  " + name + "\n")) //nolint:errcheck,gosec // a test server
	})
	mux.HandleFunc("/download/v"+release.Version+"/"+name, func(w http.ResponseWriter, _ *http.Request) {
		w.Write(archive) //nolint:errcheck,gosec // a test server
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return upgrade.Updater{API: server.URL + "/api", Downloads: server.URL + "/download", HTTP: server.Client(), GOOS: release.GOOS, GOARCH: release.GOARCH}
}

func tarball(t *testing.T, binary []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	files := tar.NewWriter(zipped)
	for _, file := range []struct {
		name     string
		contents []byte
	}{{"README.md", []byte("readme")}, {"sabha", binary}} {
		if err := files.WriteHeader(&tar.Header{Name: file.name, Mode: 0o755, Size: int64(len(file.contents)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.Write(file.contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

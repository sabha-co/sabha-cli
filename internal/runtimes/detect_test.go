package runtimes

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

type fakeRuntimes map[string]string

func (f fakeRuntimes) detector(signedIn map[string]bool) Detector {
	return Detector{
		LookPath: func(name string) (string, error) {
			if _, ok := f[name]; ok {
				return "/usr/local/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		},
		Run: func(_ context.Context, path string, args ...string) ([]byte, error) {
			name := path[strings.LastIndex(path, "/")+1:]
			switch strings.Join(args, " ") {
			case "--version":
				return []byte(f[name]), nil
			case "auth status":
				if signedIn[name] {
					return []byte("Warning: a newer version is available\n{\"loggedIn\": true, \"email\": \"ada@example.com\"}\n"), nil
				}
				return []byte(`{"loggedIn": false}`), errors.New("exit status 1")
			case "login status":
				if signedIn[name] {
					return []byte("Logged in using ChatGPT"), nil
				}
				return []byte("Not logged in"), errors.New("exit status 1")
			}
			return nil, errors.New("unexpected probe")
		},
	}
}

func TestDetectReportsAMissingRuntimeAsAbsentAndASignedOutOneAsSignedOut(t *testing.T) {
	detector := fakeRuntimes{"claude": "2.1.353 (Claude Code)\n"}.detector(map[string]bool{})
	found := detector.Detect(context.Background())

	want := []Runtime{
		{Name: "claude", Version: "2.1.353", Installed: true, Path: "/usr/local/bin/claude"},
		{Name: "codex"},
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("Detect = %+v\nwant %+v", found, want)
	}
	if reported := Report(found); !reflect.DeepEqual(reported, []Reported{{Name: "claude", Version: "2.1.353"}}) {
		t.Errorf("Report = %+v, want only the installed runtime, signed out", reported)
	}
}

func TestDetectReadsVersionsAndSignIn(t *testing.T) {
	detector := fakeRuntimes{"claude": "2.1.353 (Claude Code)", "codex": "codex-cli 0.179.0"}.detector(map[string]bool{"claude": true, "codex": true})

	want := []Reported{{Name: "claude", Version: "2.1.353", SignedIn: true}, {Name: "codex", Version: "0.179.0", SignedIn: true}}
	if reported := Report(detector.Detect(context.Background())); !reflect.DeepEqual(reported, want) {
		t.Errorf("Report = %+v, want %+v", reported, want)
	}
}

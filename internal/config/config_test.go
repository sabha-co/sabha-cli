package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeURL(t *testing.T) {
	cases := map[string]string{
		"sabha.example.com":                     "https://sabha.example.com",
		"HTTPS://Sabha.Example.com/":            "https://sabha.example.com",
		"https://app.sabha.co/1000001/?x=1#top": "https://app.sabha.co/1000001",
		"http://localhost:3000":                 "http://localhost:3000",
		"http://127.0.0.1:3000/":                "http://127.0.0.1:3000",
		"http://sabha.localhost":                "http://sabha.localhost",
	}
	for raw, want := range cases {
		got, err := NormalizeURL(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}

	for _, raw := range []string{"", "http://sabha.example.com", "ftp://sabha.example.com", "https://user:pw@sabha.example.com"} {
		if got, err := NormalizeURL(raw); err == nil {
			t.Errorf("NormalizeURL(%q) = %q, want an error", raw, got)
		}
	}
}

func TestConfigSavesOwnerOnlyAndReadsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sabha")
	config, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Only(); !errors.Is(err, ErrNotPaired) {
		t.Fatalf("Only() on an empty config = %v, want ErrNotPaired", err)
	}

	config.Put(Workspace{URL: "https://sabha.example.com", DeviceID: 7, DeviceName: "Ada's MacBook", Folders: []string{"~/code/app"}})
	config.Put(Workspace{URL: "https://sabha.example.com", DeviceID: 8, DeviceName: "Ada's MacBook"})
	if err := config.Save(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("config.json mode = %o, want 600", mode)
	}

	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	only, err := again.Only()
	if err != nil || only.DeviceID != 8 {
		t.Fatalf("Only() = %+v, %v; want the replaced workspace", only, err)
	}

	again.Put(Workspace{URL: "https://other.example.com"})
	if _, err := again.Only(); err == nil {
		t.Error("Only() with two workspaces should ask for one")
	}
	if !again.Remove("https://other.example.com") || again.Remove("https://other.example.com") {
		t.Error("Remove should report forgetting a workspace once")
	}
}

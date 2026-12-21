// Package config keeps what sabha remembers about the workspaces this computer
// is paired with: their address, the device Sabha made for it, and the folders
// it serves. Credentials are not kept here; they live in internal/credential.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A Workspace is one Sabha this computer is paired with.
type Workspace struct {
	URL        string   `json:"url"`
	DeviceID   int64    `json:"device_id"`
	DeviceName string   `json:"device_name"`
	CableURL   string   `json:"cable_url"`
	Folders    []string `json:"folders"`
}

// Config is the file of paired workspaces in the config folder.
type Config struct {
	Workspaces []Workspace `json:"workspaces"`

	path string
}

var ErrNotPaired = errors.New("this computer isn't paired with a workspace")

// Dir is sabha's config folder, $XDG_CONFIG_HOME/sabha or ~/.config/sabha on
// every platform, so the runtimes' sandbox settings can deny it by one path.
func Dir() (string, error) {
	if base := os.Getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "sabha"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home folder: %w", err)
	}

	return filepath.Join(home, ".config", "sabha"), nil
}

// DataDir is where sabha keeps its log and the clones tasks run in.
func DataDir() (string, error) {
	if base := os.Getenv("XDG_DATA_HOME"); base != "" {
		return filepath.Join(base, "sabha"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home folder: %w", err)
	}

	return filepath.Join(home, ".local", "share", "sabha"), nil
}

// Load reads the config in dir; a missing file is an empty config.
func Load(dir string) (*Config, error) {
	config := &Config{path: filepath.Join(dir, "config.json")}

	data, err := os.ReadFile(config.path)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	} else if err != nil {
		return nil, fmt.Errorf("reading %s: %w", config.path, err)
	}

	if err := json.Unmarshal(data, config); err != nil {
		return nil, fmt.Errorf("reading %s: %w", config.path, err)
	}

	return config, nil
}

// Save writes the config readable only by its owner, replacing the old file
// whole so a crash never leaves half of it.
func (c *Config) Save() error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}

	temp, err := os.CreateTemp(dir, "config-*.json")
	if err != nil {
		return fmt.Errorf("writing %s: %w", c.path, err)
	}
	defer os.Remove(temp.Name()) //nolint:errcheck // gone already once renamed into place

	if _, err := temp.Write(append(data, '\n')); err != nil {
		_ = temp.Close()
		return fmt.Errorf("writing %s: %w", c.path, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", c.path, err)
	}

	return os.Rename(temp.Name(), c.path)
}

// Find returns the workspace at url, which must already be normalized.
func (c *Config) Find(url string) (Workspace, bool) {
	index := slices.IndexFunc(c.Workspaces, func(w Workspace) bool { return w.URL == url })
	if index < 0 {
		return Workspace{}, false
	}

	return c.Workspaces[index], true
}

// Only returns the one paired workspace, for commands run without naming one.
func (c *Config) Only() (Workspace, error) {
	switch len(c.Workspaces) {
	case 0:
		return Workspace{}, ErrNotPaired
	case 1:
		return c.Workspaces[0], nil
	default:
		urls := make([]string, len(c.Workspaces))
		for i, w := range c.Workspaces {
			urls[i] = w.URL
		}
		return Workspace{}, fmt.Errorf("this computer is paired with %d workspaces; name one: %s", len(urls), strings.Join(urls, ", "))
	}
}

// Put adds the workspace, or replaces the one at its URL.
func (c *Config) Put(workspace Workspace) {
	c.Remove(workspace.URL)
	c.Workspaces = append(c.Workspaces, workspace)
}

// Remove forgets the workspace at url and reports whether there was one.
func (c *Config) Remove(url string) bool {
	before := len(c.Workspaces)
	c.Workspaces = slices.DeleteFunc(c.Workspaces, func(w Workspace) bool { return w.URL == url })
	return len(c.Workspaces) != before
}

// WorkspaceDir is the folder under dataDir holding one workspace's clones and
// tasks, named for its host with a short hash so two workspaces on one host
// stay apart.
func WorkspaceDir(dataDir, workspaceURL string) string {
	sum := sha256.Sum256([]byte(workspaceURL))
	host := workspaceURL
	if parsed, err := url.Parse(workspaceURL); err == nil && parsed.Host != "" {
		host = parsed.Host
	}
	host = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, host)
	return filepath.Join(dataDir, "workspaces", host+"-"+hex.EncodeToString(sum[:4]))
}

// NormalizeURL turns what a member typed into the workspace's address: https,
// or http only to this computer, with no query, fragment or trailing slash. A
// SaaS workspace keeps its path.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", fmt.Errorf("%q isn't a workspace address", raw)
	}

	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	switch {
	case parsed.Scheme == "https":
	case parsed.Scheme == "http" && IsLoopback(parsed.Hostname()):
	case parsed.Scheme == "http":
		return "", fmt.Errorf("%s must use https; plain http is only for a Sabha on this computer", parsed.Host)
	default:
		return "", fmt.Errorf("%q isn't a workspace address", raw)
	}

	parsed.RawQuery, parsed.Fragment, parsed.RawFragment = "", "", ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""

	return parsed.String(), nil
}

// IsLoopback reports whether host names this computer.
func IsLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

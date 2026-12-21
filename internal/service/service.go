// Package service keeps sabha up running in the background as its member: a
// launchd agent on macOS, a systemd user unit on Linux. Both restart it when it
// fails and leave it stopped when it exits cleanly, which is how sabha up
// --service ends once Sabha refuses the computer, so a dead credential isn't
// retried forever.
package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
)

const (
	// Label names the launchd agent.
	Label = "co.sabha.connector"
	// UnitName names the systemd user unit.
	UnitName = "sabha.service"

	marker = "Written by sabha up --install-service; sabha service remove deletes it."
)

var ErrUnsupported = errors.New("a background service is only available on macOS and Linux")

// A Unit is what the service runs.
type Unit struct {
	Executable   string
	WorkspaceURL string
	LogPath      string
	// Path is the member's PATH when they installed it: launchd and systemd
	// start services with a bare one that finds neither claude nor codex.
	Path string
}

// Status is what a manager knows about the service.
type Status struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Path      string `json:"path,omitempty"`
}

// A Manager installs and inspects the service for one platform and member.
type Manager struct {
	GOOS       string
	Home       string
	ConfigHome string
	UID        int
	User       string
	Run        func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Path is where the unit file lives.
func (m Manager) Path() (string, error) {
	switch m.GOOS {
	case "darwin":
		return filepath.Join(m.Home, "Library", "LaunchAgents", Label+".plist"), nil
	case "linux":
		return filepath.Join(m.ConfigHome, "systemd", "user", UnitName), nil
	default:
		return "", ErrUnsupported
	}
}

// Install writes the unit and starts it, replacing one sabha wrote before. It
// returns notes for the member, like enabling lingering on Linux.
func (m Manager) Install(ctx context.Context, unit Unit) ([]string, error) {
	path, err := m.Path()
	if err != nil {
		return nil, err
	}
	if err := m.refuseForeign(path); err != nil {
		return nil, err
	}

	contents := m.render(unit)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	if err := os.MkdirAll(filepath.Dir(unit.LogPath), 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", filepath.Dir(unit.LogPath), err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil { //nolint:gosec // launchd and systemd read unit files as their owner's, world-readable like every other
		return nil, fmt.Errorf("writing %s: %w", path, err)
	}

	switch m.GOOS {
	case "darwin":
		_, _ = m.Run(ctx, "launchctl", "bootout", m.domain()+"/"+Label) // nothing to stop on a first install
		if output, err := m.Run(ctx, "launchctl", "bootstrap", m.domain(), path); err != nil {
			return nil, fmt.Errorf("starting the service: %s", strings.TrimSpace(string(output)))
		}
		return nil, nil
	default:
		if output, err := m.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return nil, fmt.Errorf("reloading systemd: %s", strings.TrimSpace(string(output)))
		}
		if output, err := m.Run(ctx, "systemctl", "--user", "enable", "--now", UnitName); err != nil {
			return nil, fmt.Errorf("starting the service: %s", strings.TrimSpace(string(output)))
		}
		if output, _ := m.Run(ctx, "loginctl", "show-user", m.User, "--property=Linger"); !strings.Contains(string(output), "Linger=yes") {
			return []string{"Run loginctl enable-linger " + m.User + " so it keeps running when you're logged out and starts after a reboot."}, nil
		}
		return nil, nil
	}
}

// Status reports whether sabha's unit is installed and running.
func (m Manager) Status(ctx context.Context) (Status, error) {
	path, err := m.Path()
	if err != nil {
		return Status{}, err
	}
	if !m.ours(path) {
		return Status{}, nil
	}

	status := Status{Installed: true, Path: path}
	switch m.GOOS {
	case "darwin":
		output, err := m.Run(ctx, "launchctl", "print", m.domain()+"/"+Label)
		status.Running = err == nil && strings.Contains(string(output), "state = running")
	default:
		output, _ := m.Run(ctx, "systemctl", "--user", "is-active", UnitName)
		status.Running = strings.TrimSpace(string(output)) == "active"
	}

	return status, nil
}

// Restart restarts a running service, so it runs a newly upgraded sabha.
func (m Manager) Restart(ctx context.Context) error {
	var output []byte
	var err error
	switch m.GOOS {
	case "darwin":
		output, err = m.Run(ctx, "launchctl", "kickstart", "-k", m.domain()+"/"+Label)
	default:
		output, err = m.Run(ctx, "systemctl", "--user", "restart", UnitName)
	}
	if err != nil {
		return fmt.Errorf("restarting the service: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

// Serves reports whether the installed unit runs sabha for workspaceURL.
func (m Manager) Serves(workspaceURL string) bool {
	path, err := m.Path()
	if err != nil || !m.ours(path) {
		return false
	}
	contents, _ := os.ReadFile(path) //nolint:gosec // the unit file this manager writes
	return strings.Contains(string(contents), m.quote(workspaceURL))
}

// Remove stops the service and deletes the unit sabha wrote, and nothing else.
func (m Manager) Remove(ctx context.Context) (bool, error) {
	path, err := m.Path()
	if err != nil {
		return false, err
	}
	if !m.ours(path) {
		return false, nil
	}

	switch m.GOOS {
	case "darwin":
		_, _ = m.Run(ctx, "launchctl", "bootout", m.domain()+"/"+Label) // already stopped is fine
	default:
		_, _ = m.Run(ctx, "systemctl", "--user", "disable", "--now", UnitName) // already stopped is fine
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("deleting %s: %w", path, err)
	}
	if m.GOOS == "linux" {
		_, _ = m.Run(ctx, "systemctl", "--user", "daemon-reload") // the unit is gone either way
	}

	return true, nil
}

func (m Manager) render(unit Unit) string {
	if m.GOOS == "darwin" {
		return LaunchdPlist(unit)
	}
	return SystemdUnit(unit)
}

func (m Manager) quote(value string) string {
	if m.GOOS == "darwin" {
		return "<string>" + html.EscapeString(value) + "</string>"
	}
	return systemdQuote(value)
}

func (m Manager) domain() string { return fmt.Sprintf("gui/%d", m.UID) }

func (m Manager) ours(path string) bool {
	contents, err := os.ReadFile(path) //nolint:gosec // the unit path this manager owns
	return err == nil && strings.Contains(string(contents), marker)
}

// refuseForeign keeps sabha from overwriting a unit at its path it didn't write.
func (m Manager) refuseForeign(path string) error {
	if _, err := os.Stat(path); err == nil && !m.ours(path) {
		return fmt.Errorf("%s exists and sabha didn't write it; move it aside first", path)
	}
	return nil
}

// LaunchdPlist is the launchd agent: started at login, restarted when it fails.
func LaunchdPlist(unit Unit) string {
	text := func(value string) string { return "<string>" + html.EscapeString(value) + "</string>" }

	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- ` + marker + ` -->
<plist version="1.0">
<dict>
	<key>Label</key>
	` + text(Label) + `
	<key>ProgramArguments</key>
	<array>
		` + text(unit.Executable) + `
		<string>up</string>
		<string>--service</string>
		` + text(unit.WorkspaceURL) + `
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		` + text(unit.Path) + `
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardOutPath</key>
	` + text(unit.LogPath) + `
	<key>StandardErrorPath</key>
	` + text(unit.LogPath) + `
</dict>
</plist>
`
}

// SystemdUnit is the systemd user unit: restarted on failure only.
func SystemdUnit(unit Unit) string {
	return `# ` + marker + `
[Unit]
Description=Sabha connector
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=` + systemdQuote(unit.Executable) + ` up --service ` + systemdQuote(unit.WorkspaceURL) + `
Environment=` + systemdQuote("PATH="+unit.Path) + `
Restart=on-failure
RestartSec=10
StandardOutput=append:` + strings.ReplaceAll(unit.LogPath, "%", "%%") + `
StandardError=append:` + strings.ReplaceAll(unit.LogPath, "%", "%%") + `

[Install]
WantedBy=default.target
`
}

// systemdQuote makes one argument systemd reads back as itself: quoted, with
// its specifier and variable signs doubled.
func systemdQuote(value string) string {
	value = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(value)
	return `"` + value + `"`
}

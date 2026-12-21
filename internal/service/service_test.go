package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var unit = Unit{Executable: "/opt/homebrew/bin/sabha", WorkspaceURL: "https://sabha.example.com", LogPath: "/home/ada/.local/share/sabha/sabha.log", Path: "/opt/homebrew/bin:/usr/bin:/bin"}

func TestTheLaunchdAgentRunsSabhaUpAsItsMemberAndRestartsOnlyOnFailure(t *testing.T) {
	plist := LaunchdPlist(unit)
	for _, want := range []string{
		"<string>/opt/homebrew/bin/sabha</string>\n\t\t<string>up</string>\n\t\t<string>--service</string>\n\t\t<string>https://sabha.example.com</string>",
		"<key>SuccessfulExit</key>\n\t\t<false/>",
		"<key>PATH</key>\n\t\t<string>/opt/homebrew/bin:/usr/bin:/bin</string>",
		"<key>StandardErrorPath</key>\n\t<string>/home/ada/.local/share/sabha/sabha.log</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist lacks %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "UserName") {
		t.Error("a per-user agent must not name a user; it runs as whoever loads it")
	}

	escaped := LaunchdPlist(Unit{Executable: "/Users/ada/bin/<sabha>&", WorkspaceURL: unit.WorkspaceURL})
	if !strings.Contains(escaped, "<string>/Users/ada/bin/&lt;sabha&gt;&amp;</string>") {
		t.Errorf("an executable path wasn't escaped:\n%s", escaped)
	}
}

func TestTheSystemdUnitRunsSabhaUpAndIsNotRestartedAfterACleanExit(t *testing.T) {
	text := SystemdUnit(Unit{Executable: "/home/ada/my bin/sabha", WorkspaceURL: "https://sabha.example.com/100%", LogPath: unit.LogPath, Path: "/usr/bin:$HOME/bin"})
	for _, want := range []string{
		`ExecStart="/home/ada/my bin/sabha" up --service "https://sabha.example.com/100%%"`,
		`Environment="PATH=/usr/bin:$$HOME/bin"`,
		"Restart=on-failure",
		"StandardError=append:/home/ada/.local/share/sabha/sabha.log",
		"WantedBy=default.target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("unit lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "User=") {
		t.Error("a user unit must not name a user")
	}
}

type calls []string

func (c *calls) run(_ context.Context, name string, args ...string) ([]byte, error) {
	*c = append(*c, name+" "+strings.Join(args, " "))
	if name == "loginctl" {
		return []byte("Linger=no"), nil
	}
	if strings.Contains(strings.Join(args, " "), "is-active") {
		return []byte("active\n"), nil
	}
	return nil, nil
}

func TestInstallAndRemoveTouchOnlyTheUnitSabhaWrote(t *testing.T) {
	home := t.TempDir()
	var ran calls
	manager := Manager{GOOS: "linux", Home: home, ConfigHome: filepath.Join(home, ".config"), User: "ada", Run: ran.run}
	path, _ := manager.Path()
	log := filepath.Join(home, ".local", "share", "sabha", "sabha.log")

	notes, err := manager.Install(context.Background(), Unit{Executable: "/usr/local/bin/sabha", WorkspaceURL: "https://sabha.example.com", LogPath: log})
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "loginctl enable-linger ada") {
		t.Errorf("notes = %v, want the lingering hint", notes)
	}
	if !strings.Contains(strings.Join(ran, "\n"), "systemctl --user enable --now sabha.service") {
		t.Errorf("ran %v", ran)
	}
	if status, _ := manager.Status(context.Background()); !status.Installed || !status.Running {
		t.Errorf("status = %+v", status)
	}
	if err := manager.Restart(context.Background()); err != nil || !strings.Contains(strings.Join(ran, "\n"), "systemctl --user restart sabha.service") {
		t.Errorf("Restart = %v, ran %v", err, ran)
	}
	if !manager.Serves("https://sabha.example.com") || manager.Serves("https://other.example.com") {
		t.Error("Serves didn't read the unit's workspace")
	}

	neighbour := filepath.Join(filepath.Dir(path), "other.service")
	if err := os.WriteFile(neighbour, []byte("[Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if removed, err := manager.Remove(context.Background()); !removed || err != nil {
		t.Fatalf("Remove = %v, %v", removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("the unit is still there")
	}
	if _, err := os.Stat(neighbour); err != nil {
		t.Error("Remove deleted a unit sabha didn't write")
	}
	if removed, _ := manager.Remove(context.Background()); removed {
		t.Error("a second Remove found something to remove")
	}

	if err := os.WriteFile(path, []byte("[Service]\nExecStart=/usr/bin/someone-elses\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Install(context.Background(), unit); err == nil {
		t.Error("Install overwrote a unit sabha didn't write")
	}
	if removed, _ := manager.Remove(context.Background()); removed {
		t.Error("Remove deleted a unit sabha didn't write")
	}
}

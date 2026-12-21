package runtimes

import "strings"

// SandboxMissing names what the runtimes' sandboxes lack on this computer:
// Seatbelt's sandbox-exec on macOS, bubblewrap and socat on Linux. It's ""
// when nothing is missing.
func SandboxMissing(goos string, lookPath func(string) (string, error)) string {
	switch goos {
	case "darwin":
		if _, err := lookPath("sandbox-exec"); err != nil {
			return "sandbox-exec"
		}
		return ""
	case "linux":
		missing := []string{}
		for tool, name := range map[string]string{"bwrap": "bubblewrap", "socat": "socat"} {
			if _, err := lookPath(tool); err != nil {
				missing = append(missing, name)
			}
		}
		if len(missing) == 2 {
			return "bubblewrap and socat"
		}
		return strings.Join(missing, "")
	}
	return "macOS or Linux"
}

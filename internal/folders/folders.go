// Package folders names the repositories this computer offers Sabha: those
// sabha up finds where it runs or is told with --folder, each with its
// origin, which is how Sabha matches a folder to the repositories a channel
// works on.
package folders

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/basecamp/cli/output"

	"github.com/sabha-co/sabha-cli/internal/gitcmd"
)

// Max is the most folders Sabha takes from one computer.
const Max = 20

// A Folder is a repository as this computer reports it: its path, with ~ for
// the home folder, and the URL its origin fetches from, "" when it has none.
type Folder struct {
	Path   string `json:"path"`
	Origin string `json:"origin"`
}

// Hosts names the host an SSH host alias stands for, or returns the alias
// when it stands for no other.
type Hosts func(ctx context.Context, alias string) string

// Find names the repositories a run of sabha up offers: the one it runs in,
// or, run in a folder that isn't one, each repository directly inside it;
// then each one named. Each is named by its top folder, with ~ for home.
func Find(ctx context.Context, here string, named []string, home string) ([]string, error) {
	found := []string{}
	add := func(root string) {
		if folder := DisplayPath(root, home); !slices.Contains(found, folder) {
			found = append(found, folder)
		}
	}

	if root, err := toplevel(ctx, here); err == nil {
		add(root)
	} else {
		entries, _ := os.ReadDir(here) // an unreadable folder holds no repositories to offer
		for _, entry := range entries {
			candidate := filepath.Join(here, entry.Name())
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			if _, err := os.Stat(filepath.Join(candidate, ".git")); err != nil {
				continue
			}
			if root, err := toplevel(ctx, candidate); err == nil {
				add(root)
			}
		}
	}

	for _, name := range named {
		absolute, err := filepath.Abs(ExpandHome(name, home))
		if err != nil {
			return nil, output.ErrUsage(name + " isn't a folder")
		}
		root, err := toplevel(ctx, absolute)
		if err != nil {
			return nil, output.ErrUsageHint(name+" isn't inside a git repository.", "Name a repository with --folder.")
		}
		add(root)
	}

	switch {
	case len(found) == 0:
		return nil, output.ErrUsageHint(DisplayPath(here, home)+" isn't inside a git repository, and holds none.",
			"Run sabha up inside a repository or a folder of them, or name one with --folder.")
	case len(found) > Max:
		return nil, output.ErrUsageHint(fmt.Sprintf("That's %d repositories, and Sabha takes at most %d from one computer.", len(found), Max),
			"Run sabha up inside the one you want, and name the others with --folder.")
	}
	return found, nil
}

func toplevel(ctx context.Context, dir string) (string, error) {
	return gitcmd.Run(ctx, dir, "rev-parse", "--show-toplevel")
}

// Report names each folder's origin, as Sabha is told them.
func Report(ctx context.Context, paths []string, home string, hosts Hosts) []Folder {
	reported := make([]Folder, 0, len(paths))
	for _, path := range paths {
		reported = append(reported, Folder{Path: path, Origin: origin(ctx, ExpandHome(path, home), hosts)})
	}
	return reported
}

// origin is the URL the folder's origin fetches from, after git applies the
// member's insteadOf rewrites, with no sign-in and the host an SSH alias
// stands for, since Sabha matches it to a channel's repository by host and path.
func origin(ctx context.Context, dir string, hosts Hosts) string {
	remote, err := gitcmd.Run(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return Reported(ctx, remote, hosts)
}

// Reported is a clone URL as Sabha may be told it: without its sign-in, and
// with an SSH host alias (git@github-work:acme/billing.git) replaced by the
// host it stands for.
func Reported(ctx context.Context, remote string, hosts Hosts) string {
	remote = WithoutSignIn(remote)
	if strings.Contains(remote, "://") {
		parsed, err := url.Parse(remote)
		if err != nil || !sshSchemes[parsed.Scheme] || parsed.Hostname() == "" {
			return remote
		}
		host := hosts(ctx, parsed.Hostname())
		if port := parsed.Port(); port != "" {
			host = net.JoinHostPort(host, port)
		}
		parsed.Host = host
		return parsed.String()
	}

	// git's scp-like form, [user@]host:path, is SSH too.
	colon, slash := strings.IndexByte(remote, ':'), strings.IndexByte(remote, '/')
	if colon <= 0 || (slash >= 0 && slash < colon) {
		return remote
	}
	user, host := "", remote[:colon]
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		user, host = host[:at+1], host[at+1:]
	}
	return user + hosts(ctx, host) + remote[colon:]
}

var sshSchemes = map[string]bool{"ssh": true, "git+ssh": true, "ssh+git": true}

// WithoutSignIn drops the user and password from an https URL, and the
// password from an ssh one; scp-like addresses (git@host:path) carry none.
func WithoutSignIn(remote string) string {
	parsed, err := url.Parse(remote)
	if err != nil || parsed.Scheme == "" || parsed.User == nil {
		return remote
	}
	if sshSchemes[parsed.Scheme] {
		parsed.User = url.User(parsed.User.Username())
	} else {
		parsed.User = nil
	}
	return parsed.String()
}

// hostName is an SSH host or alias that can't be read as an option.
var hostName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// SSHHosts asks ssh -G, which reads the member's own SSH config as a clone or
// push from the folder would.
func SSHHosts(ctx context.Context, alias string) string {
	if !hostName.MatchString(alias) {
		return alias
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	config, err := exec.CommandContext(ctx, "ssh", "-G", alias).Output() //nolint:gosec // an argument list, and the alias is a host name, never an option
	if err != nil {
		return alias
	}
	return hostIn(string(config), alias)
}

// hostIn reads the hostname line of ssh -G's settings.
func hostIn(config, alias string) string {
	for _, line := range strings.Split(config, "\n") {
		if host, ok := strings.CutPrefix(strings.TrimSpace(line), "hostname "); ok && hostName.MatchString(host) {
			return host
		}
	}
	return alias
}

// ExpandHome turns a leading ~ into the home folder.
func ExpandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// DisplayPath names path the way the member reads it, with ~ for home.
func DisplayPath(path, home string) string {
	if home != "" && (path == home || strings.HasPrefix(path, home+string(filepath.Separator))) {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

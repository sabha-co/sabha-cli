package tasks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// BranchFormat is the only shape of branch the connector pushes: Sabha names
// each thread's branch sabha/<first task id>, never a branch people share.
var BranchFormat = regexp.MustCompile(`^sabha/[0-9]{1,18}$`)

// gitSettings turn off everything a repository could use to run a command of
// its choosing while the connector works in it.
var gitSettings = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never"}

// gitRedirects are variables that would point git at another repository.
var gitRedirects = []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
	"GIT_NAMESPACE=", "GIT_COMMON_DIR=", "GIT_PREFIX=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT="}

// git runs git in dir with hooks, fsmonitor and the ext transport off. The
// member's own git config still applies: it names them as author and holds
// their credential helper, and no task can write it.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, gitSettings...), args...)...) //nolint:gosec // git with an argument list
	cmd.Dir = dir
	cmd.Env = gitEnv()
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	text := strings.TrimSpace(output.String())
	if err != nil {
		return text, fmt.Errorf("git %s: %w: %s", args[0], err, firstLine(text))
	}
	return text, nil
}

func gitEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	for _, variable := range os.Environ() {
		redirect := false
		for _, prefix := range gitRedirects {
			if strings.HasPrefix(variable, prefix) || strings.HasPrefix(variable, "GIT_CONFIG_KEY_") || strings.HasPrefix(variable, "GIT_CONFIG_VALUE_") {
				redirect = true
				break
			}
		}
		if !redirect {
			env = append(env, variable)
		}
	}
	return env
}

// originOf is the folder's origin, without any credentials written into it.
func originOf(ctx context.Context, folder string) string {
	origin, err := git(ctx, folder, "config", "--get", "remote.origin.url")
	if err != nil {
		return ""
	}
	return origin
}

// withoutCredentials drops the user and password from an https or ssh URL
// before it's reported; scp-style addresses (git@host:path) carry none.
func withoutCredentials(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.User == nil {
		return origin
	}
	if parsed.Scheme == "ssh" {
		parsed.User = url.User(parsed.User.Username())
	} else {
		parsed.User = nil
	}
	return parsed.String()
}

// defaultBranch is the origin's default branch: what the folder last heard,
// else what the origin says now, else the folder's own branch.
func defaultBranch(ctx context.Context, folder string) string {
	if head, err := git(ctx, folder, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if branch, ok := strings.CutPrefix(head, "origin/"); ok && branch != "" {
			return branch
		}
	}
	if remote, err := git(ctx, folder, "ls-remote", "--symref", "origin", "HEAD"); err == nil {
		for _, line := range strings.Split(remote, "\n") {
			if rest, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
				if branch, _, ok := strings.Cut(rest, "\t"); ok {
					return branch
				}
			}
		}
	}
	if branch, err := git(ctx, folder, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		return branch
	}
	return "main"
}

// validBranchName reports whether name is a branch name git accepts and that
// can't be read as an option.
func validBranchName(ctx context.Context, name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	_, err := git(ctx, os.TempDir(), "check-ref-format", "--branch", name)
	return err == nil
}

// prepareClone makes the thread's clone, or finds the one an earlier task in
// the thread left: a fresh copy of the folder, its origin the folder's origin,
// on the thread's branch from the origin's default branch, or from the branch
// itself if an earlier task already pushed it.
func prepareClone(ctx context.Context, dir string, record Record) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return configIntact(dir)
	}

	building := dir + ".new"
	os.RemoveAll(building) //nolint:errcheck,gosec // a leftover from an interrupted clone
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, filepath.Dir(dir), "clone", "--quiet", "--no-checkout", record.Folder, building); err != nil {
		return err
	}
	if _, err := git(ctx, building, "remote", "set-url", "origin", record.Origin); err != nil {
		return err
	}

	start := ""
	if _, err := git(ctx, building, "fetch", "--quiet", "origin", "+refs/heads/"+record.Branch+":refs/remotes/origin/"+record.Branch); err == nil {
		start = "refs/remotes/origin/" + record.Branch
	} else if _, err := git(ctx, building, "fetch", "--quiet", "origin", "+refs/heads/"+record.Base+":refs/remotes/origin/"+record.Base); err == nil {
		start = "refs/remotes/origin/" + record.Base
	} else if _, err := git(ctx, building, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+record.Base); err == nil {
		// Offline: the folder's own copy of the base, as cloned.
		start = "refs/remotes/origin/" + record.Base
	} else {
		return fmt.Errorf("couldn't find %s on the origin or in %s", record.Base, record.Folder)
	}
	if _, err := git(ctx, building, "checkout", "--quiet", "--no-track", "-b", record.Branch, start); err != nil {
		return err
	}

	if err := os.Rename(building, dir); err != nil {
		return err
	}
	return remember(dir)
}

// expectedConfig is where the clone's .git/config is kept as the connector
// left it, outside the clone.
func expectedConfig(dir string) string { return dir + ".git-config" }

func remember(dir string) error {
	config, err := os.ReadFile(filepath.Join(dir, ".git", "config")) //nolint:gosec // the connector's own clone
	if err != nil {
		return err
	}
	return os.WriteFile(expectedConfig(dir), config, 0o600) //nolint:gosec // the connector's own record beside the clone it made
}

// errConfigChanged means the clone's git settings aren't the ones the connector
// wrote: something in the task changed them, so nothing more runs in it.
var errConfigChanged = errors.New("the clone's git settings changed during the task")

// configIntact checks the clone's .git/config before any git command reads it.
func configIntact(dir string) error {
	want, err := os.ReadFile(expectedConfig(dir))
	if err != nil {
		return errConfigChanged
	}
	got, err := os.ReadFile(filepath.Join(dir, ".git", "config")) //nolint:gosec // the connector's own clone
	if err != nil || !bytes.Equal(got, want) {
		return errConfigChanged
	}
	return nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

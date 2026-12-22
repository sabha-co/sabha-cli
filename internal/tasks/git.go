package tasks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sabha-co/sabha-cli/internal/gitcmd"
)

// BranchFormat is the only shape of branch the connector pushes: Sabha names
// each thread's branch sabha/<first task id>, never a branch people share, and
// a task whose thread's branch moved while it ran goes beside it as
// sabha/<first task id>-<task id>.
var BranchFormat = regexp.MustCompile(`^sabha/[0-9]{1,18}(-[0-9]{1,18})?$`)

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitcmd.Run(ctx, dir, args...)
}

// originOf is the folder's origin, without any credentials written into it.
func originOf(ctx context.Context, folder string) string {
	origin, err := git(ctx, folder, "config", "--get", "remote.origin.url")
	if err != nil {
		return ""
	}
	return origin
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
// the thread left, and returns the commit the task starts from. A new clone
// is a fresh copy of the folder, its origin the folder's origin. A new task
// starts from the thread's branch as the origin has it now, since a
// teammate's task may have pushed to it from their own computer, or from the
// origin's default branch before anything is pushed; what an earlier task
// left in the clone and didn't push is dropped. A task carried on keeps its
// clone as it left it.
func prepareClone(ctx context.Context, dir string, record Record, fresh bool) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		if err := configIntact(dir); err != nil {
			return "", err
		}
		if !fresh {
			return record.Start, nil
		}
		start, err := startingPoint(ctx, dir, record)
		if err != nil {
			return "", err
		}
		return checkout(ctx, dir, record.Branch, start)
	}

	building := dir + ".new"
	os.RemoveAll(building) //nolint:errcheck,gosec // a leftover from an interrupted clone
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", err
	}
	if _, err := git(ctx, filepath.Dir(dir), "clone", "--quiet", "--no-checkout", record.Folder, building); err != nil {
		return "", err
	}
	if _, err := git(ctx, building, "remote", "set-url", "origin", record.Origin); err != nil {
		return "", err
	}
	start, err := startingPoint(ctx, building, record)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, building, "checkout", "--quiet", "--no-track", "-b", record.Branch, start); err != nil {
		return "", err
	}

	if err := os.Rename(building, dir); err != nil {
		return "", err
	}
	if err := remember(dir); err != nil {
		return "", err
	}
	return git(ctx, dir, "rev-parse", "HEAD")
}

// startingPoint is where the thread's next task begins: its branch on the
// origin, else the copy of it the clone already holds, as when the origin
// deleted it once merged, else the base on the origin, else, offline, the
// folder's own copy of the base, as cloned.
func startingPoint(ctx context.Context, dir string, record Record) (string, error) {
	branch, base := "refs/remotes/origin/"+record.Branch, "refs/remotes/origin/"+record.Base
	if _, err := git(ctx, dir, "fetch", "--quiet", "origin", "+refs/heads/"+record.Branch+":"+branch); err == nil {
		return branch, nil
	}
	if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", branch); err == nil {
		return branch, nil
	}
	if _, err := git(ctx, dir, "fetch", "--quiet", "origin", "+refs/heads/"+record.Base+":"+base); err == nil {
		return base, nil
	}
	if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", base); err == nil {
		return base, nil
	}
	return "", fmt.Errorf("couldn't find %s on the origin or in %s", record.Base, record.Folder)
}

// checkout puts the clone on branch at start, dropping every change and new
// file not committed there, and returns the commit it's at. Ignored files,
// such as installed dependencies, stay for the next task.
func checkout(ctx context.Context, dir, branch, start string) (string, error) {
	if _, err := git(ctx, dir, "checkout", "--quiet", "--force", "--no-track", "-B", branch, start); err != nil {
		return "", err
	}
	if _, err := git(ctx, dir, "clean", "--quiet", "-ffd"); err != nil {
		return "", err
	}
	return git(ctx, dir, "rev-parse", "HEAD")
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

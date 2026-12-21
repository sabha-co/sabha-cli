package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ciPaths are the files CI runs from the pushed branch, usually with the
// repository's secrets. A change to any holds the push for its owner.
var (
	ciFolders = []string{".github/workflows/", ".github/actions/", ".circleci/", ".buildkite/"}
	ciFiles   = []string{".gitlab-ci.yml", "azure-pipelines.yml", "Jenkinsfile", "bitbucket-pipelines.yml"}
)

func isCIFile(path string) bool {
	for _, folder := range ciFolders {
		if strings.HasPrefix(path, folder) {
			return true
		}
	}
	for _, name := range ciFiles {
		if path == name {
			return true
		}
	}
	return false
}

// commit records everything the task changed on the thread's branch.
func commit(ctx context.Context, dir string, record Record, summary string) error {
	if err := configIntact(dir); err != nil {
		return err
	}
	if err := onBranch(ctx, dir, record.Branch); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "add", "--all"); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "diff", "--cached", "--quiet"); err == nil {
		return nil
	}

	args := []string{}
	if email, _ := git(ctx, dir, "config", "user.email"); email == "" {
		args = append(args, "-c", "user.name=sabha", "-c", "user.email=sabha@localhost")
	}
	title := commitTitle(summary)
	if title == "" {
		title = fmt.Sprintf("Sabha task %d", record.ID)
	}
	message := fmt.Sprintf("%s\n\nMade by %s through Sabha, task %d.", title, record.Runtime, record.ID)
	_, err := git(ctx, dir, append(args, "commit", "--quiet", "--no-verify", "-m", message)...)
	return err
}

// commitTitle is the summary's first sentence, cut to a commit subject's
// usual 72 characters on a word.
func commitTitle(summary string) string {
	title := firstLine(summary)
	if end := strings.Index(title, ". "); end > 0 {
		title = title[:end]
	}
	title = strings.TrimSuffix(title, ".")
	words := []rune(title)
	if len(words) <= 72 {
		return title
	}
	cut := string(words[:71])
	if space := strings.LastIndexByte(cut, ' '); space > 40 {
		cut = cut[:space]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// unpushed are the files changed since the branch was last pushed, or since
// the base for a branch never pushed, renames and deletions included.
func unpushed(ctx context.Context, dir string, record Record) ([]string, error) {
	since, err := pushedFrom(ctx, dir, record)
	if err != nil {
		return nil, err
	}
	changed, err := git(ctx, dir, "diff", "--name-only", "--no-renames", "-z", since, "HEAD")
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(changed, func(r rune) bool { return r == 0 }), nil
}

func pushedFrom(ctx context.Context, dir string, record Record) (string, error) {
	pushed := "refs/remotes/origin/" + record.Branch
	if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", pushed); err == nil {
		return pushed, nil
	}
	return git(ctx, dir, "merge-base", "HEAD", "refs/remotes/origin/"+record.Base)
}

// heldFiles are the CI files among changed.
func heldFiles(changed []string) []string {
	held := []string{}
	for _, path := range changed {
		if isCIFile(path) {
			held = append(held, path)
		}
	}
	return held
}

// push sends the thread's branch to the origin: only that branch, never by
// force, after checking the clone's settings are still the connector's own.
func push(ctx context.Context, dir string, record Record) error {
	if !BranchFormat.MatchString(record.Branch) {
		return fmt.Errorf("refusing to push %q", record.Branch)
	}
	if err := configIntact(dir); err != nil {
		return err
	}
	if err := onBranch(ctx, dir, record.Branch); err != nil {
		return err
	}
	if since, err := pushedFrom(ctx, dir, record); err == nil {
		if count, err := git(ctx, dir, "rev-list", "--count", since+"..HEAD"); err == nil && count == "0" {
			return nil
		}
	}
	_, err := git(ctx, dir, "push", "--quiet", "--no-verify", "origin", "HEAD:refs/heads/"+record.Branch)
	if err != nil {
		return err
	}
	// The remote-tracking ref marks what's pushed, so a later task holds only
	// for CI files it changes itself.
	_, err = git(ctx, dir, "update-ref", "refs/remotes/origin/"+record.Branch, "HEAD")
	return err
}

func onBranch(ctx context.Context, dir, branch string) error {
	head, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || head != branch {
		return errors.New("the clone isn't on its task's branch")
	}
	return nil
}

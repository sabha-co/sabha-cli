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

// push sends the task's commits to the origin and returns the branch they
// went to: the thread's branch, or, when that moved on the origin since the
// task started, as when a teammate's task pushed to it from their computer, a
// branch of the task's own beside it, so nobody's work is overwritten. Only
// those branches, never by force, after checking the clone's settings are
// still the connector's own.
func push(ctx context.Context, dir string, record Record) (string, error) {
	if !BranchFormat.MatchString(record.Branch) {
		return "", fmt.Errorf("refusing to push %q", record.Branch)
	}
	if err := configIntact(dir); err != nil {
		return "", err
	}
	if err := onBranch(ctx, dir, record.Branch); err != nil {
		return "", err
	}
	if moved(ctx, dir, record) {
		return pushAside(ctx, dir, record)
	}
	if since, err := pushedFrom(ctx, dir, record); err == nil {
		if count, err := git(ctx, dir, "rev-list", "--count", since+"..HEAD"); err == nil && count == "0" {
			return record.Branch, nil
		}
	}
	if _, err := git(ctx, dir, "push", "--quiet", "--no-verify", "origin", "HEAD:refs/heads/"+record.Branch); err != nil {
		return "", err
	}
	// The remote-tracking ref marks what's pushed, so a later task holds only
	// for CI files it changes itself.
	_, err := git(ctx, dir, "update-ref", "refs/remotes/origin/"+record.Branch, "HEAD")
	return record.Branch, err
}

// moved reports whether the thread's branch on the origin is somewhere other
// than where the task started or what it would push. A branch the origin
// doesn't have, or one it can't be asked about, hasn't moved: a push there
// creates it, or fails without overwriting anything.
func moved(ctx context.Context, dir string, record Record) bool {
	tracking := "refs/remotes/origin/" + record.Branch
	if _, err := git(ctx, dir, "fetch", "--quiet", "origin", "+refs/heads/"+record.Branch+":"+tracking); err != nil {
		return false
	}
	tip, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", tracking)
	if err != nil {
		return true
	}
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	return err != nil || (tip != record.Start && tip != head)
}

// pushAside pushes the task's commits to sabha/<id>-<task id>, then puts the
// clone back on the thread's branch as the origin has it, for the thread's
// next task here.
func pushAside(ctx context.Context, dir string, record Record) (string, error) {
	aside := fmt.Sprintf("%s-%d", record.Branch, record.ID)
	if !BranchFormat.MatchString(aside) {
		return "", fmt.Errorf("refusing to push %q", aside)
	}
	if _, err := git(ctx, dir, "push", "--quiet", "--no-verify", "origin", "HEAD:refs/heads/"+aside); err != nil {
		return "", err
	}
	if _, err := checkout(ctx, dir, record.Branch, "refs/remotes/origin/"+record.Branch); err != nil {
		return "", err
	}
	return aside, nil
}

func onBranch(ctx context.Context, dir, branch string) error {
	head, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || head != branch {
		return errors.New("the clone isn't on its task's branch")
	}
	return nil
}

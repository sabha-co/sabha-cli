package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCommitAndPushRunNoHooksEvenWhenTheClonesConfigNamesSome(t *testing.T) {
	w := newWorld(t)
	record := Record{ID: 1, Folder: w.source, Runtime: "claude", Branch: "sabha/1", Base: "main", Origin: w.origin}
	clone := filepath.Join(w.data, "clones", "sabha-1")
	start, err := prepareClone(context.Background(), clone, record, true)
	if err != nil {
		t.Fatal(err)
	}
	record.Start = start

	hooks := filepath.Join(w.home, "hooks")
	marker := filepath.Join(w.home, "hook-ran")
	os.MkdirAll(hooks, 0o755) //nolint:errcheck,gosec // checked by the hooks running or not
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "pre-push", "reference-transaction"} {
		os.WriteFile(filepath.Join(hooks, hook), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755) //nolint:errcheck,gosec // a test hook
	}
	w.git(clone, "config", "core.hooksPath", hooks)
	if err := remember(clone); err != nil {
		t.Fatal(err)
	}

	os.WriteFile(filepath.Join(clone, "app.txt"), []byte("hello\n"), 0o644) //nolint:errcheck,gosec // checked by the push
	if err := commit(context.Background(), clone, record, "Add app.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := push(context.Background(), clone, record); err != nil {
		t.Fatal(err)
	}

	if files := w.pushed("sabha/1"); files["app.txt"] != "hello" {
		t.Errorf("the origin has %v", files)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("a hook ran")
	}
}

func TestBranchFormatTakesOnlyAThreadsBranchOrOneBesideIt(t *testing.T) {
	cases := []struct {
		branch string
		ok     bool
	}{
		{"sabha/58", true},
		{"sabha/58-7", true},
		{"main", false},
		{"sabha/", false},
		{"sabha/58-", false},
		{"sabha/-7", false},
		{"sabha/58-7-1", false},
		{"sabha/58/7", false},
		{"sabha/feature", false},
		{"refs/heads/sabha/58", false},
		{"sabha/58\n", false},
	}
	for _, c := range cases {
		if got := BranchFormat.MatchString(c.branch); got != c.ok {
			t.Errorf("BranchFormat.MatchString(%q) = %v, want %v", c.branch, got, c.ok)
		}
	}
}

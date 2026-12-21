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
	if err := prepareClone(context.Background(), clone, record); err != nil {
		t.Fatal(err)
	}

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
	if err := push(context.Background(), clone, record); err != nil {
		t.Fatal(err)
	}

	if files := w.pushed("sabha/1"); files["app.txt"] != "hello" {
		t.Errorf("the origin has %v", files)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("a hook ran")
	}
}

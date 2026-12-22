package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
)

// The states a task is kept in on this computer.
const (
	stateRunning   = "running"
	stateHeld      = "held"
	stateDone      = "done"
	stateFailed    = "failed"
	stateCancelled = "cancelled"
)

// Record is what the connector keeps about a task, so it can carry on, stop or
// push it after a restart.
type Record struct {
	ID        int64    `json:"id"`
	Folder    string   `json:"folder"`
	Runtime   string   `json:"runtime"`
	Branch    string   `json:"branch"`
	Base      string   `json:"base_branch"`
	Origin    string   `json:"origin_url"`
	Clone     string   `json:"clone"`
	Session   string   `json:"session,omitempty"`
	Hosts     []string `json:"hosts"`
	State     string   `json:"state"`
	Summary   string   `json:"summary,omitempty"`
	HeldFiles []string `json:"held_files,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Detail    string   `json:"detail,omitempty"`

	// Start is the commit the task began from in its clone.
	Start string `json:"start_commit,omitempty"`
	// Pushed is the branch the task's commits went to, when not its thread's.
	Pushed string `json:"pushed_branch,omitempty"`
}

// finished reports whether the task reached an end Sabha has been told of.
func (r Record) finished() bool {
	return r.State == stateHeld || r.State == stateDone || r.State == stateFailed || r.State == stateCancelled
}

// Store keeps one file per task in a folder only its owner can read.
type Store struct{ Dir string }

func (s Store) path(id int64) string {
	return filepath.Join(s.Dir, strconv.FormatInt(id, 10)+".json")
}

// Load returns the task's record, and false when there's none.
func (s Store) Load(id int64) (Record, bool) {
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return Record{}, false
	}
	var record Record
	if json.Unmarshal(data, &record) != nil || record.ID != id {
		return Record{}, false
	}
	return record, true
}

// Save writes the record whole, beside the old one first.
func (s Store) Save(record Record) error {
	if record.ID <= 0 {
		return errors.New("a task record needs its id")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(s.Dir, ".task-*")
	if err != nil {
		return err
	}
	defer os.Remove(next.Name()) //nolint:errcheck // gone after the rename
	if _, err := next.Write(data); err != nil {
		next.Close() //nolint:errcheck,gosec // the write error is the one to report
		return err
	}
	if err := next.Close(); err != nil {
		return err
	}
	return os.Rename(next.Name(), s.path(record.ID))
}

// TaskDir is where a task's runtime settings go, outside its clone.
func (s Store) TaskDir(id int64) (string, error) {
	dir := filepath.Join(s.Dir, strconv.FormatInt(id, 10))
	return dir, os.MkdirAll(dir, 0o700)
}

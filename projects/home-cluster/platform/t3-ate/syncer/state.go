package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
)

// stateFile keeps what a restart of the daemon must not forget. It has one
// record for each T3 session that has a thread, or had one that the user
// deleted. A session with a record gets no new thread.
type stateFile struct {
	path    string // empty: memory only
	records map[string]record
	changed bool
}

type record struct {
	// State is the last actor state that the thread reflects. It is empty
	// while the thread moves and after a failed call.
	State string `json:"state,omitempty"`
}

// openState reads the state file. No retry can read a damaged file, so it moves
// aside and the daemon starts without a record.
func openState(path string, log io.Writer) (*stateFile, error) {
	f := &stateFile{path: path, records: map[string]record{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state file: %w", err)
	}
	records := map[string]record{}
	if err := json.Unmarshal(data, &records); err != nil {
		damaged := path + ".damaged"
		fmt.Fprintf(log, "t3-ate-sync: the state file is damaged and moves to %s: %v\n", damaged, err)
		return f, os.Rename(path, damaged)
	}
	maps.Copy(f.records, records)
	return f, nil
}

func (f *stateFile) get(session string) (record, bool) {
	r, ok := f.records[session]
	return r, ok
}

// set reports whether it changed the record.
func (f *stateFile) set(session string, r record) bool {
	if old, ok := f.records[session]; ok && old == r {
		return false
	}
	f.records[session] = r
	f.changed = true
	return true
}

func (f *stateFile) remove(session string) {
	delete(f.records, session)
	f.changed = true
}

// save replaces the file in one step, so a crash leaves the old or the new one.
func (f *stateFile) save() error {
	if f.path == "" || !f.changed {
		return nil
	}
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := errors.Join(json.NewEncoder(tmp).Encode(f.records), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return err
	}
	f.changed = false
	return nil
}

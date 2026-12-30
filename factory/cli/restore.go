package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itumor/proofmill/factory/audit"
)

// checkBackup says what a restore of the folder backup to the folder data would bring back. It only
// reads, and it prints nothing about the files of a backup whose audit log is not valid.
func checkBackup(backup, data string) error {
	logFile := audit.File(backup)
	if _, err := os.Stat(logFile); err != nil { // Verify calls a missing log valid
		return fmt.Errorf("the backup %s has no audit log to check: %w", backup, err)
	}
	bad, problem, err := audit.Verify(logFile, 0, "")
	if err != nil {
		return err
	}
	if problem != "" {
		return fmt.Errorf("do not restore %s: record %d of its audit log was %s", backup, bad, problem)
	}
	files, err := stateFiles(backup)
	if err != nil {
		return err
	}
	var lines []string // printed at the end, because half a list looks like a whole one
	for _, name := range files {
		saved, err := os.Stat(filepath.Join(backup, name))
		if err != nil {
			return err
		}
		line := "copy  " + name
		now, err := os.Stat(filepath.Join(data, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && now.ModTime().After(saved.ModTime()) {
			line = "skip  " + name + "  (the data folder has a newer one)"
		}
		lines = append(lines, line)
	}
	fmt.Println("the audit log is valid")
	for _, line := range lines {
		fmt.Println(line)
	}
	if len(lines) == 0 {
		fmt.Println("the backup has no ledger or lease files")
	}
	return nil
}

// stateFiles returns the lease and ledger files of a data folder, relative to it.
func stateFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if e.Name() == "leases.json" || e.Name() == "requests.json" {
			files = append(files, e.Name())
		}
		if !strings.HasPrefix(e.Name(), "route-") {
			continue
		}
		tickets := filepath.Join(dir, e.Name(), "tickets")
		if _, err := os.Stat(tickets); errors.Is(err, fs.ErrNotExist) {
			continue // no ticket of this route ran yet
		}
		err := filepath.WalkDir(tickets, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".new-") { // a killed process left this draft
				return err
			}
			name, err := filepath.Rel(dir, path)
			files = append(files, name)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

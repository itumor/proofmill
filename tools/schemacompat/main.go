// Command schemacompat compares two JSON schema files and prints each required
// property and each enum value that the old one has and the new one lacks.
//
// Usage:
//
//	schemacompat OLD NEW
//
// The exit status is 0 without a finding, 1 with one, and 2 when the arguments
// are wrong or a file cannot be read as a schema.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

const (
	exitCompatible = 0
	exitFindings   = 1
	exitError      = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: schemacompat OLD NEW") //nolint:errcheck // stderr write failure is unrecoverable
		return exitError
	}
	found, err := compareFiles(args[0], args[1])
	if err != nil {
		fmt.Fprintf(stderr, "schemacompat: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return exitError
	}
	for _, f := range found {
		fmt.Fprintln(stdout, f) //nolint:errcheck // stdout write failure is unrecoverable
	}
	if len(found) > 0 {
		return exitFindings
	}
	return exitCompatible
}

func compareFiles(oldPath, currentPath string) ([]string, error) {
	old, err := readContents(oldPath)
	if err != nil {
		return nil, err
	}
	current, err := readContents(currentPath)
	if err != nil {
		return nil, err
	}
	return compare(old, current), nil
}

func readContents(path string) (contents, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the file to read
	if err != nil {
		return contents{}, fmt.Errorf("read the schema: %w", err)
	}
	var root schema
	if err := json.Unmarshal(data, &root); err != nil {
		return contents{}, fmt.Errorf("decode %s: %w", path, err)
	}
	c, err := collect(root)
	if err != nil {
		return contents{}, fmt.Errorf("walk %s: %w", path, err)
	}
	return c, nil
}

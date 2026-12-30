// Package decision checks decision records: proposals for the design of a larger change, which a person
// accepts or rejects before anybody writes code. A record is text. It changes no plan and no policy.
package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/results"
)

func init() {
	command.All["decision"] = command.Command{Help: "check [--repo DIR] FILE: check a proposed decision record and the files of the repo that it relies on; only reads",
		Run: func(_ context.Context, _ command.Env, args []string) error { return run(os.Stdout, args) }}
}

// ErrAccepted refuses a record that says itself that it was accepted.
var ErrAccepted = errors.New("status: only a person sets accepted, in the forge; a new record is proposed")

func run(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("decision check", flag.ContinueOnError)
	repo := fs.String("repo", ".", "top folder of the repo that the evidence belongs to")
	if len(args) == 0 || args[0] != "check" {
		return errors.New("decision only knows: decision check [--repo DIR] FILE")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("decision check needs one file, and --repo stands before it")
	}
	b, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	if err := Check(b, *repo); err != nil {
		return fmt.Errorf("%s refused: %w", fs.Arg(0), err)
	}
	_, err = fmt.Fprintln(w, "ok")
	return err
}

// Check refuses a record with a missing, empty or unknown field, one that is not a proposal, and one that
// relies on a file that the repo does not have.
func Check(record []byte, repo string) error {
	if !json.Valid(record) {
		return errors.New("it is not one JSON object")
	}
	if key := repeated(json.NewDecoder(bytes.NewReader(record))); key != "" {
		return fmt.Errorf("the field %s stands there twice, so a person may read another value than this check", results.Plain(key))
	}
	schema, err := proofmill.Contracts.ReadFile("contracts/decision.json")
	if err != nil {
		return err
	}
	if err := contract.ValidateJSON("decision", schema, "", json.RawMessage(record)); err != nil {
		return errors.New(results.Plain(err.Error())) // it can hold names of fields from the file
	}
	var r struct {
		Status   string
		Evidence []string
	}
	if err := json.Unmarshal(record, &r); err != nil {
		return err
	}
	if r.Status == "accepted" {
		return ErrAccepted
	}
	root, err := os.OpenRoot(repo) // no path and no link leads out of it
	if err != nil {
		return err
	}
	defer root.Close()
	var missing []string
	for _, name := range r.Evidence {
		if info, err := root.Stat(filepath.FromSlash(name)); err != nil || !info.Mode().IsRegular() {
			missing = append(missing, results.Plain(name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("evidence: the repo has no such file: %s", strings.Join(missing, ", "))
	}
	return nil
}

// repeated returns the first field that one object has twice. The JSON behind d is valid.
func repeated(d *json.Decoder) string {
	t, _ := d.Token()
	open, ok := t.(json.Delim)
	if !ok {
		return ""
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			t, _ := d.Token()
			key, _ := t.(string)
			if seen[key] {
				return key
			}
			seen[key] = true
		}
		if key := repeated(d); key != "" {
			return key
		}
	}
	_, _ = d.Token() // the end of it
	return ""
}

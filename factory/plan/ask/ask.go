// Package ask gives one question to a model in a sandbox and takes back one JSON file.
//
// The question is a folder. PROMPT.md holds only text of ours; tickets, diffs and repo files are
// separate files that the prompt calls data. The harness is started like a writer: its plan says
// to read PROMPT.md and to write the answer file.
package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

const maxAnswer = 1 << 20

type Question struct {
	Sandbox ports.Sandbox
	Worker  ports.Worker
	Role    string
	Ticket  contract.Ticket
	Dir     string // the folder with the data; ask adds PROMPT.md
	Prompt  string
	Answer  string // name of the JSON file
	Limits  contract.Limits
	// Take reads the answer. Its error goes back to the model, which may try once more.
	Take func(answer []byte) error
}

// Do asks, and asks once more when the answer cannot be used.
func Do(ctx context.Context, q Question) (used contract.Usage, err error) {
	if err := os.WriteFile(filepath.Join(q.Dir, "PROMPT.md"), []byte(q.Prompt), 0o600); err != nil {
		return used, err
	}
	task := contract.Plan{
		Scope:            "Read PROMPT.md in this folder and do what it says. Write the answer to " + q.Answer + ". Change no other file.",
		Changes:          []contract.Change{{Repo: q.Role, Files: []string{q.Answer}}},
		RiskClass:        "docs",
		AcceptanceChecks: []contract.Check{{Name: "answer", Command: "test -s " + q.Answer}},
		ExpectedResult:   q.Answer + " holds one JSON document in the form that PROMPT.md describes",
	}
	feedback := ""
	for range 2 {
		var b []byte
		var one contract.Usage
		b, one, err = q.once(ctx, task, feedback)
		used = used.Add(one)
		if err != nil {
			return used, err
		}
		if err = q.Take(b); err == nil {
			return used, nil
		}
		feedback = "The answer in " + q.Answer + " cannot be used: " + err.Error()
	}
	return used, fmt.Errorf("the %s gave no usable answer: %w", q.Role, err)
}

func (q Question) once(ctx context.Context, task contract.Plan, feedback string) ([]byte, contract.Usage, error) {
	result, remove, err := scratch.Dir("proofmill-answer-")
	if err != nil {
		return nil, contract.Usage{}, err
	}
	defer remove()
	o, err := q.Sandbox.Run(ctx, ports.Run{Image: q.Worker.Image, Source: q.Dir, Plan: task, Ticket: q.Ticket, Feedback: feedback,
		Command: q.Worker.Command, Limits: q.Limits, Role: q.Role, Result: result})
	if err == nil && o.ExitCode != 0 {
		err = fmt.Errorf("the %s ended with exit code %d", q.Role, o.ExitCode)
	}
	if err != nil {
		return nil, o.Usage, err
	}
	b, err := read(result, q.Answer)
	return b, o.Usage, err
}

// read never leaves dir, also when the answer is a symbolic link. A missing file is an empty answer.
func read(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxAnswer {
		return nil, fmt.Errorf("the answer is not a normal file below %d bytes", maxAnswer)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxAnswer))
}

// JSON reads exactly one document into v and refuses unknown fields. A Markdown fence around it is fine.
func JSON(b []byte, v any) error {
	b = bytes.TrimSpace(b)
	if bytes.HasPrefix(b, []byte("```")) {
		_, b, _ = bytes.Cut(b, []byte("\n"))
		b = bytes.TrimSuffix(bytes.TrimSpace(b), []byte("```"))
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return fmt.Errorf("the file is missing or empty")
	}
	if err := unique(json.NewDecoder(bytes.NewReader(b))); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("the file holds more than one document")
	}
	return nil
}

// unique refuses an object that names a field twice. Go would take the last one, also when only
// the case differs, so that {"verdict":"reject","Verdict":"approve"} would approve. A few letters
// outside ASCII count as one inside it, and no field of ours has any.
func unique(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name := strings.ToLower(key.(string))
			if seen[name] || strings.ContainsFunc(name, func(r rune) bool { return r > 0x7f }) {
				return fmt.Errorf("the field %q is there twice or has a letter outside ASCII", name)
			}
			seen[name] = true
		}
		if err := unique(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

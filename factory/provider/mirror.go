package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/ports"
)

func init() {
	command.All["audit-mirror"] = command.Command{Help: "copy new audit records to the external provider of feature audit", Run: mirror}
}

// mirror sends each record once. It remembers the last one, so it also notices when the local log
// was cut or rewritten since the last copy.
func mirror(ctx context.Context, e command.Env, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	f := e.Config.Feature("audit")
	var name string
	for _, n := range f.Names() {
		if strings.HasPrefix(n, "exec:") {
			name = n
		}
	}
	if name == "" {
		return errors.New("feature audit has no provider exec:<command>")
	}
	p, err := New(ports.Env{Config: e.Config, Name: name, Settings: f.Settings})
	if err != nil {
		return err
	}
	log, err := audit.Open(filepath.Join(e.Data, "audit.jsonl"))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	var last struct {
		Seq  int    `json:"seq"`
		Hash string `json:"hash"`
	}
	file := filepath.Join(e.Data, "audit-mirror.json")
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &last)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return err
	}
	if last.Seq > 0 && (len(recs) < last.Seq || recs[last.Seq-1].Hash != last.Hash) {
		return fmt.Errorf("the local log was changed: record %d is not the one that was copied", last.Seq)
	}
	todo := recs[last.Seq:]
	for _, r := range todo {
		job := r.Job
		if job == "" {
			job = "-"
		}
		in := map[string]any{"at": r.At, "actor": r.Actor, "action": r.Action, "job": job, "detail": map[string]any{"record": r}}
		var out struct {
			Seq  int
			Hash string
		}
		if err := p.Call(ctx, "audit", "append", Key("append", r.Hash), in, &out); err != nil {
			return err
		}
		last.Seq, last.Hash = r.Seq, r.Hash
		if err := writeJSON(file, last); err != nil {
			return err
		}
	}
	fmt.Printf("%d records copied, %d in total\n", len(todo), last.Seq)
	return nil
}

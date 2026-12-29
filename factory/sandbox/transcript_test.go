package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/trace"
)

const talk = `{"type":"user","sessionId":"11111111-2222-4333-8444-555555555555","message":{"role":"user","content":"Fix it"}}` + "\n"

func packed(h tar.Header, body string) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if h.Typeflag == tar.TypeReg && h.Size == 0 {
		h.Size = int64(len(body))
	}
	h.Mode = 0o600
	w.WriteHeader(&h)
	w.Write([]byte(body))
	w.Flush()
	return append(b.Bytes(), make([]byte, 1024)...)
}

func TestTheTranscriptIsTheSecondArchive(t *testing.T) {
	files := append(packed(tar.Header{Name: "a.txt", Typeflag: tar.TypeReg}, "new"), make([]byte, 8192)...) // tar fills up to a block of its own
	plain := tar.Header{Name: transcriptName, Typeflag: tar.TypeReg}
	good := packed(plain, talk)
	for name, c := range map[string]struct {
		sent   []byte
		role   string
		result bool
		days   int
		want   string // the record
	}{
		"good (control)":       {append(bytes.Clone(files), good...), "writer", true, 14, "transcript.kept"},
		"no files come back":   {good, "planner", false, 14, "transcript.kept"},
		"none":                 {files, "writer", true, 14, ""},
		"an empty archive":     {append(bytes.Clone(files), make([]byte, 10240)...), "writer", true, 14, ""},
		"switched off":         {append(bytes.Clone(files), good...), "writer", true, 0, ""},
		"no model":             {append(bytes.Clone(files), good...), "", true, 14, ""},
		"in the repo":          {packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeReg}, talk), "writer", true, 14, ""},
		"a link":               {append(bytes.Clone(files), packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, "")...), "writer", true, 14, "it is no plain file"},
		"a hard link":          {append(bytes.Clone(files), packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeLink, Linkname: "a.txt"}, "")...), "writer", true, 14, "it is no plain file"},
		"a folder":             {append(bytes.Clone(files), packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeDir}, "")...), "writer", true, 14, "it is no plain file"},
		"a strange name":       {append(bytes.Clone(files), packed(tar.Header{Name: "../../x.jsonl", Typeflag: tar.TypeReg}, talk)...), "writer", true, 14, "it is no plain file"},
		"too large":            {append(bytes.Clone(files), packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeReg, Size: trace.MaxTranscript + 1}, talk)...), "writer", true, 14, "it is larger than 16 MB"},
		"shorter than it says": {append(bytes.Clone(files), packed(tar.Header{Name: transcriptName, Typeflag: tar.TypeReg, Size: 9000}, talk)...), "writer", true, 14, "it cannot be read"},
		"noise":                {append(bytes.Clone(files), bytes.Repeat([]byte("noise"), 4000)...), "writer", true, 14, "it cannot be read"},
		"no transcript":        {append(bytes.Clone(files), packed(plain, "#!/bin/sh\n")...), "writer", true, 14, "it is no transcript"},
	} {
		data, sent := t.TempDir(), filepath.Join(t.TempDir(), "sent")
		os.WriteFile(sent, c.sent, 0o600)
		var records []string
		ctx, done := trace.Watch(t.Context(), data, "J-1", c.days, nil, func(action, _ string, detail any) error {
			why, _ := detail.(map[string]any)["reason"].(string)
			records = append(records, action+" "+why)
			return nil
		})
		r := ports.Run{Source: t.TempDir(), Role: c.role}
		if c.result {
			r.Result = t.TempDir()
		}
		ctx, cancel := context.WithCancel(ctx)
		_, err := exchange(ctx, cancel, exec.CommandContext(ctx, "sh", "-c", `cat >/dev/null; cat "$0"`, sent), r)
		if err != nil {
			t.Errorf("%s: a job fails for its transcript: %v", name, err)
		}
		if got := strings.Join(records, "; "); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
		if kept := len(trace.Transcripts(data, "J-1")) == 1; kept != (c.want == "transcript.kept") {
			t.Errorf("%s: kept %v", name, kept)
		}
		if c.result && name != "in the repo" {
			if b, _ := os.ReadFile(filepath.Join(r.Result, "a.txt")); string(b) != "new" {
				t.Errorf("%s: the files of the job are gone", name)
			}
		}
		done()
		cancel()
	}
}

func TestOnlyAModelIsAskedForATranscript(t *testing.T) {
	for _, c := range []struct {
		role string
		days int
		want string
	}{{"writer", 14, "1"}, {"writer", 0, ""}, {"", 14, ""}} {
		ctx, done := trace.Watch(t.Context(), t.TempDir(), "J-1", c.days, nil, func(string, string, any) error { return nil })
		if got := wanted(ctx, ports.Run{Role: c.role}); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
		done()
	}
	calls := fake(t, false)
	(Docker{}).Run(t.Context(), job(t))
	if !strings.Contains(calls(), "--env TRANSCRIPT= ") {
		t.Error(calls())
	}
}

// The steps come from the error output of the worker while it runs.
func TestStepsOfAWorker(t *testing.T) {
	data := t.TempDir()
	ctx, done := trace.Watch(t.Context(), data, "J-1", 0, nil, func(string, string, any) error { return nil })
	defer done()
	gate := filepath.Join(t.TempDir(), "go")
	if err := exec.Command("mkfifo", gate).Run(); err != nil {
		t.Skip("no mkfifo:", err)
	}
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/work/src/cart.go"}}]}}`
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := exchange(ctx, cancel, exec.CommandContext(ctx, "sh", "-c", `cat >/dev/null; echo "$1" >&2; cat "$0"`, gate, line), ports.Run{Source: t.TempDir(), Role: "writer"})
		ended <- err
	}()
	for seen := false; !seen; {
		select {
		case err := <-ended:
			t.Fatal("the worker ended before its step was seen:", err)
		default:
			l, _ := trace.Now(data, "J-1")
			seen = l.Role == "writer" && len(l.Steps) == 1 && l.Steps[0].Text == "reads cart.go"
		}
	}
	os.WriteFile(gate, nil, 0o600) // let it end
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if _, ok := trace.Now(data, "J-1"); ok {
		t.Error("nobody works any more")
	}
}

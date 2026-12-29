package e2e

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/trace"
)

// gnu is an image with GNU tar. The other one has the tar of busybox.
const gnu = "golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e"

const talk = `{"type":"user","sessionId":"11111111-2222-4333-8444-555555555555","message":{"role":"user","content":"TEXT"}}`

// A stub takes the place of Claude Code: it writes stream-json, waits, and leaves a transcript. Its
// steps are there while it works, the transcript afterwards, and nothing in it changes the job.
func TestTrace(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)
	leave := func(text string) string {
		return `[ -z "$TRANSCRIPT" ] || echo '` + strings.Replace(talk, "TEXT", text, 1) + `' > /work/proofmill-transcript.jsonl`
	}
	for name, c := range map[string]struct {
		image, leave, limits, want string
	}{
		"kept":                    {worker, leave("Fix it"), "", `"action":"transcript.kept"`},
		"kept, with GNU tar":      {gnu, leave("Fix it"), "", `"action":"transcript.kept"`},
		"none":                    {worker, "true", "", ""},
		"none, with GNU tar":      {gnu, "true", "", ""},
		"with a secret":           {worker, leave("take ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"), "", "it contains a "},
		"a link":                  {worker, "ln -s /etc/passwd /work/proofmill-transcript.jsonl", "", "it is no plain file"},
		"too large":               {worker, "head -c 17000000 /dev/zero > /work/proofmill-transcript.jsonl", "", "it is larger than 16 MB"},
		"something else":          {worker, "echo hello > /work/proofmill-transcript.jsonl", "", "it is no transcript of Claude Code"},
		"switched off, but there": {worker, "echo '" + talk + "' > /work/proofmill-transcript.jsonl", ", transcript_days: 0", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := "t" + random()[:8]
			s.newRepo(t, repo)
			step := `{"type":"assistant","message":{"content":[{"type":"text","text":"<b>I look</b>"},{"type":"tool_use","name":"Read","input":{"file_path":"/work/src/times.sh"}},{"type":"tool_use","name":"Bash","input":{"command":"sh test.sh --token=abc"}}]}}`
			j := newJob(t, bin, s, repo, ticket, "echo '"+step+"'; until [ -e /tmp/go ]; do sleep 0.1; done; "+fix+"; "+c.leave, "limits: { repair_rounds: 0"+c.limits+" }\n")
			file := filepath.Join(j.dir, "factory.yaml")
			b, _ := os.ReadFile(file)
			os.WriteFile(file, bytes.Replace(b, []byte(worker), []byte(c.image), 1), 0o600)

			type end struct {
				out string
				err error
			}
			ended := make(chan end, 1)
			go func() { out, err := j.run("run"); ended <- end{out, err} }()
			data := filepath.Join(j.dir, "data")
			var live trace.Live
			for len(live.Steps) < 3 {
				select {
				case e := <-ended:
					t.Fatalf("the job ended before its steps were seen: %v %s", e.err, e.out)
				case <-time.After(100 * time.Millisecond): // the file is all there is to look at
					live, _ = trace.Now(data, "T-1")
				}
			}
			got := ""
			for _, s := range live.Steps {
				got += s.Text + "\n"
			}
			if live.Role != "writer" || got != "says: <b>I look</b>\nreads times.sh\nruns sh\n" {
				t.Errorf("%s: %q", live.Role, got)
			}
			if len(trace.Transcripts(data, "T-1")) != 0 {
				t.Error("a transcript before the end")
			}
			owners, _ := filepath.Glob(filepath.Join(data, "route-*", "sandbox.owner"))
			if len(owners) != 1 {
				t.Fatal(owners)
			}
			owner, _ := os.ReadFile(owners[0])
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			ids, err := exec.CommandContext(ctx, "docker", "ps", "-q", "--filter", "label=proofmill.owner="+string(owner)).Output()
			if err != nil || len(strings.Fields(string(ids))) != 1 {
				t.Fatal(string(ids), err)
			}
			docker(t, "exec", strings.TrimSpace(string(ids)), "touch", "/tmp/go")
			e := <-ended
			_, pulls := s.seen(t, repo)
			if e.err != nil || len(pulls) != 1 {
				t.Errorf("the transcript changed the result of the job: %d requests, %v %s", len(pulls), e.err, e.out)
			}
			if _, ok := trace.Now(data, "T-1"); ok {
				t.Error("nobody works any more")
			}
			log, _ := os.ReadFile(filepath.Join(data, "audit.jsonl"))
			if c.want == "" && bytes.Contains(log, []byte(`"transcript.`)) || !bytes.Contains(log, []byte(c.want)) {
				t.Errorf("the log lacks %q, or says too much: %s", c.want, log)
			}
			kept, err := os.ReadFile(filepath.Join(data, "transcripts", "T-1", "writer.jsonl"))
			if (err == nil) != strings.Contains(c.want, "kept") || err == nil && !bytes.Contains(kept, []byte("Fix it")) {
				t.Errorf("%q %v", kept, err)
			}
			if err != nil {
				return
			}
			// Then a person opens it. A stub takes the place of Claude Code here as well.
			shim := t.TempDir()
			os.WriteFile(filepath.Join(shim, "claude"), []byte("#!/bin/sh\necho \"claude $*\"\nls \"$HOME\"/.claude/projects/*/\n"), 0o700)
			j.path = shim + string(os.PathListSeparator) + j.path
			if out, err := j.run("open", "T-1", "--terminal"); err != nil || strings.Count(out, "11111111-2222-4333-8444-555555555555") != 2 {
				t.Error(err, out)
			}
		})
	}
}

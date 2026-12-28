package provider

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A test bench that cannot fail proves nothing, so each planted fault must be found.
func TestTheKitFindsBrokenPrograms(t *testing.T) {
	const good = `in=$(cat); field() { printf %s "$in" | sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
for verb; do :; done # the last argument
case "$verb" in
start) h=$(field idempotency_key); echo x > "job-$h"; echo "{\"output\":{\"handle\":\"$h\"}}" ;;
status) [ -f "job-$(field handle)" ] || exit 4; echo '{"output":{"state":"succeeded","evidence":[{"name":"n","result":"passed","summary":"s"}]}}' ;;
cancel) echo '{"output":{"state":"cancelled"}}' ;;
*) exit 2 ;;
esac`
	for name, c := range map[string]struct{ old, new, want string }{
		"good":                 {"", "", ""},
		"other handle":         {`h=$(field idempotency_key)`, `h=$$`, "start again"},
		"unknown handle":       {"|| exit 4", "", "unknown handle"},
		"unknown handle, junk": {"|| exit 4", `|| { echo '{"output":{"state":"odd"}}'; exit; }`, "unknown handle"},
		"cancel goes on":       {`"cancelled"`, `"running"`, "cancel"},
		"unknown verb":         {"*) exit 2", `*) echo '{"output":{"handle":"h"}}'`, "unknown verb"},
		"unknown verb, junk":   {"*) exit 2", `*) echo '{"output":{"state":"running"}}'`, "unknown verb"},
		"unknown verb, retry":  {"*) exit 2", `*) exit 10`, "unknown verb"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "p.sh"), []byte(strings.Replace(good, c.old, c.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := Parse(dir, "/bin/sh ./p.sh own-argument", nil)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = Check(t.Context(), p, "deeper_checks", &out)
			if (err == nil) != (c.want == "") {
				t.Errorf("%v\n%s", err, out.String())
			}
			for _, l := range strings.Split(out.String(), "\n") {
				if c.want != "" && strings.Contains(l, c.want) && strings.HasPrefix(l, "ok") {
					t.Errorf("the fault is reported as good: %s", l)
				}
			}
		})
	}
}

// The example of the guide is the first thing that people copy.
func TestTheExampleOfTheGuide(t *testing.T) {
	_, code, _ := strings.Cut(guide, "```sh\n")
	code, _, ok := strings.Cut(code, "```\n")
	dir := t.TempDir()
	if !ok || os.WriteFile(filepath.Join(dir, "check"), []byte(code), 0o700) != nil {
		t.Fatal("the guide has no example")
	}
	p, err := Parse(dir, "./check", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), p, "deeper_checks", io.Discard); err != nil {
		t.Error(err)
	}
	for added, want := range map[string]string{`x = "a" # FIXME`: "failed", `x = "a"`: "passed"} {
		var out json.RawMessage
		in := map[string]any{"source_archive": "/none", "patch": "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-y # FIXME\n+" + added + "\n", "packs": []string{}, "checks_ref": sampleCommit}
		if _, err := p.Job(t.Context(), "deeper_checks", 0, in, &out); err != nil || !strings.Contains(string(out), `"result":"`+want+`"`) {
			t.Errorf("%s: want %s, got %s %v", added, want, out, err)
		}
	}
}

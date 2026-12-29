package trace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	one   = "11111111-2222-4333-8444-555555555555"
	other = "99999999-2222-4333-8444-555555555555"
)

// token looks like one of a forge. It is made of two parts, so that no search finds it in this file.
const token = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"

func said(id, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "sessionId": id, "permissionMode": "bypassPermissions", "message": map[string]any{"role": "user", "content": text}})
	return string(b) + "\n"
}

type notes []string // action, and the reason if there is one

func watched(t *testing.T, data string, days int, secrets ...string) (context.Context, *notes, func()) {
	t.Helper()
	var got notes
	ctx, done := Watch(t.Context(), data, "SHOP-1", days, secrets, func(action, job string, detail any) error {
		if job != "SHOP-1" {
			t.Error("a record of the job", job)
		}
		why, _ := detail.(map[string]any)["reason"].(string)
		got = append(got, strings.TrimSpace(action+" "+why))
		return nil
	})
	t.Cleanup(done)
	return ctx, &got, done
}

func TestKeep(t *testing.T) {
	known := "only-we-" + "know-this-1"
	escaped := strings.Replace(said(one, "the word is "+known), "only-we", `\u006fnly-we`, 1)
	for name, c := range map[string]struct {
		text, want string
		days       int
	}{
		"good (control)":       {said(one, "Fix it") + "\n" + said(one, "Done"), "transcript.kept", 14},
		"switched off":         {said(one, "Fix it"), "", 0},
		"a secret by its look": {said(one, "use "+token), "transcript.dropped it contains a ", 14},
		"a known secret":       {said(one, "use "+known), "transcript.dropped it contains a ", 14},
		"an escaped secret":    {escaped, "transcript.dropped it contains a ", 14},
		"too large":            {strings.Repeat(said(one, strings.Repeat("x", 1<<20)), 17), "transcript.dropped it is larger than 16 MB", 14},
		"no JSON":              {"#!/bin/sh\n", "transcript.dropped it is no transcript", 14},
		"cut off":              {said(one, "Fix it") + `{"type":"us`, "transcript.dropped it is no transcript", 14},
		"empty":                {"", "transcript.dropped it is no transcript", 14},
		"a path for an id":     {said("../../../x", "Fix it"), "transcript.dropped it is no transcript", 14},
		"two sessions":         {said(one, "a") + said(other, "b"), "transcript.dropped it holds more than one session", 14},
	} {
		data := t.TempDir()
		ctx, got, _ := watched(t, data, c.days, known)
		w := Begin(ctx, "writer")
		if w.Wants() != (c.days > 0) {
			t.Error(name, "wants", w.Wants())
		}
		w.Keep(strings.NewReader(c.text))
		if len(*got) != min(len(c.want), 1) || c.want != "" && !strings.HasPrefix((*got)[0], c.want) || strings.Contains(strings.Join(*got, ""), known) {
			t.Errorf("%s: %q", name, *got)
		}
		info, err := os.Stat(filepath.Join(data, "transcripts", "SHOP-1", "writer.jsonl"))
		if kept := err == nil; kept != (c.want == "transcript.kept") {
			t.Errorf("%s: kept %v", name, kept)
		} else if kept && info.Mode() != 0o600 {
			t.Errorf("%s: %v", name, info.Mode())
		}
		if have := Transcripts(data, "SHOP-1"); (len(have) == 1) != (err == nil) {
			t.Error(name, have)
		}
	}
}

func TestStrangeNames(t *testing.T) {
	data := t.TempDir()
	for _, role := range []string{"", "../up", "a/b", ".hidden", strings.Repeat("x", 65)} {
		ctx, got, _ := watched(t, data, 14)
		w := Begin(ctx, role)
		w.Step("reads a")
		w.Keep(strings.NewReader(said(one, "a")))
		w.End()
		if len(*got) != 0 {
			t.Error(role, *got)
		}
	}
	for _, name := range []string{"../SHOP-1", "a/b", ""} {
		if _, ok := Now(data, name); ok || len(Transcripts(data, name)) != 0 {
			t.Error(name)
		}
		if _, _, err := load(data, name, "writer"); err == nil {
			t.Error("opened", name)
		}
	}
	if list, _ := os.ReadDir(data); len(list) != 0 {
		t.Error(list)
	}
	// Nobody watches: each call does nothing.
	w := Begin(t.Context(), "writer")
	w.Hide("x")
	w.Write([]byte("x\n"))
	w.Step("x")
	w.Keep(strings.NewReader("x"))
	w.Drop("x")
	w.End()
}

func TestSweep(t *testing.T) {
	data := t.TempDir()
	put := func(name string, age time.Duration) string {
		p := filepath.Join(data, "transcripts", name, "writer.jsonl")
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(said(one, "a")), 0o600)
		at := time.Now().Add(-age)
		os.Chtimes(p, at, at)
		return p
	}
	old, young := put("OLD-1", 15*24*time.Hour), put("NEW-1", 13*24*time.Hour)
	there := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if err := Sweep(data, 14); err != nil || there(old) || !there(young) {
		t.Error(err, there(old), there(young))
	}
	if there(filepath.Dir(old)) {
		t.Error("an empty folder stays")
	}
	if err := Sweep(data, 0); err != nil || there(young) {
		t.Error("switched off, but it is still there:", err)
	}
	if err := Sweep(t.TempDir(), 14); err != nil {
		t.Error("nothing to do:", err)
	}
	// A link must not lead out of the folder.
	outside := filepath.Join(t.TempDir(), "writer.jsonl")
	os.WriteFile(outside, []byte("mine"), 0o600)
	os.MkdirAll(filepath.Join(data, "transcripts"), 0o700)
	os.Symlink(filepath.Dir(outside), filepath.Join(data, "transcripts", "LINK-1"))
	Sweep(data, 0)
	if !there(outside) {
		t.Error("removed a file outside the folder")
	}
}

// doing is one line of stream-json.
func doing(tool string, in map[string]any) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "name": tool, "input": in}}}})
	return string(b) + "\n"
}

func saying(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b) + "\n"
}

func TestSteps(t *testing.T) {
	known := "only-we-" + "know-this-1"
	hidden := "only-we-\u200bknow-this-1"
	for in, want := range map[string]string{
		doing("Read", map[string]any{"file_path": "/work/src/shop/cart.go"}):                      "reads shop/cart.go",
		doing("Read", map[string]any{"file_path": "/etc/passwd"}):                                 "reads passwd",
		doing("Read", map[string]any{"file_path": 3}):                                             "reads a file",
		doing("Edit", map[string]any{"file_path": "/work/src/a.go", "new_string": "secret text"}): "changes a.go",
		doing("Write", map[string]any{"file_path": "/work/src/a.go"}):                             "changes a.go",
		doing("Bash", map[string]any{"command": "cd shop && KEY=abc /usr/bin/go test ./..."}):     "runs go",
		doing("Bash", map[string]any{"command": "$(evil) x"}):                                     "runs a command",
		doing("Grep", map[string]any{"pattern": "x"}):                                             "searches the files",
		doing("Task", nil):                                "starts a helper",
		doing("mcp__x__y", nil):                           "uses the tool mcp__x__y",
		saying("All\n tests \x1b[31mpass"):                "says: All tests [31mpass",
		saying("<script>alert(1)</script>"):               "says: <script>alert(1)</script>", // the page escapes it
		saying("a\u202eb"):                                "says: ab",
		saying(strings.Repeat("é", 500)):                  "says: " + strings.Repeat("é", 154) + "...",
		saying("the word is " + known):                    "[withheld: it contains a ",
		saying("the word is " + hidden):                   "[withheld: it contains a ",
		saying("take " + token):                           "[withheld: it contains a ",
		doing("Read", map[string]any{"file_path": known}): "[withheld: it contains a ",
		`{"type":"result","result":"x"}` + "\n":           "",
		"plain words\n":                                   "",
		strings.Repeat("x", 3<<20) + "\n":                 "",
		saying("   "):                                     "",
	} {
		ctx, _, _ := watched(t, t.TempDir(), 14, known)
		w := Begin(ctx, "writer")
		for i := 0; i < len(in); i += 7000 { // it comes in pieces
			w.Write([]byte(in[i:min(len(in), i+7000)]))
		}
		w.Write([]byte(doing("Glob", nil))) // what follows a strange line is still read
		got := w.job.live.Steps
		if want == "" && len(got) == 1 {
			continue
		}
		if want == "" || len(got) != 2 || got[0].Text != want && !(strings.HasSuffix(want, " a ") && strings.HasPrefix(got[0].Text, want)) {
			t.Errorf("%.80q: %q", in, got)
		}
	}
}

func TestNow(t *testing.T) {
	data := t.TempDir()
	ctx, _, done := watched(t, data, 0)
	if _, ok := Now(data, "SHOP-1"); ok {
		t.Error("control: nobody works yet")
	}
	w := Begin(ctx, "writer")
	before := Stamp(data, "SHOP-1")
	if l, ok := Now(data, "SHOP-1"); !ok || l.Role != "writer" || l.Since.IsZero() || len(l.Steps) != 0 {
		t.Errorf("%+v", l)
	}
	for range 20 {
		w.Step("reads a")
	}
	w.job.mu.Lock()
	w.job.show()
	w.job.mu.Unlock()
	if l, _ := Now(data, "SHOP-1"); len(l.Steps) != maxSteps {
		t.Errorf("%d steps", len(l.Steps))
	}
	if Stamp(data, "SHOP-1") == before {
		t.Error("the page does not see the new step")
	}
	if info, _ := os.Stat(liveFile(data, "SHOP-1")); info.Mode() != 0o600 {
		t.Error(info.Mode())
	}
	next := Begin(ctx, "reviewer")
	w.Step("comes too late")
	if l := w.job.live; l.Role != "reviewer" || len(l.Steps) != 0 {
		t.Errorf("%+v", l)
	}
	next.End()
	if _, ok := Now(data, "SHOP-1"); ok {
		t.Error("nobody works any more")
	}
	Begin(ctx, "writer").Step("reads a")
	done()
	w.job.mu.Lock()
	w.job.show() // the timer of the last step
	w.job.mu.Unlock()
	if _, err := os.Stat(liveFile(data, "SHOP-1")); !os.IsNotExist(err) {
		t.Error("the job is over:", err)
	}
	// A file that somebody else put there is only read when it looks right.
	os.WriteFile(liveFile(data, "SHOP-1"), []byte("{"), 0o600)
	if _, ok := Now(data, "SHOP-1"); ok {
		t.Error("half a file")
	}
}

func TestSession(t *testing.T) {
	data, home := t.TempDir(), t.TempDir()
	ctx, _, _ := watched(t, data, 14)
	text := said(one, "Fix it") + `{"type":"file-history-snapshot","sessionId":"` + one + `"}` + "\n" + `{"type":"queue-operation","sessionId":"` + one + `"}` + "\n"
	Begin(ctx, "writer").Keep(strings.NewReader(text))
	id, dir, err := session(data, home, "SHOP-1", "writer")
	if err != nil || id != one {
		t.Fatal(id, err)
	}
	if list, _ := os.ReadDir(dir); len(list) != 0 {
		t.Error("the working folder is not empty:", list)
	}
	file := filepath.Join(home, "projects", dashes(dir), one+".jsonl")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "Fix it") || strings.Contains(s, "bypassPermissions") || strings.Contains(s, "snapshot") || strings.Contains(s, "queue") {
		t.Error(s)
	}
	if info, _ := os.Stat(file); info.Mode() != 0o600 {
		t.Error(info.Mode())
	}
	// The person went on with it. Opening it again changes nothing.
	mine := string(b) + said(one, "my own words")
	os.WriteFile(file, []byte(mine), 0o600)
	if again, _, err := session(data, home, "SHOP-1", "writer"); err != nil || again != one {
		t.Fatal(again, err)
	}
	if b, _ := os.ReadFile(file); string(b) != mine {
		t.Error("the session of the person changed")
	}
	// So does a link to a file of the person.
	os.Remove(file)
	precious := filepath.Join(t.TempDir(), "precious")
	os.WriteFile(precious, []byte("mine"), 0o600)
	os.Symlink(precious, file)
	session(data, home, "SHOP-1", "writer")
	if b, _ := os.ReadFile(precious); string(b) != "mine" {
		t.Error("wrote through a link")
	}
	if _, _, err := session(data, home, "SHOP-1", "reviewer"); err == nil || !strings.Contains(err.Error(), "it has: writer") {
		t.Error(err)
	}
	// A transcript that somebody changed or replaced after it was kept.
	kept := filepath.Join(data, "transcripts", "SHOP-1", "writer.jsonl")
	os.WriteFile(kept, []byte("{}"), 0o600)
	if _, _, err := session(data, t.TempDir(), "SHOP-1", "writer"); err == nil {
		t.Error("opened something else")
	}
	os.Remove(kept)
	os.Symlink(precious, kept)
	if _, _, err := session(data, t.TempDir(), "SHOP-1", "writer"); err == nil || strings.Contains(err.Error(), "mine") {
		t.Error("followed a link:", err)
	}
}

func TestALongPathIsRefused(t *testing.T) {
	data := filepath.Join(t.TempDir(), strings.Repeat("x", 200))
	ctx, _, _ := watched(t, data, 14)
	Begin(ctx, "writer").Keep(strings.NewReader(said(one, "a")))
	home := t.TempDir()
	if _, _, err := session(data, home, "SHOP-1", "writer"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Error(err)
	}
	if list, _ := os.ReadDir(home); len(list) != 0 {
		t.Error(list)
	}
}

func TestDashes(t *testing.T) {
	if got := dashes("/Users/a b/c_d.é/😀"); got != "-Users-a-b-c-d-----" {
		t.Error(got)
	}
}

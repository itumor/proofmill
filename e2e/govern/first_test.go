package govern

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// Two people start the panel in one empty folder. Both fill in the first page and save at the same
// moment: one file comes out, whole, from one of them, and the program can work with it.
func TestFirstStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "factory.yaml")
	none := &server{}
	if out, err := none.run(t, dir, "panel", "--listen", fmt.Sprintf("127.0.0.1:%d", freePort(t))); err == nil || !strings.Contains(out, "no such file") {
		t.Fatal("control: a panel for a team starts without a file: ", out)
	}
	link := regexp.MustCompile(`http://\S+/enter\?word=\w+`)
	type person struct {
		*http.Client
		home, name string
		out        string
	}
	begin := func(name string) *person {
		p := &person{home: fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), name: name, out: filepath.Join(t.TempDir(), "out")}
		out := must(os.Create(p.out))
		defer out.Close()
		cmd := none.command(t, dir, "--data", "data-"+name, "panel", "--local", "--listen", strings.TrimPrefix(p.home, "http://"))
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		said := func() string { b, _ := os.ReadFile(p.out); return string(b) }
		wait(t, "the panel prints its link", func() bool { return link.MatchString(said()) })
		if !strings.Contains(said(), "there is no "+must(filepath.EvalSymlinks(dir))+"/factory.yaml yet") && !strings.Contains(said(), "there is no "+file+" yet") {
			t.Error("it does not say which file it will write:", said())
		}
		jar, _ := cookiejar.New(nil)
		p.Client = &http.Client{Jar: jar}
		resp := must(p.Get(link.FindString(said())))
		page := must(io.ReadAll(resp.Body))
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(page), "There is no factory.yaml yet") {
			t.Fatal(resp.Status, string(page))
		}
		return p
	}
	send := func(p *person, step string) (int, string) {
		form := url.Values{"kind": {"github"}, "token": {"PROOFMILL_E2E_FORGE"}, "name": {"Project of " + p.name}, "repo": {"shop/web"}, "labels": {"factory"}, "pack": {"go"},
			"runs": {"opencode openai-compatible"}, "model": {"small"}, "model_url": {"http://127.0.0.1:1/v1"}, "step": {step}}
		req := must(http.NewRequest("POST", p.home+"/setup/first", strings.NewReader(form.Encode())))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", p.home)
		resp, err := p.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	both := []*person{begin("ada"), begin("eve")}
	for _, p := range both {
		if code, page := send(p, "check"); code != 200 || !strings.Contains(page, "autonomy: propose") {
			t.Fatal(code, page)
		}
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("the review wrote the file:", err)
	}
	var codes [2]int
	var pages [2]string
	var all sync.WaitGroup
	for i, p := range both {
		all.Go(func() { codes[i], pages[i] = send(p, "save") })
	}
	all.Wait()
	won := 0
	if codes[1] == 200 {
		won = 1
	}
	if codes[won] != 200 || codes[1-won] != 409 {
		t.Fatal(codes, pages)
	}
	text := string(must(os.ReadFile(file)))
	if !strings.Contains(text, "Project of "+both[won].name) || strings.Contains(text, "Project of "+both[1-won].name) {
		t.Error("the file is not from the one that was told so:", text)
	}
	if left := must(filepath.Glob(filepath.Join(dir, ".factory-*"))); len(left) > 0 {
		t.Error("left behind:", left)
	}
	if out, err := none.run(t, dir, "--data", "data-"+both[won].name, "--offline", "doctor"); err != nil || !strings.Contains(out, "no problems found") {
		t.Error("the program cannot work with the file:", err, out)
	}
	send(both[1-won], "save")
	if string(must(os.ReadFile(file))) != text {
		t.Error("the file was written over")
	}
}

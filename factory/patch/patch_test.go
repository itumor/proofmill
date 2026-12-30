package patch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/internal/waittest"
)

// repo makes a clean clone and a second folder with the worker's version of the same files.
func repo(t *testing.T) (clone, tree string) {
	t.Helper()
	tmp := t.TempDir()
	clone, tree = filepath.Join(tmp, "clone"), filepath.Join(tmp, "result")
	for _, d := range []string{clone, tree} {
		os.Mkdir(d, 0o700)
		os.WriteFile(filepath.Join(d, "a.txt"), []byte("one\n"), 0o600)
	}
	id := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost"}
	for _, a := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-qm", "x"}} {
		if _, err := Git(context.Background(), clone, id, nil, a...); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// Without a name git looks for the one of this machine in the DNS, for each step that writes a reflog.
func TestGitHasAName(t *testing.T) {
	for _, who := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if out, err := Git(t.Context(), t.TempDir(), nil, nil, "var", who); err != nil || !strings.HasPrefix(string(out), "proofmill <proofmill@localhost> ") {
			t.Errorf("%s: %s %v", who, out, err)
		}
	}
}

func TestApply(t *testing.T) {
	const own = "router-credential-0001"
	write := func(name, text string) func(string) {
		return func(d string) {
			os.MkdirAll(filepath.Dir(filepath.Join(d, name)), 0o700)
			os.WriteFile(filepath.Join(d, name), []byte(text), 0o600)
		}
	}
	for name, c := range map[string]struct {
		change func(string)
		want   string
	}{
		"good (control)":   {write("a.txt", "two\n"), ""},
		"new file":         {write("src/n.txt", "+++ b/x\n"), ""},
		"nothing":          {func(string) {}, "changed nothing"},
		"outside":          {write("b.txt", "x"), "outside the plan"},
		"delete outside":   {func(d string) { os.Rename(filepath.Join(d, "a.txt"), filepath.Join(d, "b.txt")) }, "outside the plan"},
		"fake AWS key":     {write("a.txt", "id "+"AKIA"+"FAKEFAKEFAKEFAKE\n"), "AWS key"},
		"after plus":       {write("a.txt", "++ gh"+"p_"+strings.Repeat("Fake", 9)+"\n"), "GitHub token"},
		"names a variable": {write("a.txt", "Token: \"env:"+"SHOP_API_TOKEN\",\n"), ""},
		"written out":      {write("a.txt", "Token: \"env:"+"Zq7Lm2Xv"+"9Tc4Rb8Nw3Kd\",\n"), "the patch adds a password or token"},
		"in binary":        {write("a.txt", "\x00\x01 gl"+"pat-"+strings.Repeat("fake", 5)), "GitLab token"},
		"router's secret":  {write("a.txt", own), "credential of the router"},
		"symlink":          {func(d string) { os.Remove(d + "/a.txt"); os.Symlink("/etc/passwd", d+"/a.txt") }, "symbolic link"},
		"too big":          {write("a.txt", strings.Repeat("0123456789\n", 200_000)), "limit"},
	} {
		t.Run(name, func(t *testing.T) {
			clone, tree := repo(t)
			c.change(tree)
			p, err := Diff(context.Background(), clone, tree)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Apply(context.Background(), clone, p, []string{"a.txt", "src/"}, []string{own})
			if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v", err)
			}
			if err != nil && strings.Contains(err.Error(), own) {
				t.Fatal("the message repeats the secret")
			}
		})
	}
}

// A full disk stops git in the middle. That says nothing about the patch, so nobody may blame the writer for it.
func TestAFullDiskIsNoRefusal(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := "#!/bin/sh\ncase \" $* \" in *\" --check \"*) ;; *\" apply \"*) echo 'error: unable to write file a.go: No space left on device' >&2; exit 128 ;; esac\nexec " + git + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	good := "diff --git a/new.txt b/new.txt\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1 @@\n+new\n"
	for name, c := range map[string]struct {
		patch   string
		refused bool
	}{
		"a good patch":              {good, false},
		"control: one that is torn": {strings.Replace(good, "+1 @@", "+1,2 @@", 1), true},
	} {
		clone, _ := repo(t)
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			_, err := Apply(t.Context(), clone, []byte(c.patch), []string{"new.txt"}, nil)
			if err == nil || strings.HasPrefix(err.Error(), "refused: ") != c.refused {
				t.Error(err)
			}
		})
	}
}

func TestClass(t *testing.T) {
	for f, want := range map[string]string{".github/workflows/ci.yml": "ci_config", ".gitlab-ci.yml": "ci_config",
		"x/factory.yaml": "factory_policy", "docs/workflows.md": ""} {
		if got := Class([]string{"a.go", f}); got != want {
			t.Errorf("%s: %q", f, got)
		}
	}
}

func TestHide(t *testing.T) {
	for in, want := range map[string]string{
		"remote: tok-1 is wrong":        "remote: [secret] is wrong",
		"remote: tok-1-long is wrong":   "remote: [secret] is wrong", // the longer one first, or its end would stay
		"nothing to hide":               "nothing to hide",
		"key AKIA" + "ABCDEFGHIJKLMNOP": "[text withheld: it contains a " + FindSecret([]byte("AKIA"+"ABCDEFGHIJKLMNOP"), nil) + "]",
	} {
		if got := Hide(in, []string{"", "tok-1", "tok-1-long"}); got != want {
			t.Errorf("%q: %q and not %q", in, got, want)
		}
	}
}

// silent is a git server that takes the call and never answers. It tells called about each call.
func silent(t *testing.T, called func()) string {
	over := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		called()
		select {
		case <-over:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(over); s.Close() })
	return s.URL + "/a/app.git"
}

// A server that takes a call and never answers must end neither in a job that waits for ever, nor in one
// that nobody can stop: the helper of git that talks to the server has to end with git.
func TestASilentServer(t *testing.T) {
	for name, stopped := range map[string]bool{"somebody stops the job": true, "nobody does": false} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			env, called := []string{"GIT_HTTP_LOW_SPEED_TIME=1"}, func() {}
			if stopped {
				env, called = nil, stop
			}
			dir, url := t.TempDir(), silent(t, called)
			ended := make(chan error, 1)
			go func() {
				_, err := Git(ctx, dir, env, nil, "ls-remote", url)
				ended <- err
			}()
			if err, ok := waittest.ReceiveWithin(ended, waittest.HangGuard); !ok || err == nil {
				t.Errorf("ended: %v, %v", ok, err)
			}
		})
	}
}

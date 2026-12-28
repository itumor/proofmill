package afterwards

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/ports"
)

type fakeForge struct {
	remotes map[string]string
	opened  []ports.OpenIn
}

func (f *fakeForge) Base(context.Context, string) (string, error) { return "main", nil }
func (f *fakeForge) Remote(repo string) (string, []string, []string) {
	return f.remotes[repo], nil, nil
}
func (f *fakeForge) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}
func (f *fakeForge) Open(_ context.Context, in ports.OpenIn) (ports.Request, error) {
	f.opened = append(f.opened, in)
	return ports.Request{ID: "9", URL: "https://forge.example/" + in.Repo + "/9"}, nil
}
func (f *fakeForge) State(context.Context, string, string) (ports.RequestState, error) {
	return ports.RequestState{}, nil
}
func (f *fakeForge) Merge(context.Context, string, string, string) error { return nil }

// remoteWith makes a repo with one merged request and returns its address.
func remoteWith(t *testing.T, id, title string) string {
	t.Helper()
	dir := t.TempDir()
	bare, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	run := func(in string, args ...string) {
		t.Helper()
		if _, err := git(t.Context(), in, []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost"}, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(file, message string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, file), []byte(message+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(work, "add", ".")
		run(work, "commit", "-qm", message)
	}
	run(dir, "init", "-q", "--bare", "-b", "main", bare)
	run(dir, "clone", "-q", bare, work)
	run(work, "checkout", "-qB", "main")
	commit("base.txt", "first")
	run(work, "checkout", "-qb", "change")
	commit("change.txt", title)
	run(work, "push", "-q", "origin", "main", "HEAD:refs/pull/"+id+"/head")
	run(work, "checkout", "-q", "main")
	run(work, "merge", "-q", "--no-ff", "-m", "merge", "change")
	run(work, "push", "-q", "origin", "main")
	return bare
}

func TestNothingIsPushedWhenOneRevertIsRefused(t *testing.T) {
	for title, want := range map[string]int{"harmless": 2, "use " + "AK" + "IAFAKEFAKEFAKE1234": 0} {
		// b/two is merged last, so its revert comes first.
		f := &fakeForge{remotes: map[string]string{"a/one": remoteWith(t, "1", title), "b/two": remoteWith(t, "2", "harmless")}}
		_, err := revert(t.Context(), f, "", job{key: "T-1", requests: []request{{repo: "a/one", id: "1", url: "u1"}, {repo: "b/two", id: "2", url: "u2"}}}, "it broke")
		if (err != nil) != (want == 0) || len(f.opened) != want {
			t.Errorf("%d requests, want %d: %v", len(f.opened), want, err)
		}
		heads, err := git(t.Context(), f.remotes["b/two"], nil, nil, "for-each-ref", "refs/heads")
		if err != nil || strings.Contains(string(heads), "proofmill/revert") != (want > 0) {
			t.Errorf("branches: %v %s", err, heads)
		}
	}
}

func TestInfrastructureFiles(t *testing.T) {
	for file, want := range map[string]bool{"a/main.tf": true, "x.tfvars": true, "x.tfvars.json": true, "x.tf.json": true, "x.tofu": true, "x.tofu.json": true,
		"terragrunt.hcl": true, "package.json": false, "tf": false, "main.go": false} {
		if infrastructure([]string{"README.md", file}) != want {
			t.Errorf("%s: want %v", file, want)
		}
	}
}

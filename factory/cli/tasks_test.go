package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tasksCheck runs the command with the args in a folder with these drafts and gives its exit code and output.
// Tracker and forge of the config do not answer, and there is no engine, so a call of one would fail.
func tasksCheck(t *testing.T, drafts string, args ...string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	for name, content := range map[string]string{"other.yaml": strings.Replace(text, "[a/two]", "[a/two, a/three]", 1), "tasks.yaml": drafts} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	code := Main(t.Context(), args, nil)
	if list, err := os.ReadDir("."); err != nil || len(list) != 2 {
		t.Errorf("the command wrote a file: %v %v", list, err)
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(b)
}

const threeTasks = `objective: Customers see their orders
tasks:
  - { key: api, title: List, repo: a/two }
  - { key: help, title: Explain, repo: a/three, after: [api, web] }
  - { key: web, title: Show, repo: a/three, after: [api] }
`

func TestTasksCheckPrintsOneLinePerTask(t *testing.T) {
	want := "1  api  a/two  waits for: -\n2  web  a/three  waits for: api\n3  help  a/three  waits for: api, web\n"
	for _, args := range [][]string{
		{"--config", "other.yaml", "tasks", "check", "tasks.yaml"},
		{"tasks", "check", "--config", "other.yaml", "tasks.yaml"},
		{"tasks", "check", "tasks.yaml", "--config", "other.yaml"},
	} {
		if code, out := tasksCheck(t, threeTasks, args...); code != 0 || out != want {
			t.Errorf("%q: exit code %d\n%s", args, code, out)
		}
	}
}

func TestTasksCheckRefuses(t *testing.T) {
	good := []string{"--config", "other.yaml", "tasks", "check", "tasks.yaml"}
	for name, c := range map[string]struct {
		drafts string
		args   []string
	}{
		"a cycle":            {strings.Replace(threeTasks, "repo: a/two", "repo: a/two, after: [web]", 1), good},
		"a repo outside":     {strings.Replace(threeTasks, "a/two", "a/four", 1), good},
		"no file":            {threeTasks, good[:4]},
		"a missing file":     {threeTasks, append(good[:4:4], "none.yaml")},
		"two files":          {threeTasks, append(good[:5:5], "tasks.yaml")},
		"no config":          {threeTasks, good[2:]},
		"an unknown command": {threeTasks, []string{"--config", "other.yaml", "tasks", "create", "tasks.yaml"}},
		"no subcommand":      {threeTasks, []string{"--config", "other.yaml", "tasks"}},
	} {
		t.Run(name, func(t *testing.T) {
			if code, out := tasksCheck(t, c.drafts, c.args...); code != 1 || out != "" {
				t.Errorf("exit code %d\n%s", code, out)
			}
		})
	}
}

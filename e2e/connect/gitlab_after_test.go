package connect

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

// The factory drafts a revert on a real GitLab for every way that a request can land there. The
// request has two commits, so whoever reverts only the last one is caught.
func TestGitLabReverts(t *testing.T) {
	if os.Getenv("PROOFMILL_E2E_GITLAB") != "1" {
		t.Skip("GitLab CE needs about 4 GB of memory: set PROOFMILL_E2E_GITLAB=1 to run this test")
	}
	s, ca := startGitLab(t)
	var group struct {
		ID   int
		Path string `json:"full_path"`
	}
	s.must(t, "POST", "/groups", m{"name": "after", "path": "after-" + random()}, &group)
	botID, bot := s.person(t, "factory")
	annID, ann := s.person(t, "ann")
	readerID, reader := s.person(t, "reader")
	for id, level := range map[int]int{botID: 30, annID: 40, readerID: 20} {
		s.must(t, "POST", fmt.Sprintf("/groups/%d/members", group.ID), m{"user_id": id, "access_level": level}, nil)
	}
	for _, c := range []struct {
		name, method string
		squash       bool
		undo         bool // a person asks; otherwise the broken pipeline of main does
	}{
		{"merge", "merge", false, true}, {"squash-merge", "merge", true, false},
		{"rebase", "rebase_merge", false, false}, {"rebase-squash", "rebase_merge", true, true},
		{"fast-forward", "ff", false, false}, {"fast-forward-squash", "ff", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path, id := group.Path+"/"+c.name, "/projects/"+url.PathEscape(group.Path+"/"+c.name)
			s.must(t, "POST", "/projects", m{"name": c.name, "namespace_id": group.ID, "default_branch": "main", "initialize_with_readme": true,
				"merge_method": c.method, "squash_option": "default_off"}, nil)
			commit := func(branch, action string, files map[string]string) {
				t.Helper()
				var actions []any
				for f, text := range files {
					actions = append(actions, m{"action": action, "file_path": f, "content": text})
				}
				ann.must(t, "POST", id+"/repository/commits", m{"branch": branch, "commit_message": "by a person", "actions": actions}, nil)
			}
			eventually(t, "the right to push", func() bool {
				return ann.call(t, "GET", id+"/protected_branches/main", nil, nil) == 200
			})
			commit("main", "create", code)
			mrs := func() (out []mr) {
				t.Helper()
				s.must(t, "GET", id+"/merge_requests?state=all&order_by=created_at&sort=asc", nil, &out)
				return
			}
			file := func(name string) string {
				t.Helper()
				var f struct{ Content []byte } // GitLab sends base64, and so does JSON for bytes
				if s.call(t, "GET", id+"/repository/files/"+url.PathEscape(name)+"?ref=main", nil, &f) != 200 {
					return ""
				}
				return string(f.Content)
			}
			land := func(r mr, squash bool) (sha string) {
				t.Helper()
				at := fmt.Sprintf("%s/merge_requests/%d", id, r.IID)
				eventually(t, "the merge", func() bool {
					var now struct {
						State, SHA string
						Status     string `json:"detailed_merge_status"`
						Merge      string `json:"merge_commit_sha"`
						Squash     string `json:"squash_commit_sha"`
					}
					s.must(t, "GET", at, nil, &now)
					switch {
					case now.State == "merged":
						for _, x := range []string{now.Merge, now.Squash, now.SHA} {
							if x != "" {
								sha = x
								return true
							}
						}
					case now.Status == "need_rebase":
						ann.call(t, "PUT", at+"/rebase", m{}, nil)
					case now.Status == "mergeable":
						ann.call(t, "PUT", at+"/merge", m{"squash": squash, "sha": now.SHA}, nil)
					}
					return false
				})
				return
			}

			out := m{"type": "gitlab", "url": s.url, "ca_file": ca}
			f := fileFactory(t, out, bot.token, ticketFile(nil), []string{path}, fix)
			f.config["features"].(m)["after_merge"] = m{"on": true, "settle_minutes": 0, "targets": m{path: []any{m{"kind": "pipeline", "ref": "main"}}}}
			run := func(args ...string) string {
				t.Helper()
				o, err := f.run(t, args...)
				if err != nil {
					t.Fatal(args, err, o)
				}
				return o
			}
			run("run")
			made := mrs()
			if len(made) != 1 {
				t.Fatalf("%+v", made)
			}
			var full struct {
				Branch string `json:"source_branch"`
			}
			s.must(t, "GET", fmt.Sprintf("%s/merge_requests/%d", id, made[0].IID), nil, &full)
			commit(full.Branch, "create", map[string]string{"note.txt": "a person added this\n"})
			eventually(t, "the second commit in the request", func() bool { // the list can show the first one for minutes
				var now mr
				s.must(t, "GET", fmt.Sprintf("%s/merge_requests/%d", id, made[0].IID), nil, &now)
				return now.SHA != made[0].SHA
			})
			commit("main", "create", map[string]string{"other.txt": "somebody else\n"}) // main moves on

			sha := land(mrs()[0], c.squash)
			if file("times.sh") == code["times.sh"] || file("note.txt") == "" {
				t.Fatal("the merge did not arrive on main")
			}

			// Without the right to push nothing reaches GitLab.
			f.env = []string{"PROOFMILL_OUT=" + reader.token}
			if o, err := f.run(t, "undo", "T-1"); err == nil || len(mrs()) != 1 {
				t.Error("a Reporter could undo:", o)
			}
			f.env = []string{"PROOFMILL_OUT=" + bot.token}

			if c.undo {
				run("undo", "T-1")
			} else {
				if c.method == "ff" && !c.squash { // the request had a good pipeline for the same commit
					s.must(t, "POST", id+"/statuses/"+sha, m{"state": "success", "name": "ci", "ref": full.Branch}, nil)
				}
				if o := run("after-merge"); len(mrs()) != 1 || strings.Contains(o, `"state":"healthy"`) {
					t.Fatal("control: main has no result yet:", o)
				}
				s.must(t, "POST", id+"/statuses/"+sha, m{"state": "failed", "name": "ci", "ref": "main"}, nil)
				eventually(t, "the draft", func() bool { run("after-merge"); return len(mrs()) == 2 })
			}
			list := mrs()
			if len(list) != 2 {
				t.Fatalf("%+v", list)
			}
			at := fmt.Sprintf("%s/merge_requests/%d", id, list[1].IID)
			var draft struct {
				Draft bool
				Title string
			}
			s.must(t, "GET", at, nil, &draft)
			if !draft.Draft {
				t.Error("the revert is no draft:", draft.Title)
			}
			run("undo", "T-1")
			run("after-merge")
			if n := len(mrs()); n != 2 {
				t.Error("a second time made more requests:", n)
			}

			s.must(t, "PUT", at, m{"title": strings.TrimPrefix(draft.Title, "Draft: ")}, nil)
			land(list[1], false)
			if file("times.sh") != code["times.sh"] || file("note.txt") != "" || file("other.txt") == "" {
				t.Errorf("after the revert: times.sh %q, note.txt %q, other.txt %q", file("times.sh"), file("note.txt"), file("other.txt"))
			}
		})
	}
}

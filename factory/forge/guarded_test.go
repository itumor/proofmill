package forge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type user = map[string]any

func login(name string) user { return user{"login": name, "username": name} }

func TestWhoAskedForChanges(t *testing.T) {
	review := func(who, state, commit string, more ...m) m {
		out := m{"user": login(who), "state": state, "commit_id": commit, "official": true}
		for _, x := range more {
			for k, v := range x {
				out[k] = v
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		typ     string
		reviews []m
		want    []string
	}{
		"github":                             {"github", []m{review("ann", "CHANGES_REQUESTED", shaA)}, []string{"ann"}},
		"github, on an older commit":         {"github", []m{review("ann", "CHANGES_REQUESTED", shaB)}, []string{"ann"}},
		"github, a comment takes none back":  {"github", []m{review("ann", "CHANGES_REQUESTED", shaA), review("ann", "COMMENTED", shaA)}, []string{"ann"}},
		"github, approved later":             {"github", []m{review("ann", "CHANGES_REQUESTED", shaA), review("ann", "APPROVED", shaA)}, nil},
		"github, dismissed":                  {"github", []m{review("ann", "DISMISSED", shaA)}, nil},
		"github, a dismissed approval":       {"github", []m{review("ann", "CHANGES_REQUESTED", shaA), review("ann", "DISMISSED", shaA)}, []string{"ann"}},
		"github, another approval is no end": {"github", []m{review("ann", "CHANGES_REQUESTED", shaA), review("bob", "APPROVED", shaA)}, []string{"ann"}},
		"gitea":                              {"gitea", []m{review("ann", "REQUEST_CHANGES", shaA, m{"official": false})}, []string{"ann"}},
		"gitea, stale":                       {"gitea", []m{review("ann", "REQUEST_CHANGES", shaB, m{"stale": true})}, []string{"ann"}},
		"gitea, dismissed":                   {"gitea", []m{review("ann", "REQUEST_CHANGES", shaA, m{"dismissed": true})}, nil},
		"gitea, a team":                      {"gitea", []m{review("", "REQUEST_CHANGES", shaA, m{"user": nil})}, []string{"somebody"}},
		"github, two accounts that are gone": {"github", []m{review("", "CHANGES_REQUESTED", shaA, m{"user": nil}), review("", "APPROVED", shaA, m{"user": nil})}, []string{"somebody"}},
		"github, two ghosts":                 {"github", []m{review("ghost", "CHANGES_REQUESTED", shaA), review("ghost", "APPROVED", shaA)}, []string{"somebody"}},
		"gitea, two ghosts":                  {"gitea", []m{review("Ghost", "REQUEST_CHANGES", shaA), review("Ghost", "APPROVED", shaA)}, []string{"somebody"}},
		"gitea, one of two is dismissed":     {"gitea", []m{review("", "REQUEST_CHANGES", shaA, m{"user": nil}), review("", "REQUEST_CHANGES", shaA, m{"user": nil, "dismissed": true})}, []string{"somebody"}},
		"gitea, approved later":              {"gitea", []m{review("ann", "REQUEST_CHANGES", shaA), review("ann", "APPROVED", shaA)}, nil},
		"gitea, a dismissed approval":        {"gitea", []m{review("ann", "REQUEST_CHANGES", shaA), review("ann", "APPROVED", shaA, m{"dismissed": true})}, []string{"ann"}},
		"gitlab, nobody":                     {"gitlab", []m{{"user": login("bob"), "state": "reviewed"}, {"user": login("ann"), "state": "unreviewed"}}, nil},
		"gitlab, an old version":             {"gitlab", []m{{"user": login("bob")}}, []string{"nobody knows whether bob"}},
		"gitlab":                             {"gitlab", []m{{"user": login("ann"), "state": "requested_changes"}, {"user": login("bob"), "state": "reviewed"}}, []string{"ann"}},
	} {
		pull := m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "clean", "head": m{"sha": shaA}, "base": m{"ref": "main"}}
		a := m{"GET /repos/o/a/pulls/1": pull, "GET /repos/o/a/pulls/1/reviews": c.reviews, "GET /repos/o/a/assignees": []m{}, "GET /repos/o/a/commits/" + shaA + "/check-runs": m{},
			"GET /repos/o/a/commits/" + shaA + "/status": m{}, "GET /projects/o%2Fa/merge_requests/1": gitlabMR(m{"target_branch": "main"}),
			"GET /projects/o%2Fa/merge_requests/1/reviewers": c.reviews, "GET /projects/o%2Fa/merge_requests/1/approvals": m{}}
		st, err := answers(t, c.typ, a).State(t.Context(), "o/a", "1")
		if err != nil || !slices.Equal(st.Against, c.want) || st.Base != "main" || st.Barred != "" {
			t.Errorf("%s: %+v %v", name, st, err)
		}
	}
}

// GitLab gives 20 reviewers for each page, and the one who asks for changes can be on the last.
func TestManyReviewers(t *testing.T) {
	mr := "GET /projects/o%2Fa/merge_requests/1"
	last := "requested_changes"
	page := func(page string) any {
		switch page {
		case "1":
			return []m{{"user": login("bob"), "state": "reviewed"}}
		case "2":
			return []m{{"user": login("ann"), "state": last}}
		}
		return []m{}
	}
	a := m{mr: gitlabMR(m{"target_branch": "main"}), mr + "/reviewers": page, mr + "/approvals": m{}}
	for state, want := range map[string][]string{"requested_changes": {"ann"}, "approved": nil} {
		last = state
		if st, err := answers(t, "gitlab", a).State(t.Context(), "o/a", "1"); err != nil || !slices.Equal(st.Against, want) {
			t.Errorf("%s: %q %v", state, st.Against, err)
		}
	}
	// An answer that is none leaves the merge to a person, and the other levels still see the request.
	delete(a, mr+"/reviewers")
	if st, err := answers(t, "gitlab", a).State(t.Context(), "o/a", "1"); err != nil || st.State != "open" || !slices.Equal(st.Against, []string{"nobody knows whether anybody"}) {
		t.Errorf("%q %v", st.Against, err)
	}
	a[mr+"/reviewers"] = func(m) (int, any) { return 403, m{"message": "no"} }
	if _, err := answers(t, "gitlab", a).State(t.Context(), "o/a", "1"); err == nil {
		t.Error("a refusal is read as an answer")
	}
}

// GitHub merges for the token of an admin although a rule is not fulfilled, so the call must not leave.
func TestARuleOfTheRepoIsNeverPassedBy(t *testing.T) {
	for state, want := range map[string]bool{"clean": true, "has_hooks": true, "blocked": false, "behind": false, "unstable": false, "dirty": false, "": false} {
		calls := 0
		f := answers(t, "github", m{"GET /repos/o/a": m{"allow_merge_commit": true, "permissions": m{"admin": true, "push": true}},
			"GET /repos/o/a/pulls/1":       m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": state, "head": m{"sha": shaA}},
			"PUT /repos/o/a/pulls/1/merge": func(m) (int, any) { calls++; return 200, m{"merged": true} }})
		if err := f.Merge(t.Context(), "o/a", "1", shaA); (err == nil) != want || (calls == 1) != want {
			t.Errorf("%q: %d calls, %v", state, calls, err)
		}
	}
}

func TestMayWrite(t *testing.T) {
	a := m{"GET /repos/o/a/collaborators/ann/permission": m{"permission": "write"}, "GET /repos/o/a/collaborators/boss/permission": m{"permission": "admin"},
		"GET /repos/o/a/collaborators/eve/permission": m{"permission": "read"},
		"GET /projects/o%2Fa/members/all": []m{{"username": "ann", "state": "active", "access_level": 30}, {"username": "boss", "state": "active", "access_level": 50},
			{"username": "eve", "state": "active", "access_level": 20}, {"username": "anna", "state": "active", "access_level": 40}, {"username": "gone", "state": "blocked", "access_level": 40}}}
	for _, typ := range []string{"github", "gitea", "gitlab"} {
		f := answers(t, typ, a)
		for who, want := range map[string]bool{"ann": true, "boss": true, "eve": false, "gone": false, "nobody": false, "": false, "ann/../boss": false, "ann@example.com": false} {
			if got, err := f.MayWrite(t.Context(), "o/a", who); got != want || err != nil {
				t.Errorf("%s: %q may write: %v %v", typ, who, got, err)
			}
		}
	}
	broken := answers(t, "github", m{"GET /repos/o/a/collaborators/ann/permission": func(m) (int, any) { return 403, m{"message": "no"} }})
	if ok, err := broken.MayWrite(t.Context(), "o/a", "ann"); ok || err == nil {
		t.Error("an answer that is no answer:", ok, err)
	}
}

func TestTheSecondAccountApproves(t *testing.T) {
	second := "second-" + "credential"
	for name, c := range map[string]struct {
		author, permission, head string
		approver, already        bool
		posts                    int
		ok                       bool
	}{
		"control":                {"factory", "write", shaA, true, false, 1, true},
		"it did so already":      {"factory", "write", shaA, true, true, 0, true},
		"none configured":        {"factory", "write", shaA, false, false, 0, true},
		"the author himself":     {"second", "write", shaA, true, false, 0, false},
		"no right to write":      {"factory", "read", shaA, true, false, 0, false},
		"a push in the meantime": {"factory", "write", shaB, true, false, 0, false},
	} {
		for _, typ := range []string{"github", "gitea"} {
			var bodies []m
			var used string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path[len("/api/v"):]
				_, p, _ = strings.Cut(p, "/")
				answer := func(v any) { w.Write(jsonOf(v)) }
				switch {
				case r.Method == "POST" && p == "repos/o/a/pulls/1/reviews":
					bodies, used = append(bodies, bodyOf(r)), r.Header.Get("Authorization")
					answer(m{})
				case p == "user" && strings.HasSuffix(r.Header.Get("Authorization"), " "+second):
					answer(login("second"))
				case p == "repos/o/a/pulls/1":
					answer(m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "blocked", "user": login(c.author), "head": m{"sha": c.head}})
				case p == "repos/o/a/pulls/1/reviews" && c.already && r.URL.Query().Get("page") == "1":
					answer([]m{{"user": login("second"), "state": "APPROVED", "commit_id": shaA, "official": true}})
				case p == "repos/o/a/pulls/1/reviews":
					answer([]m{})
				case p == "repos/o/a/assignees":
					answer([]m{login("second")})
				case p == "repos/o/a/collaborators/second/permission":
					answer(m{"permission": c.permission})
				default:
					http.NotFound(w, r)
				}
			}))
			f := connect(t, typ, s.URL, token)
			if c.approver {
				f.approver = second
			}
			_, err := f.Approve(t.Context(), "o/a", "1", shaA)
			if (err == nil) != c.ok || len(bodies) != c.posts {
				t.Errorf("%s, %s: %d reviews, %v", typ, name, len(bodies), err)
			}
			if len(bodies) == 1 && (bodies[0]["commit_id"] != shaA || !strings.HasSuffix(used, " "+second)) {
				t.Errorf("%s, %s: the review is for %v with another credential", typ, name, bodies[0])
			}
			if _, _, secrets := f.Remote("o/a"); c.approver && !slices.Contains(secrets, second) {
				t.Error("nobody looks for the second credential in a change")
			}
			s.Close()
		}
	}
}

func jsonOf(v any) []byte { b, _ := json.Marshal(v); return b }

func bodyOf(r *http.Request) (in m) { json.NewDecoder(r.Body).Decode(&in); return in }

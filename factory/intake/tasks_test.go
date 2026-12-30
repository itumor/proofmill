package intake

import (
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func routeTo(order []string, repos ...string) config.Route {
	r := config.Route{}
	r.To.Repos, r.To.Order = repos, order
	return r
}

// drafts gives an objective with the tasks, one in each line.
func drafts(tasks ...string) []byte {
	return []byte("objective: Customers see their orders\ntasks:\n  - " + strings.Join(tasks, "\n  - ") + "\n")
}

func keysOf(tasks []Task) (out []string) {
	for _, t := range tasks {
		out = append(out, t.Key)
	}
	return out
}

// refused wants an error with every word, and no tasks.
func refused(t *testing.T, text []byte, routes []config.Route, words ...string) {
	t.Helper()
	tasks, err := Tasks(text, routes)
	if err == nil || tasks != nil {
		t.Errorf("accepted: %v %v\n%s", tasks, err, text)
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the error does not name %q: %v", w, err)
		}
	}
}

var shop = []config.Route{routeTo(nil, "shop/api", "shop/web")}

func TestTasksInOrder(t *testing.T) {
	got, err := Tasks(drafts("{key: api, title: List, repo: shop/api}", "{key: web, title: Show, repo: shop/web, after: [api]}", "{key: help, title: Explain, repo: shop/web, after: [api, web]}"), shop)
	if err != nil || !slices.Equal(keysOf(got), []string{"api", "web", "help"}) {
		t.Fatal(got, err)
	}
	if got[2].Repo != "shop/web" || got[2].Title != "Explain" || !slices.Equal(got[2].After, []string{"api", "web"}) {
		t.Errorf("%+v", got[2])
	}
	// Only a task that has to wait moves.
	got, err = Tasks(drafts("{key: a, repo: shop/api, after: [c]}", "{key: b, repo: shop/api}", "{key: c, repo: shop/api}", "{key: d, repo: shop/api}"), shop)
	if err != nil || !slices.Equal(keysOf(got), []string{"b", "c", "a", "d"}) {
		t.Error(keysOf(got), err)
	}
}

func TestTasksCycleNamesTheKeys(t *testing.T) {
	refused(t, drafts("{key: left, repo: shop/api, after: [right]}", "{key: right, repo: shop/api, after: [left]}"), shop, "left", "right")
	refused(t, drafts("{key: self, repo: shop/api, after: [self]}"), shop, "self waits for self")
	// outside waits for the cycle and is not in it, and free is done before.
	text := drafts("{key: outside, repo: shop/api, after: [one]}", "{key: free, repo: shop/api}", "{key: one, repo: shop/api, after: [free, two]}",
		"{key: two, repo: shop/api, after: [three]}", "{key: three, repo: shop/api, after: [one]}")
	refused(t, text, shop, "one waits for two waits for three waits for one")
	if _, err := Tasks(text, shop); err != nil && (strings.Contains(err.Error(), "outside") || strings.Contains(err.Error(), "free")) {
		t.Error("the error names a task that is not in the cycle:", err)
	}
}

func TestTasksRepoOutsideTheRoute(t *testing.T) {
	other := drafts("{key: a, repo: shop/api}", "{key: b, repo: shop/other}")
	refused(t, other, shop, "task b", "shop/other")
	refused(t, other, nil, "shop/api")
	refused(t, drafts("{key: a}"), shop, "task a has no repo")

	two := []config.Route{routeTo(nil, "shop/api"), routeTo(nil, "shop/web", "shop/docs")}
	refused(t, other, two, "shop/other")
	refused(t, drafts("{key: a, repo: shop/api}", "{key: b, repo: shop/web}"), two, "shop/api", "shop/web")
	if _, err := Tasks(drafts("{key: a, repo: shop/web}", "{key: b, repo: shop/docs}"), two); err != nil {
		t.Error("the second route has both repos:", err)
	}
}

func TestTasksKeepTheOrderOfTheRoute(t *testing.T) {
	apiWaits := drafts("{key: web, repo: shop/web}", "{key: api, repo: shop/api, after: [web]}")
	refused(t, apiWaits, shop, "api", "web", "shop/api before shop/web")
	webFirst := routeTo([]string{"shop/web", "shop/api"}, "shop/api", "shop/web")
	if _, err := Tasks(apiWaits, []config.Route{webFirst}); err != nil {
		t.Error("order counts before repos:", err)
	}
	if _, err := Tasks(apiWaits, []config.Route{shop[0], webFirst}); err != nil {
		t.Error("the second route fits:", err)
	}
	refused(t, drafts("{key: api, repo: shop/api}", "{key: web, repo: shop/web, after: [api]}"), []config.Route{webFirst}, "shop/web before shop/api")
	refused(t, apiWaits, []config.Route{routeTo([]string{"shop/web"}, "shop/api", "shop/web")}, "shop/api")
}

func TestTasksRefuseWhatTheyCannotRead(t *testing.T) {
	good := "{key: a, repo: shop/api}"
	if _, err := Tasks(drafts(good), shop); err != nil {
		t.Fatal("control:", err)
	}
	for name, text := range map[string]string{
		"empty":             "",
		"no objective":      "tasks: [" + good + "]",
		"a blank objective": "objective: ' '\ntasks: [" + good + "]",
		"no tasks":          "objective: x",
		"an empty list":     "objective: x\ntasks: []",
		"an unknown field":  string(drafts("{key: a, repo: shop/api, afer: [b]}")),
		"two documents":     string(drafts(good)) + "---\nobjective: y\n",
		"no key":            string(drafts("{repo: shop/api}")),
		"a bad key":         string(drafts("{key: ../main, repo: shop/api}")),
		"a repeated key":    string(drafts(good, good)),
		"an unknown wait":   string(drafts("{key: a, repo: shop/api, after: [b]}")),
		"a repeated wait":   string(drafts(good, "{key: b, repo: shop/api, after: [a, a]}")),
	} {
		t.Run(name, func(t *testing.T) { refused(t, []byte(text), shop) })
	}
}

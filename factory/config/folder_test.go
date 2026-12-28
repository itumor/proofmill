package config

import "testing"

func TestFolderFollowsTheRoute(t *testing.T) {
	route := func(repo string) (r Route) {
		r.From.Connection, r.To.Connection, r.To.Repos = "tickets", "forge", []string{repo}
		return r
	}
	a, b := route("x/a"), route("x/b")
	one, two := &Config{Routes: []Route{a}}, &Config{Routes: []Route{b, a, a}}
	if one.Folder(0) != two.Folder(1) {
		t.Error("a new route before it changes the folder")
	}
	if two.Folder(0) == two.Folder(1) || two.Folder(1) == two.Folder(2) {
		t.Error("two routes share a folder")
	}
}

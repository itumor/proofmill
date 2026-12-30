package judge

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	loginPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Login</title></head>
<body><input id="name"><button onclick="document.getElementById('hello').textContent = 'Welcome ' + document.getElementById('name').value">Sign in</button>
<p id="hello"></p><p hidden>Secret</p></body></html>
`
	loginJourney = `{"name": "login", "files": ["login.html"], "start": "/login.html", "steps": [{"click": "text=Sign in"}, {"expect text": "Welcome"}]}`
	greetJourney = `{"name": "greet", "files": ["login.html"], "start": "/", "steps": [{"go to": "/login.html"}, {"fill": "#name", "with": "Ada"}, {"click": "button"}, {"expect text": "Welcome Ada"}]}`

	scriptPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Login</title></head>
<body><button>Sign in</button><p id="hello"></p><script src="login.js"></script></body></html>
`
	script        = "document.querySelector('button').onclick = () => { document.getElementById('hello').textContent = 'Welcome' }\n"
	scriptJourney = `{"name": "login", "files": ["login.html", "login.js"], "start": "/login.html", "steps": [{"click": "text=Sign in"}, {"expect text": "Welcome"}]}`
)

func TestBrowserJourney(t *testing.T) {
	needs(t, "node", "browser", "gitleaks")
	quiet := strings.Replace(loginPage, "'Welcome '", "'Hello '", 1)
	const at = ".proofmill/browser/"
	for name, c := range map[string]struct {
		base, change files
		refused      string // in the reason; empty: the request is opened
		result       string // of the check when the request is opened
		says         string // in its summary or log
		silent       bool   // no journey ran
	}{
		"all four steps pass": {
			base:   files{at + "greet.json": greetJourney, at + "login.json": loginJourney},
			change: files{"login.html": loginPage + "<!-- new -->\n"}, result: "passed", says: "journey greet was run"},
		"a missing text is a finding with its page": {
			base:   files{at + "login.json": loginJourney},
			change: files{"login.html": quiet}, refused: `journey login: step 2 expect text "Welcome": not found (/login.html)`},
		// No HTML file is in this change. The check runs because the repo has one.
		"a change of only a listed script runs the journey": {
			base:   files{"login.html": scriptPage, "login.js": script, at + "login.json": scriptJourney},
			change: files{"login.js": strings.Replace(script, "'Welcome'", "'Hello'", 1)}, refused: `journey login: step 2 expect text "Welcome": not found (/login.html)`},
		"hidden text is not found": {
			base:   files{at + "new.json": `{"name": "new", "files": ["new.txt"], "start": "/login.html", "steps": [{"expect text": "Secret"}]}`},
			change: files{"new.txt": "new\n"}, refused: `journey new: step 1 expect text "Secret": not found (/login.html)`},
		"a page that is gone is a finding in a step": {
			base:   files{at + "greet.json": greetJourney},
			change: files{"login.html": ""}, refused: `journey greet: step 1 go to "/login.html": status 404`},
		"a start page that is gone is skipped": {
			base:   files{at + "login.json": loginJourney},
			change: files{"login.html": ""}, result: "skipped", says: "journey login: start page /login.html could not be opened: status 404"},
		"a folder without an index is no start page": {
			base:   files{at + "docs.json": `{"name": "docs", "files": ["docs/a.txt"], "start": "/docs/", "steps": [{"expect text": "a.txt"}]}`},
			change: files{"docs/a.txt": "a\n"}, result: "skipped", says: "journey docs: start page /docs/ could not be opened: status 404"},
		"a file that is no journey is skipped": {
			base:   files{at + "odd.json": strings.Replace(loginJourney, `"click"`, `"hover"`, 1)},
			change: files{"login.html": loginPage + "<!-- new -->\n"}, result: "skipped", says: `.proofmill/browser/odd.json is not a journey: step 1: unknown step kind "hover"`},
		"a change of another file starts no journey": {
			base:   files{"login.html": quiet, at + "login.json": loginJourney},
			change: files{"other.txt": "new\n"}, result: "passed", silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := plus(plus(folder(t, "testdata/samples/node/base"), files{"login.html": loginPage}), c.base)
			r := run(t, job{base: base, packs: []string{"node"}, worker: write(c.change),
				plan: plan("code", `test -n "$(ls)"`, slices.Sorted(maps.Keys(c.change))...)})
			if c.refused != "" {
				r.refused(t, c.refused)
				return
			}
			r.passed(t)
			e := r.find("node: browser")
			if e.Result != c.result || !strings.Contains(e.Summary+"\n"+e.Log, c.says) || c.silent && strings.Contains(e.Log, "journey") {
				t.Errorf("%+v", e)
			}
		})
	}
}

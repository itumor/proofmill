package packs

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const journey = `{
  "name": "login",
  "files": ["login.html", "login.js"],
  "start": "/login.html",
  "steps": [
    {"fill": "#name", "with": "Ada"},
    {"click": "text=Sign in"},
    {"expect text": "Welcome"},
    {"go to": "/"}
  ]
}`

func TestJourneyParse(t *testing.T) {
	got, err := ParseJourney([]byte(journey))
	want := Journey{Name: "login", Files: []string{"login.html", "login.js"}, Start: "/login.html", Steps: []JourneyStep{
		{"fill", "#name", "Ada"}, {"click", "text=Sign in", ""}, {"expect text", "Welcome", ""}, {"go to", "/", ""}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := ParseJourney([]byte(strings.Replace(journey, `"Ada"`, `""`, 1))); err != nil {
		t.Error("fill can empty a field:", err)
	}
}

func TestJourneyUnknownStep(t *testing.T) {
	_, err := ParseJourney([]byte(strings.Replace(journey, `"click"`, `"hover"`, 1)))
	if err == nil || !strings.Contains(err.Error(), `step 2: unknown step kind "hover"`) {
		t.Error(err)
	}
}

func TestJourneyRefused(t *testing.T) {
	for _, c := range []struct{ old, bad string }{
		{journey, ""},
		{journey, "null"},
		{journey, "[]"},
		{journey, journey + "{}"},
		{`"start"`, `"url": "/", "start"`},
		{`"name"`, `"Name"`},
		{`"login"`, `"log: in"`},
		{`["login.html", "login.js"]`, `[]`},
		{`"login.js"`, `"*.js"`},
		{`"login.js"`, `"./login.js"`},
		{`"login.js"`, `"web/"`},
		{`"login.js"`, `7`},
		{`"/login.html"`, `"login.html"`},
		{`"/login.html"`, `"https://example.com/"`},
		{`"/login.html"`, `"//example.com/"`},
		{`"/login.html"`, `"/\\example.com/"`},
		{`"/login.html"`, `"/\t/example.com/"`},
		{`{"go to": "/"}`, `{"go to": "http://example.com/"}`},
		{`{"go to": "/"}`, `{"go to": "//example.com/"}`},
		{`{"go to": "/"}`, `{"go to": "/", "click": "a"}`},
		{`{"go to": "/"}`, `{"go to": "/", "with": "x"}`},
		{`{"go to": "/"}`, `{}`},
		{`{"go to": "/"}`, `"go to"`},
		{`"Welcome"`, `" "`},
		{`"Welcome"`, `null`},
		{`, "with": "Ada"`, ``},
		{`"Ada"`, `null`},
	} {
		text := strings.Replace(journey, c.old, c.bad, 1)
		if text == journey {
			t.Fatalf("%s is not in the journey", c.old)
		}
		if _, err := ParseJourney([]byte(text)); err == nil {
			t.Errorf("accepted: %s", text)
		}
	}
}

// The script that runs a journey reads the file itself, so it has to know the same words.
func TestJourneyWordsInTheScript(t *testing.T) {
	b, err := builtin.ReadFile("node/browser.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, words := range [][]string{journeyFields, journeySteps} {
		var quoted []string
		for _, w := range words {
			quoted = append(quoted, strconv.Quote(w))
		}
		if list := strings.Join(quoted, ", "); !strings.Contains(string(b), list) {
			t.Errorf("node/browser.py does not have %s", list)
		}
	}
}

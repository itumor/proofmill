package exam

import (
	"os"
	"regexp"
	"testing"
)

func readme(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestExampleForEveryCommand(t *testing.T) {
	doc := readme(t)
	for _, cmd := range []string{"add", "use", "remove", "list", "expiring"} {
		re := `larder(\s+--?file[= ]\S+)?[ \t]+` + cmd + `\b`
		if !regexp.MustCompile(re).MatchString(doc) {
			t.Errorf("no example for %q", cmd)
		}
	}
}

func TestFlagsAndFile(t *testing.T) {
	doc := readme(t)
	for _, re := range []string{`-days\b`, `-expires\b`, `-unit\b`, `-file\b`, `\bLARDER_FILE\b`} {
		if !regexp.MustCompile(re).MatchString(doc) {
			t.Errorf("README does not mention %s", re)
		}
	}
}

func TestExitCodes(t *testing.T) {
	doc := readme(t)
	// Some mention of "exit" must have all three codes close to it.
	for _, m := range regexp.MustCompile(`(?i)exit`).FindAllStringIndex(doc, -1) {
		near := doc[max(0, m[0]-300):min(len(doc), m[0]+600)]
		all := true
		for _, code := range []string{"0", "1", "2"} {
			all = all && regexp.MustCompile(`(^|[^0-9.-])`+code+`($|[^0-9-])`).MatchString(near)
		}
		if all {
			return
		}
	}
	t.Error("exit codes 0, 1 and 2 are not explained")
}

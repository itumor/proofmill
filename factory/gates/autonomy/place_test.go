package autonomy

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

// change is a diff of one Go file with one hunk that begins at line 10 of the old and line 20 of the new file.
func change(lines ...string) string {
	return "diff --git a/factory/x.go b/factory/x.go\nindex 1..2 100644\n--- a/factory/x.go\n+++ b/factory/x.go\n@@ -10,9 +20,9 @@ func x() {\n" +
		strings.Join(lines, "\n") + "\n"
}

func TestTheHelperHasNoProtectedClass(t *testing.T) {
	t.Parallel()
	helper := change(" \tctx := t", "+\tdir, remove, err := scratch.Dir(\"proofmill-x-\")", "+\tif err != nil {", "+\t\treturn err", "+\t}", "+\tdefer remove()",
		"+\tin, remove, err := scratch.In(dir, \"part-\")")
	if class, place := Where([]byte(helper)); class != "" || place != "" {
		t.Errorf("the helper: %q at %q", class, place)
	}
	for _, line := range []string{"+\tdefer os.RemoveAll(dir)", " \tdefer os.RemoveAll(dir)", "-\tdefer os.RemoveAll(dir)"} {
		if got := Detect([]byte(helper + line + "\n")); got != "data_deletion" {
			t.Errorf("control: %q has the class %q", line, got)
		}
	}
}

func TestTheReasonNamesTheFileAndTheLine(t *testing.T) {
	t.Parallel()
	const text = "+\tos.Remove(\"value-of-a-password\")"
	schema := "diff --git a/x.schema.json b/x.schema.json\n--- a/x.schema.json\n+++ b/x.schema.json\n@@ -1,2 +1,2 @@\n-  \"a\": 1\n+  \"a\": 2\n"
	for name, c := range map[string]struct{ diff, class, place string }{
		"a new line":                 {change(" a", "-b", "-c", `\ No newline at end of file`, "+d", text), "data_deletion", "factory/x.go line 22"},
		"an unchanged line":          {change("-b", " a", "", " \tos.Remove(f)"), "data_deletion", "factory/x.go line 22"},
		"a removed line":             {change(" a", "+b", "+c", "-\tos.Remove(f)"), "data_deletion", "factory/x.go line 11 of the old file"},
		"a second hunk":              {change(" a") + "@@ -40 +50,2 @@\n a\n" + text + "\n", "data_deletion", "factory/x.go line 51"},
		"the text behind the @@":     {strings.Replace(change(" a", "+b"), "func x()", "func removeAll()", 1), "data_deletion", "factory/x.go line 20"},
		"a second file":              {change(" a", "+b") + strings.ReplaceAll(change(text), "x.go", "y.go"), "data_deletion", "factory/y.go line 20"},
		"a @@ that nobody can read":  {strings.Replace(change(" a", text), "-10,9 +20,9", "?", 1), "data_deletion", "factory/x.go"},
		"a removed block":            {change(" a", `-resource "x" "y" {`), "data_deletion", "factory/x.go line 11 of the old file"},
		"the name":                   {"diff --git a/deploy/app.yaml b/deploy/app.yaml\n@@ -1 +1 @@\n-a\n+b\n", "unclassified", "deploy/app.yaml"},
		"the name, before the lines": {"diff --git a/db/migrations/x.go b/db/migrations/x.go\n@@ -1 +1 @@\n+b\n", "production_database", "db/migrations/x.go"},
		"a rule of the factory":      {"diff --git a/factory/patch/x.go b/factory/patch/x.go\n@@ -1 +1 @@\n+b\n", "factory_policy", "factory/patch/x.go"},
		"the mode":                   {"diff --git a/x.go b/x.go\nold mode 100644\nnew mode 100755\n", "unclassified", "x.go"},
		"a deleted file":             {"diff --git a/x.go b/x.go\ndeleted file mode 100644\n--- a/x.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\n", "data_deletion", "x.go"},
		"a deleted file with a hit":  {"diff --git a/x.go b/x.go\ndeleted file mode 100644\n--- a/x.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-os.Remove(f)\n", "data_deletion", "x.go line 2 of the old file"},
		"a schema, not the next one": {schema + change("+a"), "unclassified", "x.schema.json"},
		"the first of two names":     {"diff --git a/a.yaml b/a.yaml\n@@ -1 +1 @@\n+b\ndiff --git a/b.yaml b/b.yaml\n@@ -1 +1 @@\n+b\n", "unclassified", "a.yaml"},
		"nothing":                    {change("+a"), "", ""},
		"no diff":                    {"", "unclassified", ""},
	} {
		class, place := Where([]byte(c.diff))
		if class != c.class || place != c.place {
			t.Errorf("%s: %q at %q, want %q at %q", name, class, place, c.class, c.place)
		}
		if got := Detect([]byte(c.diff)); got != class {
			t.Errorf("%s: Detect says %q, and Where %q", name, got, class)
		}
	}

	protected := []string{"data_deletion", "secrets"}
	bad := change(" a", text)
	for name, c := range map[string]struct {
		level, declared, diff, reason, place string
		records                              int
	}{
		"shadow":                        {"shadow", "code", bad, `class "data_deletion" always needs a person: factory/x.go line 21`, "factory/x.go line 21", 1},
		"auto":                          {"auto", "code", bad, `class "data_deletion" always needs a person: factory/x.go line 21`, "factory/x.go line 21", 1},
		"auto_now":                      {"auto_now", "code", bad, `class "data_deletion" always needs a person: factory/x.go line 21`, "factory/x.go line 21", 1},
		"no diff":                       {"auto", "code", "", `class "unclassified" always needs a person`, "", 1},
		"only the plan says it":         {"auto", "secrets", change("+a"), `class "secrets" always needs a person`, "", 1},
		"the plan has a class":          {"propose", "data_deletion", bad, `class "data_deletion" always needs a person: factory/x.go line 21`, "", 0},
		"the plan has another one":      {"propose", "secrets", bad, `class "data_deletion" always needs a person: factory/x.go line 21`, "", 0},
		"the plan has one without line": {"propose", "secrets", change("+a"), `class "secrets" always needs a person`, "", 0},
		"the project asks for a person": {"propose", "code", bad, "level propose: a person merges", "", 0},
		"the project only looks":        {"observe", "secrets", bad, "level propose: a person merges", "", 0},
	} {
		var got []Opened
		record := func(_, _ string, detail any) error {
			got = append(got, detail.(Opened))
			return nil
		}
		reason, err := Open(record, "r", "", c.declared, c.level, protected, ports.Opened{Job: "J-1", Repo: "a/b"}, []byte(c.diff), nil)
		if err != nil || reason != c.reason || len(got) != c.records {
			t.Errorf("%s: %q, %d records, %v", name, reason, len(got), err)
			continue
		}
		if strings.Contains(reason, "password") {
			t.Errorf("%s: the reason has the text of the line: %s", name, reason)
		}
		if len(got) == 1 && (got[0].Place != c.place || got[0].Level != "propose") {
			t.Errorf("%s: recorded %+v", name, got[0])
		}
	}
}

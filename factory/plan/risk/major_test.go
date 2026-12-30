package risk

import (
	"fmt"
	"testing"
)

func TestMajorVersion(t *testing.T) {
	diff := func(file, old, now string) string {
		return fmt.Sprintf("diff --git a/%s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1 +1 @@\n-%s\n+%s\n", file, old, now)
	}
	const h1, h2 = "1111111111111111111111111111111111111111", "9222222222222222222222222222222222222222"
	for name, c := range map[string]struct {
		title, body, diff string
		want              bool
	}{
		"Dependabot":               {title: "Bump lodash from 3.10.1 to 4.17.21", want: true},
		"Dependabot, minor":        {title: "Bump lodash from 4.16.0 to 4.17.21"},
		"Dependabot, ten is more":  {title: "Bump x from 9.1.0 to 10.0.0", want: true},
		"Dependabot, downgrade":    {title: "Bump x from 10.1.0 to 9.0.0"},
		"Dependabot, a group":      {title: "Bump the all group with 2 updates", body: "Updates `a` from 1.2.0 to 1.3.0\nUpdates `b` from 1.2.0 to 2.0.0", want: true},
		"Dependabot, minor group":  {title: "Bump the all group with 2 updates", body: "Updates `a` from 1.2.0 to 1.3.0\nUpdates `b` from 1.2.0 to 1.2.1"},
		"Renovate":                 {title: "Update dependency lodash to v4", want: true},
		"Renovate, minor":          {title: "Update dependency lodash to v4.17.21"},
		"Renovate, a group":        {title: "Update all (major)", want: true},
		"Renovate, the table":      {title: "Update all", body: "| [x](https://x) | `^1.2.0` -> `^2.0.0` |", want: true},
		"Renovate, the arrow":      {title: "Update all", body: "| [x](https://x) | `1.2.0` → `2.0.0` |", want: true},
		"Renovate, the word":       {title: "Update all", body: "| x | dependencies | major | `a` -> `b` |", want: true},
		"Renovate, a minor table":  {title: "Update all", body: "| [x](https://x) | `^1.2.0` -> `^1.3.0` |"},
		"Renovate, a digest":       {title: "Update x digest", body: "| x | digest | `1a2b3c4` -> `9d8e7f6` |"},
		"release notes tell more":  {title: "Bump x from 1.1.0 to 1.2.0", body: "We moved from 1.0 to 2.0 of our own server."},
		"package.json":             {diff: diff("package.json", `    "lodash": "^3.10.1",`, `    "lodash": "^4.17.21",`), want: true},
		"package.json, minor":      {diff: diff("package.json", `    "lodash": "^4.16.0",`, `    "lodash": "^4.17.21",`)},
		"package.json, short":      {diff: diff("package.json", `    "lodash": "^3",`, `    "lodash": "^4",`), want: true},
		"go.mod, a new path":       {diff: diff("go.mod", "\texample.com/lib v1.9.0", "\texample.com/lib/v2 v2.0.0"), want: true},
		"go.mod, the next path":    {diff: diff("go.mod", "\texample.com/lib/v2 v2.9.0", "\texample.com/lib/v3 v3.0.0"), want: true},
		"go.mod, minor":            {diff: diff("go.mod", "\texample.com/lib/v2 v2.0.0", "\texample.com/lib/v2 v2.1.0")},
		"requirements.txt":         {diff: diff("requirements.txt", "django==4.2.1", "django==5.0"), want: true},
		"an image":                 {diff: diff("Dockerfile", "FROM node:20-alpine", "FROM node:22-alpine"), want: true},
		"an action":                {diff: diff(".github/workflows/ci.yml", "      - uses: actions/checkout@v4", "      - uses: actions/checkout@v5"), want: true},
		"a pinned action":          {diff: diff(".github/workflows/ci.yml", "      - uses: a/b@"+h1+" # v4.1.0", "      - uses: a/b@"+h2+" # v5.0.0"), want: true},
		"a pinned action, minor":   {diff: diff(".github/workflows/ci.yml", "      - uses: a/b@"+h1+" # v4.1.0", "      - uses: a/b@"+h2+" # v4.2.0")},
		"the title hides it":       {title: "Bump lodash from 4.0.0 to 4.0.1", diff: diff("package.json", `"lodash": "3.10.1"`, `"lodash": "4.0.1"`), want: true},
		"another package":          {diff: diff("package.json", `"a": "1.0.0"`, `"b": "2.0.0"`)},
		"a number that is no more": {diff: diff("app.js", "retry(10)", "retry(20)")},
		"a changelog":              {diff: diff("CHANGELOG.md", "version 1.0.0", "version 2.0.0")},
		"nothing":                  {},
	} {
		if got := Major(c.title, c.body, []byte(c.diff)); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

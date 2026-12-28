package intake

import "testing"

func TestHiddenPlan(t *testing.T) {
	plan := "proofmill-plan:\n  scope: x\n  files: [a]\n"
	for before, ok := range map[string]bool{
		"":                                true,
		"Text.\n\n":                       true,
		"<!-- hint -->\nText\n":           true,
		"<!-- a\n-- b\n-->\n\n":           true,
		"List<String> and a < b\n":        true,
		"<details><summary>x</summary>\n": true,
		"[docs]: https://example.com/a \"title\"\n\n": true,
		"[docs]: https://example.com/a\n":             true,
		"Text\n<!--\n":                                false,
		"<!-- a > b -\n":                              false,
		"<!-- a --> <!-- b\n\n":                       false,
		"```\n<!--\n```\n":                            false, // cannot be told from a comment for sure
		"<a title=\"\n":                               false,
		"<img alt='x\ny\n":                            false,
		"[//]: # (\n":                                 false,
		"Text\n\n[x]: https://example.com \"a\nb\n":   false,
	} {
		if p, err := planInText(before + plan); (err == nil && p != nil) != ok {
			t.Errorf("%q: %v %v", before, p, err)
		}
	}
}

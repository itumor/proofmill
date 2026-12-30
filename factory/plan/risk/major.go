package risk

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// release is a version, or a number that can be one. What stands before it decides.
	release = regexp.MustCompile(`(?i)\bv?(\d{1,9})(\.\d+)*\b`)
	// digest is a pinned commit or image, whose digits say nothing.
	digest = regexp.MustCompile(`\b[0-9a-f]{32,128}\b`)
	// ending is the major version in the path of a Go module, as in "example.com/lib/v2".
	ending = regexp.MustCompile(`/v\d+([\s"]|$)`)

	fromTo   = regexp.MustCompile("(?i)\\bfrom\\s+[`\"^~<>=v ]*(\\d{1,9})\\S*\\s+to\\s+[`\"^~<>=v ]*(\\d{1,9})")
	toMajor  = regexp.MustCompile(`(?i)\bto\s+v\d+(\s|$)|\(major\)`) // Renovate writes the whole version when only the rest of it rises
	bumps    = regexp.MustCompile(`(?i)^\W*(bumps|updates)\b`)
	arrow    = regexp.MustCompile("`[\\^~<>=v ]*(\\d{1,9})(?:[.-][^`]*)?`\\s*(?:->|→)\\s*`[\\^~<>=v ]*(\\d{1,9})(?:[.-][^`]*)?`")
	majorRow = regexp.MustCompile(`(?i)\|\s*major\s*\|`)
)

// Major reports whether an update brings a new major version of something: the first number of a version
// rises. It reads the title, the lines in which Renovate and Dependabot list their updates, and the diff,
// so no single one of them can hide it. In doubt it says yes, which only leaves the merge to a person.
func Major(title, body string, diff []byte) bool {
	if toMajor.MatchString(title) || rises(fromTo, title) {
		return true
	}
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "|") && (majorRow.MatchString(l) || rises(arrow, l)) || bumps.MatchString(l) && rises(fromTo, l) {
			return true
		}
	}
	return majorInDiff(diff)
}

func rises(re *regexp.Regexp, text string) bool {
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if number(m[2]) > number(m[1]) {
			return true
		}
	}
	return false
}

func number(s string) int { n, _ := strconv.Atoi(s); return n }

// majorInDiff compares each version that a block of changed lines adds with the one that it removes at the
// same place, behind the same text.
func majorInDiff(diff []byte) (found bool) {
	was, now := map[string][]int{}, ""
	last := byte(0)
	Lines(diff, func(file string, mark byte, line string) {
		if found || mark == 'b' || OfFile(file) == "docs" {
			return
		}
		if file != now || mark == '-' && last == '+' {
			was, now = map[string][]int{}, file
		}
		last = mark
		for _, v := range releases(line) {
			if mark == '-' {
				was[v.behind] = append(was[v.behind], v.major)
			} else if old := was[v.behind]; len(old) > 0 {
				found = found || v.major > old[0]
				was[v.behind] = old[1:]
			}
		}
	})
	return found
}

type versionAt struct {
	behind string // the text of the line before it, without other versions
	major  int
}

func releases(line string) (out []versionAt) {
	line = ending.ReplaceAllString(digest.ReplaceAllString(line, "#"), "$1")
	behind, at := "", 0
	for _, m := range release.FindAllStringSubmatchIndex(line, -1) {
		behind += line[at:m[0]]
		at = m[1]
		text := line[m[0]:m[1]]
		// A number alone is a version behind a sign that pins one: node:20, checkout@4, ^4 or ==4.
		if strings.Contains(text, ".") || text[0] == 'v' || text[0] == 'V' || strings.HasSuffix(behind, ":") || strings.ContainsAny(behind[max(len(behind)-1, 0):], "@^~=") {
			out = append(out, versionAt{behind, number(line[m[2]:m[3]])})
		}
		behind += "#"
	}
	return out
}

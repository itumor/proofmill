package patch

import (
	"strings"
	"testing"
)

// A setting that names a variable holds no secret. Everything else behind these words is refused as
// before. The fake secrets are joined from two strings, so that scanners stay quiet.
func TestAssignedSecret(t *testing.T) {
	const own = "router-credential-0001"
	fake := "Zq7Lm2Xv" + "9Tc4Rb8Nw3Kd"
	hub := "gh" + "p_" + strings.Repeat("Fake", 9)
	ref := "env:" + "PROOFMILL_GITHUB_TOKEN"
	for name, c := range map[string]struct{ line, want string }{
		"a reference in Go":        {`Token: "` + ref + `",`, ""},
		"a reference in YAML":      {`    token: '` + ref + `' # ours`, ""},
		"a reference in JSON":      {`{"token": "` + ref + `", "api_key": "` + ref + `"}`, ""},
		"next to other fields":     {`gh: { token: "` + ref + `", type: github, url: "https://git.example.com" }`, ""},
		"in a sentence":            {"Write `token: \"" + ref + "\"` there.", ""},
		"a name with a number":     {`token: "env:PROOFMILL_OAUTH2_TOKEN_2"`, ""},
		"a reference, assigned":    {`token := "` + ref + `"`, ""},
		"a plain value":            {`Token: "` + fake + `"`, "password or token"},
		"a token behind env:":      {`Token: "env:` + fake + `"`, "password or token"},
		"a known token behind it":  {`Token: "env:` + hub + `"`, "GitHub token"},
		"capitals behind env:":     {`Token: "env:` + strings.ToUpper(fake) + `"`, "password or token"},
		"more behind the name":     {`Token: "` + ref + ":" + fake + `"`, "password or token"},
		"a dash behind the name":   {`Token: "` + ref + "-" + fake + `"`, "password or token"},
		"a word before env:":       {`Token: "x` + ref + `"`, "password or token"},
		"ENV: in capitals":         {`Token: "ENV:PROOFMILL_GITHUB_TOKEN"`, "password or token"},
		"the name without env:":    {`Token: "PROOFMILL_GITHUB_TOKEN"`, "password or token"},
		"a token after one":        {`{"token": "` + ref + `", "password": "` + fake + `"}`, "password or token"},
		"a token before one":       {`{"password": "` + fake + `", "token": "` + ref + `"}`, "password or token"},
		"a token inside one":       {`token: "` + ref + `" + password="` + fake + `"`, "password or token"},
		"a token stuck to it":      {`token: "` + ref + `"` + fake + `"`, "password or token"},
		"a loose token next to it": {`token: "` + ref + `", // was ` + fake, "password or token"},
		"another field with one":   {`{Token: "` + ref + `", Other: "` + fake + `"}`, "password or token"},
		"added to a reference":     {`Token: "` + ref + `" + "abcdefghijklmnopqrstuvwx"`, "password or token"},
		"the key of a value":       {`{token: "` + ref + `": "` + fake + `"}`, "password or token"},
		"letters behind env:":      {`Token: "env:ABCDEFGHJKLMNPQRSTUVWX"`, "password or token"},
		"a token as part of it":    {`Token: "env:MY_` + strings.ToUpper(fake) + `"`, "password or token"},
		"two lines (control)":      {"token:\n  \"" + fake + "\"", "password or token"},
		"a token on the next line": {"token: \"" + ref + "\"\ntoken: \"" + fake + "\"", "password or token"},
		"a file with a token":      {`token: "file:/run/` + fake + `"`, "password or token"},
		"a command with a token":   {`token: "exec:echo` + fake + `"`, "password or token"},
		"a known token next to it": {`token: "` + ref + `" # ` + hub, "GitHub token"},
		"the router's own secret":  {`token: "` + ref + `" # ` + own, "credential of the router"},
	} {
		if got := FindSecret([]byte(c.line), []string{own}); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

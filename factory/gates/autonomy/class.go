package autonomy

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/patch"
)

// plain matches the only files that a machine may merge: documents and program text. Everything
// else, such as YAML, JSON, Terraform, scripts, lock files and names without an ending, can hold
// infrastructure, access rules or secrets in forms that no list of patterns covers. The one exception
// is a schema that only gets new settings, see onlyNewSettings.
var plain = regexp.MustCompile(`(?i)\.(md|rst|adoc|go|py|js|jsx|mjs|ts|tsx|css|scss|html|vue|svelte|java|kt|rb|rs|c|h|cc|cpp|hpp|cs|php|swift|scala|ex|exs)$`)

// configText matches program text that steers a build or a deployment.
var configText = regexp.MustCompile(`(?i)(^|/)(setup|conftest|noxfile|fabfile|gulpfile|gruntfile|build|settings|config)\.\w+$|\.config\.\w+$|(^|/)\.`)

// noConfig matches the names in configText that steer nothing: a document, and Go code, whose build reads no file
// called config or settings. A name in a hidden folder is not among them.
var noConfig = regexp.MustCompile(`(?i)^([^./][^/]*/)*((setup|build|settings|config)\.(md|rst|adoc)|(settings|config)\.go)$`)

// rules find protected changes inside plain files too, so that a plan cannot call them "docs".
// ponytail: patterns, not a parser. A false alarm costs one click of a person. A deletion that is
// hidden in ordinary code on purpose has to be found by the review and the checks.
var rules = []struct {
	class      string
	path, line *regexp.Regexp
}{
	{"ci_config", regexp.MustCompile(`(?i)(^|/)(\.github|\.gitea|\.forgejo|\.circleci|\.gitlab|\.buildkite|\.woodpecker|\.drone|\.travis|\.tekton)|(^|/)(jenkinsfile|azure-pipelines|bitbucket-pipelines|atlantis\.ya?ml|renovate|\.pre-commit)`), nil},
	{"factory_policy", regexp.MustCompile(`(?i)(^|/)(factory\.ya?ml|policy\.ya?ml|\.proofmill/|codeowners$|\.gitleaks\.toml$|\.gitleaksignore$|agents\.md$|claude\.md$|cmd/proofmill-update/|factory/selfupdate/|factory/gates/|factory/patch/|factory/plan/risk/)`),
		regexp.MustCompile(`"factory_policy"`)}, // the lists of what a machine may never merge name it
	{"secrets", regexp.MustCompile(`(?i)(^|/)\.env|secret|credential|vault|\.(pem|key|p12|pfx|jks|kdbx)$`),
		regexp.MustCompile(`(?i)kind:\s*["']?(sealed|external)?secret|_authtoken|secretsmanager|secret_key|private_key|aws_kms|key_?vault`)},
	{"identity_access", regexp.MustCompile(`(?i)(^|[/_.-])(iam|rbac|sudoers|permissions?|authorized_keys)([/_.-]|$)`),
		regexp.MustCompile(`(?i)aws_iam|azurerm_role|google_\w*iam|kind:\s*["']?(cluster)?role(binding)?\b|serviceaccount|assume_?role|(^|[^a-z])sts:|"?principal"?\s*[:=]|setuid|sudo\s|aws::iam|aws-cdk|cdktf|pulumi`)},
	{"network_exposure", regexp.MustCompile(`(?i)(^|[/_.-])(ingress|firewall|security[_-]?groups?|network[_-]?polic(y|ies)|nginx)([/_.-]|$)`),
		regexp.MustCompile(`(?i)0\.0\.0\.0|::/0|security_group|publicly_accessible|loadbalancer|nodeport|hostnetwork|kind:\s*["']?(ingress|gateway|networkpolicy|httproute|virtualservice)|aws_(lb|alb|elb)\b|public-read|aws::(ec2|elasticloadbalancing)`)},
	{"production_database", regexp.MustCompile(`(?i)(^|/)(migrations?|migrate|flyway|liquibase|alembic)(/|$)|\.sql$`),
		regexp.MustCompile(`(?i)aws_(db|rds|dynamodb|docdb|elasticache)|\balter\s+table|\bcreate\s+(unique\s+)?index|google_sql|azurerm_\w*sql|aws::(rds|dynamodb)|\b(add|change|rename)_column\b`)},
	{"data_deletion", nil,
		regexp.MustCompile(`(?i)\bdrop\s+(table|database|schema|column|index|collection)|\btruncate\b|\bdelete\s+from|\brm\s+-|\b(drop|remove)_(table|column|index|database)\b|\.drop\(|\bos\.remove|\bunlink|\brmdir|force_destroy|terraform\s+destroy|kubectl\s+delete|deletion_protection|skip_final_snapshot|prevent_destroy|\bdropdb\b|deletemany|rmtree|removeall`)},
}

var block = regexp.MustCompile(`^-\s*(resource|module|data)\s+"|^-\s*kind:`)

// Place is one place of a change that gives it a class.
type Place struct {
	Class string `json:"class"`
	File  string `json:"file"`
	Line  int    `json:"line"`          // in the new file, or in the old one when Old is set; 0: the file as a whole
	Old   bool   `json:"old,omitempty"` // the change takes the line away
	Text  string `json:"text"`          // the line, or what there is about the file

	weak   bool // only the last one of these counts for the class, and only when no other place has one
	schema bool // such a place counts only when nothing came before it
}

// opaque says that a change holds something that nobody can read in it.
const opaque = "the change of this file is binary, so nobody can read it"

// Detect returns the protected class of the first changed file or line that has one, or "". What
// it cannot read counts as protected.
func Detect(diff []byte) string {
	class, _ := Where(diff)
	return class
}

// starts are the first lines of a hunk in the old and in the new file.
var starts = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// Where is Detect that also returns the place where a rule matched, such as "main.go line 12", or "" when there is
// none. It names only the file when its name, its mode or its content as a whole decided. The number of a removed
// line is the one that it had in the old file, and the place says so. For the text behind the @@ of a hunk it is the
// first line of the hunk, because the diff does not say more. The place never has the text of the line, which can
// hold a secret.
func Where(diff []byte) (class, place string) {
	if len(diff) == 0 {
		return "unclassified", ""
	}
	var at Place
	for _, p := range Places(diff) {
		switch {
		case !p.weak:
			return p.Class, p.where()
		case p.schema && class != "":
		case p.Class != class: // else the first place of this class stays
			class, at = p.Class, p
		}
	}
	return class, at.where()
}

// Places returns every place that gives the change a class, in the order of the change. One line can be a place
// of several classes.
func Places(diff []byte) (out []Place) {
	name, inHunk := "", false
	before, after, known := 0, 0, false // the numbers of the next line in the old and in the new file, when they are known
	var schema []string                 // the lines of a schema that changed, and nil for every other file
	inSchema := false
	add := func(p Place) {
		p.File = name
		out = append(out, p)
	}
	leave := func() { // what is known about a schema only when all of it was read
		if inSchema && !onlyNewSettings(schema) {
			add(Place{Class: "unclassified", Text: "the change of this schema does more than to add settings that are off", weak: true, schema: true})
		}
		schema, inSchema = nil, false
	}
	for _, raw := range bytes.Split(diff, []byte("\n")) {
		l := string(raw)
		if both, ok := strings.CutPrefix(l, "diff --git "); ok {
			leave()
			// Without renames the line is "a/X b/X", so the first half is the name.
			name = strings.Trim(both[:len(both)/2], `" `)
			name = strings.TrimPrefix(name, "a/")
			inHunk = false
			if c := patch.Class([]string{name}); c != "" {
				add(Place{Class: c, Text: "the name of the file"})
			}
			if inSchema = schemaFile.MatchString(name); !inSchema && (!plain.MatchString(name) || configText.MatchString(name) && !noConfig.MatchString(name)) {
				add(Place{Class: "unclassified", Text: "a file of this kind can hold infrastructure, access rules or settings", weak: true})
			}
			for _, r := range rules {
				if r.path != nil && r.path.MatchString(name) && r.class != patch.Class([]string{name}) {
					add(Place{Class: r.class, Text: "the name of the file"})
				}
			}
			continue
		}
		head := strings.HasPrefix(l, "@@")
		if head {
			inHunk = true // the line may name the block that the change is in
		}
		if !inHunk {
			if strings.HasPrefix(l, "GIT binary patch") || strings.HasPrefix(l, "Binary files") {
				add(Place{Class: "unclassified", Text: opaque, weak: true})
			}
			if strings.HasPrefix(l, "new mode") || strings.HasPrefix(l, "new file mode 100755") || inSchema && strings.HasPrefix(l, "new file") {
				add(Place{Class: "unclassified", Text: "the file gets another mode, or is a new program or schema: " + l, weak: true})
			}
			if strings.HasPrefix(l, "deleted file") {
				add(Place{Class: "data_deletion", Text: "the file is deleted", weak: true})
			}
			continue
		}
		if inSchema && !head {
			schema = append(schema, l)
		}
		at := Place{Line: after, Text: short(l)}
		switch {
		case head:
			m := starts.FindStringSubmatch(l)
			if known = m != nil; known {
				before, _ = strconv.Atoi(m[1])
				after, _ = strconv.Atoi(m[2])
			}
			if at.Line = after; known && after == 0 { // nothing is left of the file
				at.Line, at.Old = before, true
			}
		case strings.HasPrefix(l, "-"):
			at.Line, at.Old = before, true
			before++
		case strings.HasPrefix(l, "+"):
			after++
		case !strings.HasPrefix(l, `\`): // that is only a remark of git about the line before
			before, after = before+1, after+1
		}
		if !known {
			at.Line = 0
		}
		// Unchanged lines count too: a new size matters more when the line above says aws_db_instance.
		deletes := block.MatchString(l)
		if deletes {
			at.Class = "data_deletion"
			add(at)
		}
		for _, r := range rules {
			if r.line != nil && r.line.MatchString(l) && !(deletes && r.class == "data_deletion") {
				at.Class = r.class
				add(at)
			}
		}
	}
	leave()
	return out
}

// short keeps the start of a line, because a line can be as long as a file.
func short(l string) string {
	const most = 200
	if len(l) <= most {
		return strings.ToValidUTF8(l, "?")
	}
	return strings.ToValidUTF8(l[:most], "") + " ..."
}

// where names the place without its text, which can hold a secret.
func (p Place) where() string { return numbered(p.File, p.Line, p.Old) }

// numbered is the place of a line. old says that the number is of the file before the change.
func numbered(file string, line int, old bool) string {
	switch {
	case file == "" || line == 0:
		return file
	case old:
		return fmt.Sprintf("%s line %d of the old file", file, line)
	}
	return fmt.Sprintf("%s line %d", file, line)
}

package autonomy

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/sortie-ai/sortie/factory/patch"
)

// rules find protected changes in a patch, so that a plan cannot call them "docs".
// ponytail: patterns, not a parser. They only decide whether a machine may merge, so a false
// alarm costs one click of a person. Changes hidden on purpose need the review and the checks.
var rules = []struct {
	class      string
	path, line *regexp.Regexp
}{
	{"ci_config", regexp.MustCompile(`(?i)(^|/)(\.github|\.gitea|\.forgejo|\.circleci|\.gitlab|\.buildkite|\.woodpecker|\.drone|\.travis|\.tekton)|(^|/)(jenkinsfile|azure-pipelines|bitbucket-pipelines|atlantis\.ya?ml|renovate|\.pre-commit)`), nil},
	{"factory_policy", regexp.MustCompile(`(?i)(^|/)(factory\.ya?ml|policy\.ya?ml|\.proofmill/|codeowners$|agents\.md$|claude\.md$)`), nil},
	{"secrets", regexp.MustCompile(`(?i)(^|/)\.env|secret|credential|vault|\.(pem|key|p12|pfx|jks|kdbx)$`),
		regexp.MustCompile(`(?i)kind:\s*["']?(sealed|external)?secret|secretsmanager|secret_key|private_key|aws_kms|key_?vault`)},
	{"identity_access", regexp.MustCompile(`(?i)(^|[/_.-])(iam|rbac|sudoers|permissions?|authorized_keys)([/_.-]|$)`),
		regexp.MustCompile(`(?i)aws_iam|azurerm_role|google_\w*iam|kind:\s*["']?(cluster)?role(binding)?\b|serviceaccount|assume_?role|sts:|"?principal"?\s*[:=]|setuid|sudo\s`)},
	{"network_exposure", regexp.MustCompile(`(?i)(^|[/_.-])(ingress|firewall|security[_-]?groups?|network[_-]?polic(y|ies)|nginx)([/_.-]|$)`),
		regexp.MustCompile(`(?i)0\.0\.0\.0|::/0|security_group|publicly_accessible|loadbalancer|nodeport|hostnetwork|kind:\s*["']?(ingress|gateway|networkpolicy|httproute|virtualservice)|aws_(lb|alb|elb)\b|public-read`)},
	{"production_database", regexp.MustCompile(`(?i)(^|/)(migrations?|flyway|liquibase|alembic)(/|$)|\.sql$`),
		regexp.MustCompile(`(?i)aws_(db|rds|dynamodb|docdb|elasticache)|\balter\s+table|\bcreate\s+(unique\s+)?index|google_sql|azurerm_\w*sql`)},
	{"data_deletion", nil,
		regexp.MustCompile(`(?i)\bdrop\s+(table|database|schema|column|index|collection)|\btruncate\b|\bdelete\s+from|\brm\s+-\w*[rf]|force_destroy|terraform\s+destroy|kubectl\s+delete|deletion_protection|skip_final_snapshot|prevent_destroy|\bdropdb\b|deletemany|rmtree|removeall`)},
}

var block = regexp.MustCompile(`^-\s*(resource|module|data)\s+"|^-\s*kind:`)

// Detect returns the protected class of the first changed file or line that has one, or "". What
// it cannot read counts as protected.
func Detect(diff []byte) string {
	if len(diff) == 0 {
		return "unreadable"
	}
	found, inHunk := "", false
	for _, raw := range bytes.Split(diff, []byte("\n")) {
		l := string(raw)
		if name, ok := strings.CutPrefix(l, "diff --git "); ok {
			// Without renames the line is "a/X b/X", so the first half is the name.
			name = strings.Trim(name[:len(name)/2], `" `)
			name = strings.TrimPrefix(name, "a/")
			inHunk = false
			if c := patch.Class([]string{name}); c != "" {
				return c
			}
			for _, r := range rules {
				if r.path != nil && r.path.MatchString(name) {
					return r.class
				}
			}
			continue
		}
		if strings.HasPrefix(l, "@@") {
			inHunk = true // the line may name the block that the change is in
		}
		if !inHunk {
			if strings.HasPrefix(l, "GIT binary patch") || strings.HasPrefix(l, "Binary files") {
				found = "unreadable"
			}
			if strings.HasPrefix(l, "deleted file") {
				found = "data_deletion"
			}
			continue
		}
		// Unchanged lines count too: a new size matters more when the line above says aws_db_instance.
		if block.MatchString(l) {
			return "data_deletion"
		}
		for _, r := range rules {
			if r.line != nil && r.line.MatchString(l) {
				return r.class
			}
		}
	}
	return found
}

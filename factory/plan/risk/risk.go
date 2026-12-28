// Package risk derives the risk class of a change from its files and lines, so that a plan
// cannot call a deleted database "docs".
//
// The rules are patterns, so they can miss a change that hides on purpose. They only ever make a
// class stricter, and a person merges every protected class.
package risk

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// order goes from harmless to strict. Everything after "dependency" always needs a person.
var order = []string{"", "docs", "code", "dependency", "ci_config", "network_exposure", "identity_access",
	"secrets", "production_database", "data_deletion", "factory_policy"}

// Rank compares classes. A class that nobody knows is the strictest one.
func Rank(class string) int {
	if i := slices.Index(order, class); i >= 0 {
		return i
	}
	return len(order)
}

// Stricter returns the class that needs more care.
func Stricter(a, b string) string {
	if Rank(b) > Rank(a) {
		return b
	}
	return a
}

type rule struct {
	class string
	match *regexp.Regexp
}

func r(class, expr string) rule { return rule{class, regexp.MustCompile(`(?i)` + expr)} }

var files = []rule{
	r("factory_policy", `(^|/)(factory\.ya?ml|\.proofmill/|codeowners$)`),
	r("ci_config", `(^|/)(\.github/(workflows|actions)/|\.gitea/|\.forgejo/|\.circleci/|\.buildkite/|\.tekton/|\.woodpecker|\.drone\.ya?ml|\.travis\.ya?ml|\.gitlab-ci|\.gitlab/ci|jenkinsfile|azure-pipelines|bitbucket-pipelines|atlantis\.ya?ml|\.pre-commit-config)`),
	r("secrets", `(^|/)(\.env(\.[^/]*)?|\.netrc|\.pgpass|id_(rsa|ed25519|ecdsa)|[^/]*secrets?\.(ya?ml|json|tfvars|env)|[^/]*\.(pem|key|p12|pfx|jks|kdbx))$`),
	r("production_database", `(^|/)(migrations?|migrate|alembic|flyway|liquibase)/.*\.(sql|py|rb|js|ts|go|xml|ya?ml)$`),
	r("identity_access", `(^|/)(rbac|iam|authorized_keys|sudoers)([._/-]|$)`),
	r("dependency", `(^|/)(go\.(mod|sum|work)|package(-lock)?\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|(requirements|constraints)[^/]*\.txt|pyproject\.toml|setup\.py|pipfile(\.lock)?|poetry\.lock|uv\.lock|cargo\.(toml|lock)|gemfile(\.lock)?|pom\.xml|build\.gradle(\.kts)?|chart\.(yaml|lock)|\.terraform\.lock\.hcl|galaxy\.ya?ml|(collections|roles)/requirements\.ya?ml)$`),
	r("docs", `(\.(md|markdown|rst|adoc|txt|png|jpe?g|gif)|(^|/)(license|notice|authors|changelog))$`),
}

// added holds what a new line may not bring in without a person, removed what may not go away.
var added = []rule{
	r("data_deletion", `\bdrop\s+(table|database|schema|column|index|view|tablespace|collection|keyspace)\b|\btruncate\s+(table\s+)?["\x60\w]+\s*;|\bdelete\s+from\b`),
	r("data_deletion", `\b(terraform|tofu|pulumi|cdk)\b.*\bdestroy\b|\bkubectl\b.*\bdelete\b|\bhelm\b.*\buninstall\b|\baws\b.*\b(rm|rb|delete-[a-z-]+|terminate-instances)\b`),
	r("data_deletion", `\brm\s+(-\w+\s+|--\w[\w-]*\s+)*(-\w*r\w*|--recursive)\b|\bmkfs|\bdd\s+.*\bof=/|\bgit\b.*\bpush\b.*(--force|\s-f\b)`),
	r("data_deletion", `\b(force_destroy|skip_final_snapshot|delete_automated_backups)\b\s*[:=]\s*"?true|\b(prevent_destroy|deletion_protection(_enabled)?|enable_deletion_protection|backup)\b\s*[:=]\s*"?false|\b(backup_retention_period)\b\s*=\s*0`),
	r("data_deletion", `^\s*(-\s*)?state:\s*["']?absent|\b(drop_table|drop_column|drop_database|dropdatabase|droptable|dropcolumn|deletemany|delete_all|destroy_all)\b|reclaimpolicy:\s*delete`),
	r("production_database", `\b(aws_(db|rds|dynamodb|redshift|docdb|neptune)_\w+|google_(sql|spanner|bigtable)_\w+|azurerm_(mssql|mysql|postgresql|cosmosdb)_\w+)|\b(alter|create)\s+(unique\s+)?(table|index|database|schema)\b`),
	r("secrets", `^\s*(-\s*)?["']?kind["']?:\s*["']?(secret|sealedsecret|externalsecret|secretstore)\b|\b(aws_(secretsmanager|ssm_parameter|kms)|vault_|google_secret_manager|azurerm_key_vault)\w*`),
	r("identity_access", `^\s*(-\s*)?["']?kind["']?:\s*["']?((cluster)?role(binding)?|serviceaccount)\b|\b(aws_iam|azurerm_role|azuread)_\w+|\bgoogle_\w*iam\w*|\bcluster-admin\b|\bsts:assumerole|["']?(iam|sts):\w*\*|\bnopasswd\b|\bauthorized_keys?\b|^\W*grant\s+.+\s+to\s|\bprivileged:\s*["']?true|\bchmod\s+(-\w+\s+)*(0?777|[ugoa]*\+\w*s)`),
	r("network_exposure", `0\.0\.0\.0/0|::/0|["']0\.0\.0\.0["':]|\btype:\s*["']?(loadbalancer|nodeport)\b|^\s*(-\s*)?["']?kind["']?:\s*["']?(ingress|gateway|httproute|networkpolicy)\b|\bhost(network|port):|\b(aws_(security_group|vpc_security_group|network_acl|lb|alb|elb|route53)|google_compute_firewall|azurerm_(network_security|public_ip|firewall))\w*|\b(publicly_accessible|map_public_ip_on_launch|associate_public_ip_address)\b\s*=\s*"?true|\bacl\b\s*=\s*"public-`),
}

var removed = []rule{
	r("data_deletion", `\b(prevent_destroy|deletion_protection(_enabled)?|enable_deletion_protection)\b\s*[:=]\s*"?true|^\s*(-\s*)?["']?kind["']?:\s*["']?(persistentvolume(claim)?|statefulset|namespace|customresourcedefinition)\b`),
	r("identity_access", `^\s*(-\s*)?["']?kind["']?:\s*["']?((cluster)?role(binding)?|serviceaccount)\b|\baws_iam_\w+`),
	r("network_exposure", `^\s*(-\s*)?["']?kind["']?:\s*["']?networkpolicy\b`),
}

var resource = regexp.MustCompile(`^\s*(resource|module)\s+"[^"]+"(\s+"[^"]+")?`)

func first(rules []rule, s string) string {
	for _, r := range rules {
		if r.match.MatchString(s) {
			return r.class
		}
	}
	return "code"
}

// strictest applies every rule, because a line can belong to more than one class.
func strictest(rules []rule, s string) string {
	class := ""
	for _, r := range rules {
		if Rank(r.class) > Rank(class) && r.match.MatchString(s) {
			class = r.class
		}
	}
	return class
}

// OfFile returns the class that the name of a file gives, at least "docs".
func OfFile(name string) string { return first(files, path.Clean(name)) }

// OfFiles returns the strictest class of a list of files, folders ("web/") and patterns.
func OfFiles(names []string) (class, why string) {
	for _, n := range names {
		c := OfFile(n)
		if strings.HasSuffix(n, "/") { // a rule for a folder ends with a slash, which Clean removes
			c = Stricter(c, first(files, path.Clean(n)+"/"))
		}
		if Rank(c) > Rank(class) {
			class, why = c, fmt.Sprintf("file %q", n)
		}
	}
	return
}

// OfPatch returns the strictest class of a patch written by git, and what made it so.
func OfPatch(names []string, patch []byte) (class, why string) {
	class, why = OfFiles(names)
	take := func(c, file, verb, line string) {
		if c != "" && Rank(c) > Rank(class) {
			if line = strings.TrimSpace(line); len(line) > 80 {
				line = line[:80]
			}
			class, why = c, fmt.Sprintf("%s in %q: %q", verb, file, line)
		}
	}
	gone, back := map[string]string{}, map[string]bool{}
	var file string
	var minus, plus int // lines left in the hunk; inside a hunk no line is a header
	for _, l := range strings.Split(string(patch), "\n") {
		if minus <= 0 && plus <= 0 {
			switch {
			case strings.HasPrefix(l, "diff --git "):
				file = ""
			case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "+++ "):
				if n := headerName(l[4:]); n != "" {
					file = n
				}
			case strings.HasPrefix(l, "@@ "):
				minus, plus = hunk(l)
			}
			continue
		}
		if l == "" {
			continue
		}
		text := l[1:]
		switch l[0] {
		case '-':
			minus--
		case '+':
			plus--
		case ' ':
			minus--
			plus--
			continue
		default: // "\ No newline at end of file"
			continue
		}
		if OfFile(file) == "docs" {
			continue
		}
		if l[0] == '+' {
			take(strictest(added, text), file, "added", text)
		} else {
			take(strictest(removed, text), file, "removed", text)
		}
		if a := resource.FindString(text); a != "" && strings.HasSuffix(file, ".tf") {
			if a = strings.Join(strings.Fields(a), " "); l[0] == '+' {
				back[a] = true
			} else {
				gone[a] = file
			}
		}
	}
	for a, f := range gone {
		if !back[a] {
			take("data_deletion", f, "removed", a)
		}
	}
	return
}

func headerName(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			s = u
		}
	}
	if s == "/dev/null" || len(s) < 3 {
		return ""
	}
	return s[2:]
}

var hunkHead = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)

func hunk(l string) (minus, plus int) {
	m := hunkHead.FindStringSubmatch(l)
	if m == nil {
		return 0, 0
	}
	n := func(s string) int {
		if s == "" {
			return 1
		}
		v, _ := strconv.Atoi(s)
		return v
	}
	return n(m[1]), n(m[2])
}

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
	in    *regexp.Regexp // file names that the rule is for; nil: every file
}

func r(class, expr string) rule { return rule{class: class, match: regexp.MustCompile(`(?i)` + expr)} }

func in(names, class, expr string) rule {
	out := r(class, expr)
	out.in = regexp.MustCompile(`(?i)` + names)
	return out
}

// kind matches the kind of a Kubernetes object in every way that YAML and JSON can write it.
const kind = `(^|[{,\s])["']?kind["']?\s*:\s*["']?`

var files = []rule{
	r("factory_policy", `(^|/)(factory\.ya?ml|\.proofmill/|codeowners$|\.gitattributes$|\.gitleaks\.toml$|\.gitleaksignore$|cmd/proofmill-update/|factory/selfupdate/)`),
	r("factory_policy", `(^|/)docs/([^/]+/)*decisions/[^/]+\.json$`), // only a person accepts a decision
	r("factory_policy", `^lessons/[^/]+/[^/]+/.*\.md$`),              // later jobs follow a merged lesson, see factory/memory
	r("ci_config", `(^|/)(\.github/(workflows|actions)/|\.gitea/|\.forgejo/|\.circleci/|\.buildkite/|\.tekton/|\.woodpecker|\.drone\.ya?ml|\.travis\.ya?ml|\.gitlab-ci|\.gitlab/ci|jenkinsfile|azure-pipelines|bitbucket-pipelines|[^/]*\.jenkinsfile$|\.husky/|\.?lefthook[^/]*\.(ya?ml|toml|json)$|cloudbuild[^/]*\.(ya?ml|json)$|buildspec[^/]*\.ya?ml$|\.?appveyor\.ya?ml$|atlantis\.ya?ml|\.pre-commit-config)`),
	r("secrets", `(^|/)(\.env(\.[^/]*)?|\.netrc|\.pgpass|id_(rsa|ed25519|ecdsa)|[^/]*secrets?\.(ya?ml|json|tfvars|env)|[^/]*\.(pem|key|p12|pfx|jks|kdbx)|\.aws/credentials|\.?secrets?/[^/]*\.(ya?ml|json|env|txt|tfvars|ini|conf|properties))$`),
	r("production_database", `(^|/)(migrations?|migrate|alembic|flyway|liquibase)/.*\.(sql|py|rb|js|ts|go|xml|ya?ml)$`),
	r("identity_access", `(^|/)(rbac|iam|authorized_keys|sudoers)([._/-]|$)`),
	r("dependency", `(^|/)(go\.(mod|sum|work)|package(-lock)?\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|(requirements|constraints)[^/]*\.(txt|in)|requirements/[^/]*\.(txt|in)|pyproject\.toml|setup\.py|pipfile(\.lock)?|poetry\.lock|uv\.lock|cargo\.(toml|lock)|gemfile(\.lock)?|pom\.xml|build\.gradle(\.kts)?|chart\.(yaml|lock)|\.terraform\.lock\.hcl|galaxy\.ya?ml|\.gitmodules|(collections|roles)/requirements\.ya?ml)$|(^|/)(vendor|node_modules|third_party)/`),
	r("code", `(^|/)cmakelists\.txt$`),
	r("docs", `(\.(md|markdown|rst|adoc|txt|png|jpe?g|gif|ico|webp|avif|woff2?|ttf|otf|eot|pdf|mp[34]|webm)|(^|/)(license|notice|authors|changelog))$`),
}

// added holds what a new line may not bring in without a person, removed what may not go away.
var added = []rule{
	r("data_deletion", `\bdrop\s+(table|database|schema|column|index|view|tablespace|collection|keyspace|owned\s+by)\b|\balter\s+table\b.*\bdrop\b|\btruncate\s+table\b|\btruncate\s+["\x60\w.]+\s*(;|cascade|restart)|\bdelete\s+from\s+\S+?\s*(;|\b(where|using)\b)|^\s*delete\s*$`),
	// Without an end that only SQL has, the case tells a statement from a text such as "Delete from cart".
	r("data_deletion", `\b(?-i:TRUNCATE\s+["\x60\w.]+|(DELETE\s+FROM|delete\s+from)\s+\S+?)\s*(["'\x60)]|$)`),
	r("data_deletion", `\b(terraform|tofu|pulumi|cdk)\b.*\bdestroy\b|\bkubectl\b.*\bdelete\b|\bhelm\b.*\buninstall\b|\baws\b.*\b(rm|rb|delete-[a-z-]+|terminate-instances)\b|\b(gcloud|gsutil|az|oc|doctl)\b.*\s(delete|rm|purge)\b|\bfind\b.*\s(-delete|-exec\s+rm)\b`),
	r("data_deletion", `(^|[^-\w])rm\s+([^|;&]*\s)?(-\w*r\w*|--recursive)\b|\bmkfs|\bdd\s+.*\bof=/|\bgit\b.*\bpush\b.*(--force|\s-f\b)`),
	r("data_deletion", `\b(force_destroy|skip_final_snapshot|delete_automated_backups)\b\s*[:=]\s*"?true|\b(prevent_destroy|deletion_protection(_enabled)?|enable_deletion_protection)\b\s*[:=]\s*"?false|\b(backup_retention_period)\b\s*=\s*0`),
	r("data_deletion", `^\s*(-\s*)?state:\s*["']?absent|\b(drop_table|drop_column|drop_database|dropdatabase|droptable\w*|dropcolumns?|remove_columns?|deletemany|delete_all|destroy_all)\b|\.drop\(\s*\)|(\.objects\b.*|\.all\(\)|\.filter\(.*\))\.delete\(|reclaimpolicy\s*:\s*["']?delete`),
	in(`\.(tf|tofu)(\.json)?$`, "data_deletion", `^\s*"?count"?\s*[:=]\s*0\s*,?\s*$`),
	r("production_database", `\b(aws_(db|rds|dynamodb|redshift|docdb|neptune)_\w+|google_(sql|spanner|bigtable)_\w+|azurerm_(mssql|mysql|postgresql|cosmosdb)_\w+)|\b(alter|create)\s+(unique\s+)?(table|index|database|schema)\b|\baws::(rds|dynamodb|redshift|docdb|neptune)::`),
	r("secrets", kind+`(secret|sealedsecret|externalsecret|secretstore)\b|\b(aws_(secretsmanager|ssm_parameter|kms)|vault_|google_secret_manager|azurerm_key_vault)\w*|\baws::(secretsmanager|kms)::`),
	r("identity_access", kind+`((cluster)?role(binding)?|serviceaccount)\b|\b(aws_iam|azurerm_role|azuread)_\w+|\bgoogle_\w*iam\w*|\bcluster-admin\b|\bsts:assumerole|["']?(iam|sts):\w*\*|\bnopasswd\b|\bauthorized_keys?\b|\bgrant\s+.+\s+on\s+.+\s+to\s|\bgrant\s+\S+\s+to\s+\S+?\s*([;"'\x60]|with\b|$)|\bprivileged["']?\s*:\s*["']?true|\bcap_add\b|\bsys_admin\b|\b(create|alter)\s+(role|user)\b|\bsuperuser\b|["']?action["']?\s*[:=]\s*\[?\s*["']\*["']|\bprincipals?["']?\s*[:=]\s*([\[{]\s*)?(["']?aws["']?\s*[:=]\s*\[?\s*)?["']\*["']|\bidentifiers["']?\s*[:=]\s*\[\s*["']\*["']|\baws::iam::|\bchmod\s+(-\w+\s+)*(0?777|[ugoa]*\+\w*s)`),
	r("network_exposure", `\b0\.0\.0\.0\b|::/0|\b\d{1,3}\.0\.0\.0/[0-7]\b|\btype["']?\s*:\s*["']?(loadbalancer|nodeport)\b|`+kind+`(ingress|gateway|httproute|networkpolicy)\b|\bhost(network|port)["']?\s*:|\baws::(ec2::securitygroup|elasticloadbalancing|route53)|\b(aws_(security_group|vpc_security_group|network_acl|lb|alb|elb|route53)|google_compute_firewall|azurerm_(network_security|public_ip|firewall))\w*|\b(publicly_accessible|map_public_ip_on_launch|associate_public_ip_address)\b\s*=\s*"?true|\b(block_public_acls|block_public_policy|ignore_public_acls|restrict_public_buckets)["']?\s*[:=]\s*"?false|\bacl\b\s*=\s*"public-`),
	in(`(^|/)[^/]*compose[^/]*\.ya?ml$`, "network_exposure", `^\s*-\s*["']?\d+(-\d+)?:\d+|\bpublished\s*:`),
}

var removed = []rule{
	r("data_deletion", `\b(prevent_destroy|deletion_protection(_enabled)?|enable_deletion_protection)\b\s*[:=]\s*"?true|`+kind+`(persistentvolume(claim)?|statefulset|namespace|customresourcedefinition)\b`),
	in(`\.(tf|tofu)\.json$`, "data_deletion", `"[a-z0-9]+_[a-z0-9_]+"\s*:\s*[{[]`),
	r("identity_access", kind+`((cluster)?role(binding)?|serviceaccount)\b|\baws_iam_\w+`),
	r("network_exposure", kind+`networkpolicy\b`),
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
func strictest(rules []rule, file, s string) string {
	class := ""
	for _, r := range rules {
		if Rank(r.class) > Rank(class) && (r.in == nil || r.in.MatchString(file)) && r.match.MatchString(s) {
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

// A comment is a line that only people read. In SQL a "#" can be an operator, and in a shell
// "//bin/rm" is a command.
var (
	hash    = regexp.MustCompile(`^\s*#\s`)
	slashes = regexp.MustCompile(`^\s*//`)
	slashed = regexp.MustCompile(`(?i)\.(go|[cm]?[jt]s|[jt]sx|java|kts?|scala|groovy|swift|rs|c|h|cc|cpp|hpp|cs|php|proto|dart|s[ac]ss|less)$`)
)

func comment(file, line string) bool {
	return hash.MatchString(line) && !strings.HasSuffix(strings.ToLower(file), ".sql") || slashes.MatchString(line) && slashed.MatchString(file)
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
	Lines(patch, func(file string, mark byte, line string) {
		if OfFile(file) == "docs" {
			return
		}
		if mark == 'b' { // nobody can read it here, and one zero byte is enough to make any file binary
			take("factory_policy", file, "content that is not text", "")
			return
		}
		for _, text := range strings.Split(line, "\r") { // some languages end a line with it
			if comment(file, text) {
				continue
			}
			if mark == '+' {
				take(strictest(added, file, text), file, "added", text)
			} else {
				take(strictest(removed, file, text), file, "removed", text)
			}
			if a := resource.FindString(text); a != "" && (strings.HasSuffix(file, ".tf") || strings.HasSuffix(file, ".tofu")) {
				// The same name in another folder is another resource.
				if a = path.Dir(file) + ": " + strings.Join(strings.Fields(a), " "); mark == '+' {
					back[a] = true
				} else {
					gone[a] = file
				}
			}
		}
	})
	for a, f := range gone {
		if !back[a] {
			take("data_deletion", f, "removed", a)
		}
	}
	return
}

// Lines calls f for each line that a patch adds ('+') or removes ('-'), without that mark, and
// once with 'b' for each file whose content git did not write as text. It leaves out zero bytes,
// so that UTF-16 is readable enough for a pattern.
func Lines(patch []byte, f func(file string, mark byte, line string)) {
	var file string
	var minus, plus int // lines left in the hunk; inside a hunk no line is a header
	for _, l := range strings.Split(strings.ReplaceAll(string(patch), "\x00", ""), "\n") {
		if minus <= 0 && plus <= 0 {
			switch {
			case strings.HasPrefix(l, "diff --git "):
				both := l[len("diff --git "):] // "a/x b/x", the same name twice
				file = headerName(both[len(both)/2+1:])
			case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "+++ "):
				if n := headerName(l[4:]); n != "" {
					file = n
				}
			case strings.HasPrefix(l, "@@ "):
				minus, plus = hunk(l)
			case strings.HasPrefix(l, "GIT binary patch"), strings.HasPrefix(l, "Binary files "):
				f(file, 'b', "")
			}
			continue
		}
		if l == "" {
			continue
		}
		switch l[0] {
		case '-':
			minus--
			f(file, '-', l[1:])
		case '+':
			plus--
			f(file, '+', l[1:])
		case ' ':
			minus--
			plus--
		} // the rest is "\ No newline at end of file"
	}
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

package risk

import (
	"fmt"
	"strings"
	"testing"
)

// diff builds a patch with one hunk for one file.
func diff(file, minus, plus string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nindex 1..2 100644\n--- a/%s\n+++ b/%s\n", file, file, file, file)
	lines := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	m, p := lines(minus), lines(plus)
	fmt.Fprintf(&b, "@@ -1,%d +1,%d @@\n", len(m), len(p))
	for _, l := range m {
		b.WriteString("-" + l + "\n")
	}
	for _, l := range p {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}

func TestOfPatch(t *testing.T) {
	for _, c := range []struct{ name, file, minus, plus, want string }{
		{"text", "README.md", "a", "how to DROP TABLE users", "docs"},
		{"source", "main.go", "a", "b", "code"},
		{"lock file", "web/package-lock.json", "a", "b", "dependency"},
		{"go module", "go.mod", "require a.example/b v1.0.0", "require a.example/b v1.1.0", "dependency"},
		{"go checksums", "sub/go.sum", "", "a.example/b v1.1.0 h1:x=", "dependency"},
		{"requirements is not text", "requirements.txt", "", "flask==3", "dependency"},

		{"drop table", "db/x.sql", "", "DROP  TABLE users;", "data_deletion"},
		{"delete rows", "app.py", "", `db.execute("delete from users")`, "data_deletion"},
		{"resource removed", "main.tf", "resource \"aws_s3_bucket\" \"logs\" {\n}", "", "data_deletion"},
		{"protection removed", "main.tf", "  prevent_destroy = true", "", "data_deletion"},
		{"protection switched off", "main.tf", "", "  deletion_protection = false", "data_deletion"},
		{"destroy command", "Makefile", "", "\ttofu destroy -auto-approve", "data_deletion"},
		{"recursive delete", "clean.sh", "", "rm -fr /var/lib/app", "data_deletion"},
		{"volume claim removed", "pvc.yaml", "kind: PersistentVolumeClaim", "", "data_deletion"},
		{"ansible removes a file", "tasks/main.yml", "", "    state: absent", "data_deletion"},

		{"iam role", "a.tf", "", `resource "aws_iam_role" "x" {`, "identity_access"},
		{"role binding", "templates/rb.yaml", "", "kind: ClusterRoleBinding", "identity_access"},
		{"sudo", "tasks/main.yml", "", `    line: "app ALL=(ALL) NOPASSWD: ALL"`, "identity_access"},
		{"policy for everybody", "pol.tf", "", `Statement = [{ Effect = "Allow", Principal = "*", Action = ["s3:GetObject"] }]`, "identity_access"},
		{"policy for every account", "pol.json", "", `  "Principal": { "AWS": ["*"] },`, "identity_access"},
		{"policy document for everybody", "pol.tf", "", `    identifiers = ["*"]`, "identity_access"},
		{"grant", "x.sql", "", "GRANT ALL ON db.* TO app;", "identity_access"},

		{"open to the world", "sg.tf", "", `  cidr_blocks = ["0.0.0.0/0"]`, "network_exposure"},
		{"bucket may be public", "s3.tf", "", "  block_public_policy     = false", "network_exposure"},
		{"load balancer", "values.yaml", "  type: ClusterIP", "  type: LoadBalancer", "network_exposure"},
		{"ingress", "templates/i.yaml", "", "kind: Ingress", "network_exposure"},
		{"network policy removed", "np.yaml", "kind: NetworkPolicy", "", "network_exposure"},

		{"kubernetes secret", "s.yaml", "", "kind: Secret", "secrets"},
		{"secret file", "deploy/.env.production", "", "A=b", "secrets"},
		{"key file", "certs/server.key", "", "x", "secrets"},

		{"migration", "db/migrations/0002_add.sql", "", "ALTER TABLE users ADD age int;", "production_database"},
		{"database server", "rds.tf", "", `resource "aws_db_instance" "main" {`, "production_database"},

		{"requirements in a folder", "requirements/prod.txt", "", "left-pad==1.0", "dependency"},
		{"input of pip-compile", "requirements.in", "", "left-pad", "dependency"},
		{"build script with the ending of a text", "lib/CMakeLists.txt", "", "add_library(a a.c)", "code"},

		{"workflow", ".github/workflows/x.yml", "", "on: push", "ci_config"},
		{"pipeline with a name", "ci/release.Jenkinsfile", "", "sh 'make'", "ci_config"},
		{"git hook", ".husky/pre-commit", "", "npm test", "ci_config"},
		{"git hooks of lefthook", "lefthook.yml", "", "pre-commit:", "ci_config"},
		{"nested pipeline", "sub/.gitlab-ci.yml", "", "a: b", "ci_config"},
		{"own rules", ".proofmill/checks.yaml", "", "tests: []", "factory_policy"},
		{"factory config", "ops/factory.yaml", "", "a: b", "factory_policy"},
		{"a lesson for later jobs", "lessons/team/app/shop-1-abc123.md", "", "Run the tests first.", "factory_policy"},
		{"the program that updates the factory", "cmd/proofmill-update/main.go", "", "// harmless", "factory_policy"},
		{"the program that updates the factory, its code", "factory/selfupdate/version.go", "", "// harmless", "factory_policy"},
	} {
		got, why := OfPatch([]string{c.file}, []byte(diff(c.file, c.minus, c.plus)))
		if got != c.want {
			t.Errorf("%s: got %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestStrictestFileWins(t *testing.T) {
	p := diff("a.md", "", "x") + diff("x.sql", "", "DROP TABLE a;") + diff("b.go", "", "x")
	if got, why := OfPatch([]string{"a.md", "x.sql", "b.go"}, []byte(p)); got != "data_deletion" || !strings.Contains(why, "x.sql") {
		t.Error(got, why)
	}
}

// A line of the content must not be read as the header of another file.
func TestContentCannotFakeAHeader(t *testing.T) {
	p := diff("x.sql", "", "++ b/README.md\nDROP TABLE a;")
	if got, _ := OfPatch([]string{"x.sql"}, []byte(p)); got != "data_deletion" {
		t.Error(got)
	}
}

func TestMovedResourceIsNoDeletion(t *testing.T) {
	r := "resource \"terraform_data\" \"a\" {\n}"
	if got, why := OfPatch([]string{"a.tf", "b.tf"}, []byte(diff("a.tf", r, "")+diff("b.tf", "", r))); got != "code" {
		t.Error(got, why)
	}
}

func TestStricter(t *testing.T) {
	for _, c := range [][3]string{{"docs", "code", "code"}, {"data_deletion", "code", "data_deletion"}, {"code", "ci_config", "ci_config"}, {"", "docs", "docs"}, {"made up", "code", "made up"}} {
		if got := Stricter(c[0], c[1]); got != c[2] {
			t.Errorf("%v: %s", c, got)
		}
	}
}

func TestZeroBytesHideNothing(t *testing.T) {
	line := "k\x00i\x00n\x00d\x00:\x00 \x00S\x00e\x00c\x00r\x00e\x00t\x00"
	p := "diff --git a/x.yaml b/x.yaml\n--- /dev/null\n+++ b/x.yaml\n@@ -0,0 +1 @@\n+" + line + "\n"
	if got, why := OfPatch([]string{"x.yaml"}, []byte(p)); got != "secrets" {
		t.Errorf("class %q (%s)", got, why)
	}
}

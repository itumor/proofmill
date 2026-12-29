package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/waittest"
)

// A cluster goes on making a pod after the client that asked for it is gone. This one makes
// everything after the job has deleted its things, or after a second when no job does that.
const slowCluster = `#!/bin/sh
cd "$CLUSTER"
shift 2
case "$1 $2" in
"get networkpolicy") echo '{"items":[]}' ;;
"create -f")
  names=$(tr ',{}' '\n' | sed -n 's/^"name":"\(proofmill-run-[^"]*\)".*/\1/p' | sort -u)
  (for i in 1 2 3 4 5 6 7 8 9 10; do [ -e deleted ] || sleep 0.1; done; for n in $names; do touch "objects/$n"; done; touch made) </dev/null >/dev/null 2>&1 &
  touch asked
  wait $! ;;
"delete pod"|"delete networkpolicy")
  rm -f "objects/$3"
  case "$2 $3" in networkpolicy*-proxy) touch deleted ;; esac ;; # the last one of a job
esac
`

func TestACancelledJobLeavesNoPod(t *testing.T) {
	bin, cluster := t.TempDir(), t.TempDir()
	os.Mkdir(filepath.Join(cluster, "objects"), 0o700)
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(slowCluster), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLUSTER", cluster)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c, err := newCore(ports.Env{Config: &config.Config{}, Data: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	c.set.Namespace = "jobs"
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := Kubernetes{c}.Run(ctx, ports.Run{Image: "x", Source: t.TempDir(), Command: []string{"true"}, Limits: contract.Limits{CPU: 1, MemoryMB: 64, TimeoutS: 60}})
		done <- err
	}()
	waittest.File(t, filepath.Join(cluster, "asked"))
	cancel()
	if err := <-done; err == nil {
		t.Error("a cancelled job ended well")
	}
	waittest.File(t, filepath.Join(cluster, "made"))
	left, err := os.ReadDir(filepath.Join(cluster, "objects"))
	if err != nil || len(left) != 0 {
		t.Error("left behind:", left, err)
	}
}

// cluster answers "get networkpolicy" and "get pod" with these texts.
func cluster(t *testing.T, policies, pod string) Kubernetes {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$3 $4\" in\n'get networkpolicy') cat <<'E'\n" + policies + "\nE\n;;\n'get pod') cat <<'E'\n" + pod + "\nE\n;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c, err := newCore(ports.Env{Config: &config.Config{}, Data: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return Kubernetes{c}
}

// Policies add up: a second one that lets the workers out would open what the sandbox closed.
func TestAnotherPolicyOpensTheWay(t *testing.T) {
	policy := func(selector, egress string) string {
		return `{"items":[{"metadata":{"name":"theirs"},"spec":{"podSelector":` + selector + `,"egress":` + egress + `}}]}`
	}
	for _, c := range []struct {
		what, list string
		refused    bool
	}{
		{"none", `{"items":[]}`, false},
		{"closes everything", policy(`{}`, `[]`), false},
		{"for other pods", policy(`{"matchLabels":{"app":"web"}}`, `[{}]`), false},
		{"for all pods", policy(`{}`, `[{}]`), true},
		{"for the workers", policy(`{"matchLabels":{"proofmill.sandbox":"1"}}`, `[{"to":[]}]`), true},
		{"by an expression", policy(`{"matchExpressions":[{"key":"app","operator":"DoesNotExist"}]}`, `[{}]`), true},
	} {
		err := cluster(t, c.list, "").Ready(t.Context(), "x")
		if refused := err != nil && strings.Contains(err.Error(), "theirs"); refused != c.refused || err != nil && !refused {
			t.Errorf("%s: %v", c.what, err)
		}
	}
	k := cluster(t, policy(`{}`, `[{}]`), "")
	_, err := k.Run(t.Context(), ports.Run{Image: "x", Source: t.TempDir(), Command: []string{"true"}, Limits: contract.Limits{CPU: 1, MemoryMB: 64, TimeoutS: 5}})
	if err == nil || !strings.Contains(err.Error(), "theirs") {
		t.Error("a worker starts:", err)
	}
}

func TestWhyAPodDidNotStart(t *testing.T) {
	k := cluster(t, "", `{"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes are available: 1 Insufficient memory."}]}}`)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := k.ready(ctx, "worker"); err == nil || !strings.Contains(err.Error(), "Insufficient memory") {
		t.Error("the reason is missing:", err)
	}
}

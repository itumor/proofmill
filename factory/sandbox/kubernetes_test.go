package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/waittest"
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

// The time runs out while kubectl works, which is where a busy cluster spends most of it.
func TestWhyAPodDidNotStart(t *testing.T) {
	k := cluster(t, "", "")
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	again := filepath.Join(dir, "again")
	if err := syscall.Mkfifo(again, 0o600); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
cd "$ASKED"
if mkdir once 2>/dev/null; then
  echo '{"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes are available: 1 Insufficient memory."}]}}'
else
  echo > again
  exec sleep 60
fi
`
	if err := os.WriteFile(kubectl, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASKED", dir)
	ctx, cancel := context.WithCancel(waittest.Context(t))
	defer cancel()
	go func() {
		_, _ = os.ReadFile(again) // returns once the second kubectl runs
		cancel()
	}()
	if _, err := k.ready(ctx, "worker"); err == nil || !strings.Contains(err.Error(), "did not start in time: 0/1 nodes are available: 1 Insufficient memory") {
		t.Error("the reason is missing:", err)
	}
}

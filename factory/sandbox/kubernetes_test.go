package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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

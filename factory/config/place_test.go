package config

import (
	"strings"
	"testing"
)

// The schema library names a wrong place for a wrong name, so no place at all is better.
func TestAWrongStatusNameHasNoWrongPlace(t *testing.T) {
	for range 50 { // it checks the parts of the file in any order
		_, err := load(t, `version: 1
connections:
  gt: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_TEST_TOKEN" }
routes:
  - from: { connection: gt }
    to: { connection: gt, repos: [a/b], order: [a/b] }
limits: { parallel: 2, usd_per_run: 1 }
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
  intake: { on: true, statuses: { gt: { tdo: x } } }
`)
		if err == nil || !strings.Contains(err.Error(), "'tdo'") || !strings.Contains(err.Error(), "'todo'") || strings.Contains(err.Error(), "at '/") {
			t.Fatal(err)
		}
	}
}

package sandbox

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
)

func TestUsageNamesTheEffort(t *testing.T) {
	for _, x := range []struct{ modelRole, want string }{
		{"", `"effort":"high"`},
		{"docs", `"effort":"low"`}, // the plan names a profile
		{"plain", ""},
	} {
		path := filepath.Join(t.TempDir(), "audit.jsonl")
		log, err := audit.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx, done := audit.Watch(t.Context(), log, "test", "J", 5, 5)
		cmd := exec.Command("sh", "-c", `read config; echo '{"type":"ready"}'; echo '{"type":"usage","usd":2,"measured":true,"model":"one/large"}'; echo '{"type":"end"}'`)
		way := &proxy.Config{Model: &proxy.Upstream{Model: "one/large", Price: proxy.Price{Input: 1, Output: 1}, LimitUSD: 5}}
		c := &core{spent: map[string]float64{}, cfg: &config.Config{Efforts: map[string]string{"writer": "high", "docs": "low"}}}
		s, err := c.start(ctx, cmd, way, ports.Run{Role: "writer", ModelRole: x.modelRole}, func(why error) { t.Error(why) })
		if err != nil {
			t.Fatal(err)
		}
		s.end(func() {})
		done()
		records, err := audit.Read(path)
		if err != nil || len(records) != 1 {
			t.Fatal(records, err)
		}
		got := string(records[0].Detail)
		if x.want == "" && strings.Contains(got, "effort") || !strings.Contains(got, x.want) || !strings.Contains(got, `"model":"one/large"`) {
			t.Errorf("%+v: %s", x, got)
		}
	}
}

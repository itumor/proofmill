package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/quota"
)

func TestTheLimitsThatTheProxySawAreKept(t *testing.T) {
	c := &core{data: t.TempDir(), spent: map[string]float64{}}
	at := time.Now().UTC().Format(time.RFC3339)
	stopped := false
	c.watch("J", strings.NewReader(`{"type":"ready"}`+"\n"+
		`{"type":"quota","quota":[{"provider":"openai/m","window":"tokens","api_key":true,"used":0.25,"seen":"`+at+`"},{"provider":"openai/m","window":"requests","used":9,"seen":"`+at+`"}]}`+"\n"+`{"type":"end"}`),
		0, make(chan struct{}), func(error) { stopped = true }, func(string, contract.Usage) error { return nil }, func() {})
	got, err := quota.Newest(c.data, time.Now())
	if err != nil || stopped || len(got) != 1 || got[0].Percent() != 25 || !got[0].Key {
		t.Error(err, stopped, got)
	}
}

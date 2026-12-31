package cli

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/gates/autonomy"
)

func TestTheQueueNamesTheFileAndTheLine(t *testing.T) {
	q := queueing(t)
	add := func(job, id, place string) {
		t.Helper()
		q.add("autonomy.opened", job, autonomy.Opened{Key: autonomy.Key{Route: q.route(), Class: "data_deletion"}, Level: "propose", Repo: "a/one", ID: id,
			Head: "abc", Green: true, Server: autonomy.Server(q.config, q.config.Routes[0]), Place: place})
		q.add("job.opened", job, map[string]any{})
	}
	add("shop-1", "1", "factory/x.go line 12")
	add("shop-2", "2", "")
	add("shop-3", "3", "x\u202e\u001b[2J.go")
	got, err := q.run("autonomy", "--queue")
	want := `a/one on forge
  1  shop-1  request 1  waits: class "data_deletion" always needs a person: factory/x.go line 12
  2  shop-2  request 2  waits: class "data_deletion" always needs a person
`
	if err != nil || !strings.HasPrefix(got, want) || strings.ContainsAny(got, "\u202e\u001b") {
		t.Errorf("%v, got:\n%s\nwant:\n%s", err, got, want)
	}
}

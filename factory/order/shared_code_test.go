package order

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/scheduler"
)

func TestSharedCodeCountsForTheOrder(t *testing.T) {
	shared := []any{"cli.go", "page.html", "Makefile", "api/*", "schema.json", "go.sum", "SET.YAML"}
	c := settings(4)
	c.Features = map[string]config.Feature{"scheduler": {Settings: map[string]any{"shared": shared}}}
	for file, code := range map[string]bool{
		"cli.go": true, "page.html": true, "Makefile": true, "api/h.go": true,
		"schema.json": false, "go.sum": false, "SET.YAML": false, "api/s.json": false, "README.md": false,
		"other.json": true, // not on the list, so it holds as in the scheduler
	} {
		t.Run(file, func(t *testing.T) {
			s := new(story).plan(1, file+" a.go").plan(2, file+" b.go")
			o, err := Make(s.recs, c, s.now())
			if err != nil {
				t.Fatal(err)
			}
			if code {
				next(t, o, 1)
				says(t, o, "a-app-2 waits for a-app-1: both change "+file+" (files)")
			} else {
				next(t, o, 1, 2)
			}

			s.works(1).works(2).opened(1).opened(2).ends(1, "merged").conflict(2, file)
			p, err := Look(s.recs, c, s.now())
			if err != nil {
				t.Fatal(err)
			}
			if p.Conflicts != 1 || (p.Avoided == 1) != code {
				t.Errorf("avoided %d of %d conflicts\n%s", p.Avoided, p.Conflicts, p)
			}

			area := []string{"a/app:" + file}
			if held, err := scheduler.Overlap(shared, area, area); err != nil || held != (file == "other.json") {
				t.Errorf("the lease of the scheduler says %v, %v", held, err)
			}
		})
	}
}

func TestReasonNamesEveryFile(t *testing.T) {
	for _, wide := range []string{"pkg/", "pkg/*.go"} {
		for _, plans := range [][2]string{{"pkg/a.go pkg/b.go", wide}, {wide, "pkg/a.go pkg/b.go"}} {
			o := new(story).plan(1, plans[0]).works(1).plan(2, plans[1]).order(t, 4)
			says(t, o, "a-app-2 waits for a-app-1: both change pkg/a.go and pkg/b.go (files)")
		}
	}
}

package trace

import (
	"fmt"
	"strings"
	"testing"
)

func texts(steps []Step) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.Text)
	}
	return strings.Join(out, "|")
}

// The live file goes with the run. Who listened to it still gets its steps, and only its own.
func TestListen(t *testing.T) {
	data := t.TempDir()
	ctx, _, _ := watched(t, data, 0, "only-we-"+"know-this-1")
	first, steps := Listen(ctx, "writer")
	w := Begin(first, "writer")
	for i := range maxSteps {
		w.Step(fmt.Sprint("reads ", i))
	}
	w.Step("says: only-we-" + "know-this-1")
	w.Step("says: one\ntwo\u202e")
	w.End()
	w.End()
	if _, ok := Now(data, "SHOP-1"); ok {
		t.Error("the live file is still there")
	}
	got := steps()
	if text := texts(got); len(got) != maxSteps || !strings.HasPrefix(text, "reads 2|") || !strings.HasSuffix(text, "]|says: one two") ||
		!strings.Contains(text, "[withheld: it contains a ") || strings.Contains(text, "only-we") {
		t.Errorf("%q", text)
	}

	second, none := Listen(ctx, "writer")
	if got := none(); len(got) != 0 {
		t.Error("a run that did not start has steps of an earlier one:", got)
	}
	r := Begin(second, "reviewer")
	r.Step("reads the change")
	r.End()
	if got := none(); len(got) != 0 {
		t.Error("the steps of another role:", got)
	}
	if len(steps()) != maxSteps {
		t.Error("a later run changed the steps of the first one")
	}

	alone, nobody := Listen(t.Context(), "writer") // a job that is not watched
	w = Begin(alone, "writer")
	w.Step("reads x")
	w.End()
	if got := nobody(); len(got) != 0 {
		t.Error(got)
	}
}

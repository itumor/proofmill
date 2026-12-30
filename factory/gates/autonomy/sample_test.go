package autonomy

import (
	"errors"
	"strings"
	"testing"
)

func (w *world) judge(job, answer, kind string) error {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	return Judge(recs, w.record, job, Judged{Answer: answer, Kind: kind})
}

func (w *world) pick(job string) {
	w.t.Helper()
	if err := w.record("sample.picked", job, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) state() State {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	return Replay(recs, false)
}

func TestSampleWrongLocks(t *testing.T) {
	t.Parallel()
	t.Run("a class that was unlocked", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		key := Key{RouteID(w.conf, w.route), "code"}
		first, second := w.open("code", good, safe), w.open("code", good, safe)
		if !w.merges(first) || !w.merges(second) {
			t.Fatal("control: an unlocked class does not merge")
		}
		w.pick("J-" + first)
		w.pick("J-" + second)
		before := w.state().Trust[key]
		if err := w.judge("J-"+first, Right, ""); err != nil {
			t.Fatal(err)
		}
		if got := w.state().Trust[key]; got != before {
			t.Errorf("right changed the trust from %+v to %+v", before, got)
		}
		if err := w.judge("J-"+second, Wrong, "incomplete"); err != nil {
			t.Fatal(err)
		}
		if got := w.state().Trust[key]; got.Unlocked() || got.Streak != 0 || !got.Practised {
			t.Errorf("after wrong: %+v", got)
		}
		if w.merges(w.open("code", good, safe)) {
			t.Error("the class still merges after wrong")
		}
		w.agree(Needed)
		if !w.merges(w.open("code", good, safe)) {
			t.Error("the class cannot earn its trust again")
		}
	})

	t.Run("a project that merges at once", func(t *testing.T) {
		t.Parallel()
		w := atOnce(t)
		first, second := w.ready(safe), ""
		if !w.merges(first) {
			t.Fatal("control:", w.held())
		}
		if err := w.record("autonomy.main", "J-"+first, event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: first, CI: "passed"}); err != nil {
			t.Fatal(err)
		}
		if second = w.ready(safe); !w.merges(second) {
			t.Fatal("control:", w.held())
		}
		if err := w.record("autonomy.main", "J-"+second, event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: second, CI: "passed"}); err != nil {
			t.Fatal(err)
		}
		w.pick("J-" + first)
		w.pick("J-" + second)
		if err := w.judge("J-"+first, Right, ""); err != nil {
			t.Fatal(err)
		}
		if off := w.state().Locked(w.conf, w.route); off != nil {
			t.Fatal("right locked the project:", off.Why)
		}
		if err := w.judge("J-"+second, Wrong, "security"); err != nil {
			t.Fatal(err)
		}
		if off := w.state().Locked(w.conf, w.route); off == nil || !strings.Contains(off.Why, "J-"+second) {
			t.Fatalf("wrong did not lock the project: %+v", off)
		}
		if w.merges(w.ready(safe)) {
			t.Error("the project still merges after wrong")
		}
	})

	t.Run("a change that was taken back already", func(t *testing.T) {
		t.Parallel()
		w := atOnce(t)
		id := w.ready(safe)
		if !w.merges(id) {
			t.Fatal("control:", w.held())
		}
		w.pick("J-" + id)
		recs, _ := w.log.Records()
		if err := Revert(recs, w.record, "J-"+id, false); err != nil {
			t.Fatal(err)
		}
		off := w.state().Locked(w.conf, w.route)
		if off == nil {
			t.Fatal("control: a revert does not lock the project")
		}
		if err := w.record("autonomy.on", "", off); err != nil {
			t.Fatal(err)
		}
		if w.state().Locked(w.conf, w.route) != nil {
			t.Fatal("control: an admin cannot turn it on again")
		}
		if err := w.judge("J-"+id, Wrong, "other"); err != nil {
			t.Fatal(err)
		}
		if off := w.state().Locked(w.conf, w.route); off != nil {
			t.Error("the answer undid what the admin decided:", off.Why)
		}
	})

	t.Run("wrong does the same as a revert", func(t *testing.T) {
		t.Parallel()
		for _, level := range []string{"auto", "auto_now"} {
			var got [2]State
			for i := range got {
				w := newWorld(t, level)
				w.agree(3)
				if i == 0 {
					w.pick("J-2")
					if err := w.judge("J-2", Wrong, "other"); err != nil {
						t.Fatal(err)
					}
				} else {
					recs, _ := w.log.Records()
					if err := Revert(recs, w.record, "J-2", false); err != nil {
						t.Fatal(err)
					}
				}
				got[i] = w.state()
			}
			for key, a := range got[0].Trust {
				if b := got[1].Trust[key]; a.Streak != b.Streak || a.Practised != b.Practised {
					t.Errorf("%s: %+v after wrong, %+v after a revert", level, a, b)
				}
			}
			if a, b := got[0].Off, got[1].Off; len(a) != len(b) || (level == "auto_now") != (len(a) == 1) {
				t.Errorf("%s: %+v after wrong, %+v after a revert", level, a, b)
			}
		}
	})

	t.Run("refused answers write nothing", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "auto")
		w.pick("J-1")
		for _, a := range [][2]string{{"", ""}, {"maybe", ""}, {Wrong, ""}, {Wrong, "no such kind"}, {Right, "security"}} {
			if err := w.judge("J-1", a[0], a[1]); !errors.Is(err, ErrAnswer) {
				t.Errorf("%q: %v", a, err)
			}
		}
		if err := w.judge("J-2", Right, ""); err == nil || !strings.Contains(err.Error(), "not picked") {
			t.Error("a job that is not picked:", err)
		}
		if recs, _ := w.log.Records(); len(recs) != 1 {
			t.Errorf("%d records", len(recs))
		}
		if err := w.judge("J-1", Right, ""); err != nil {
			t.Fatal("control:", err)
		}
		if err := w.judge("J-1", Wrong, "other"); err == nil || !strings.Contains(err.Error(), "already") {
			t.Error("a second answer:", err)
		}
	})
}

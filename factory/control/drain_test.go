package control

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

func TestADrainIsNoStop(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DrainKeeper(log, dir, "otto", time.Hour); !errors.Is(err, ErrNoKeeper) {
		t.Error("without a run:", err)
	}
	if _, err := os.Stat(drainFile(dir)); err == nil {
		t.Error("an order without a run is stored")
	}
	if recs, _ := log.Records(); len(recs) != 0 {
		t.Errorf("an order without a run is in the log: %+v", recs)
	}

	k, err := Keep(dir, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if Draining(dir) != nil {
		t.Error("a new run is drained")
	}
	first, err := DrainKeeper(log, dir, "otto", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if d := Draining(dir); d == nil || d.By != "otto" || !d.Until.Equal(first.Until) || d.Until.Sub(d.At) != time.Hour {
		t.Errorf("%+v", d)
	}
	if Check(dir) != nil || Stopped(dir) != nil {
		t.Error("a drain stops the factory")
	}
	if err := k.Say(func(w *Watch) { w.Working = true }); err != nil || Draining(dir) == nil {
		t.Error("the order is lost when the run says something about itself:", err)
	}

	// A second order can only make the time shorter.
	if d, err := DrainKeeper(log, dir, "rita", 2*time.Hour); err != nil || !d.Until.Equal(first.Until) || d.By != "otto" {
		t.Errorf("a longer time: %+v, %v", d, err)
	}
	if d, err := DrainKeeper(log, dir, "rita", time.Minute); err != nil || !d.Until.Before(first.Until) || !Draining(dir).Until.Equal(d.Until) {
		t.Errorf("a shorter time: %+v, %v", d, err)
	}
	if _, err := DrainKeeper(log, dir, "rita", 0); err == nil {
		t.Error("a drain without time")
	}
	recs, _ := log.Records()
	if len(recs) != 3 || recs[0].Action != "factory.draining" || recs[0].Actor != "otto" {
		t.Errorf("%+v", recs)
	}

	order, err := os.ReadFile(drainFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if k, err = Keep(dir, "ann"); err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if _, err := os.Stat(drainFile(dir)); err == nil || Draining(dir) != nil {
		t.Error("the next run finds the old order")
	}
	if err := os.WriteFile(drainFile(dir), order, 0o600); err != nil { // the command was slower than the change of the runs
		t.Fatal(err)
	}
	if Draining(dir) != nil {
		t.Error("an order for the run before counts for this one")
	}
}

// Whoever drains a run wants its end, so the factory is not dead at once. It is when no run follows.
func TestADrainedFactoryIsAliveForAWhile(t *testing.T) {
	data := t.TempDir()
	keep := func() *Keeper {
		t.Helper()
		k, err := Keep(data, "otto")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if err := keep().Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(data); err == nil {
		t.Error("control: a run that ended by itself left a sign")
	}
	k := keep()
	if _, err := DrainKeeper(audit.Discard(), data, "otto", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if why, err := Alive(data); err != nil {
		t.Error("after the drain:", err, why)
	}
	if Watching(data) != nil || Draining(data) != nil {
		t.Error("somebody still seems to keep the factory running")
	}
	if err := replace(watchFile(data), Watch{Sign: time.Now().Add(-2 * signLasts)}); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(data); err == nil {
		t.Error("no run followed, and nobody notices")
	}
	if !Drained(data) {
		t.Error("nobody knows any more that the last run was drained")
	}
	k = keep()
	if Drained(data) {
		t.Error("a new run counts as drained")
	}
	defer k.Close()
	if Draining(data) != nil {
		t.Error("the next run is drained too")
	}
}

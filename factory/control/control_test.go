package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/fulldisk"
)

func TestStopHoldsUntilAStart(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	if Check(dir) != nil {
		t.Fatal("a new folder is stopped")
	}
	if err := errors.Join(Halt(log, dir, "otto", false), Halt(log, dir, "rita", true)); err != nil {
		t.Fatal(err)
	}
	if o := Stopped(dir); o == nil || o.By != "otto" || !o.Now {
		t.Errorf("%+v", o)
	}
	if err := Release(log, dir, "rita"); err != nil || Check(dir) != nil {
		t.Error("it does not start again:", err)
	}
	recs, _ := log.Records()
	if len(recs) != 3 || recs[2].Action != "factory.started" || recs[2].Actor != "rita" {
		t.Errorf("%+v", recs)
	}
	os.WriteFile(filepath.Join(dir, "stopped.json"), []byte("{"), 0o600)
	if Check(dir) == nil {
		t.Error("a broken order does not count")
	}
}

// Somebody stops the factory because the disk is full. The order must hold although nothing can be written.
func TestStopOnAFullDisk(t *testing.T) {
	if !fulldisk.Alone(t) {
		return
	}
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	fulldisk.During(t, 0, func() { err = Halt(log, dir, "otto", true) })
	if Check(dir) == nil {
		t.Error("the factory goes on:", err)
	}
	if err == nil || !strings.Contains(err.Error(), "the running jobs go on") {
		t.Error("nobody hears that running jobs do not end:", err)
	}
	if err := Halt(log, dir, "otto", true); err != nil || Stopped(dir).By != "otto" {
		t.Errorf("a second order, with room again: %v, %+v", err, Stopped(dir))
	}
}

func TestOneKeeper(t *testing.T) {
	dir := t.TempDir()
	if Watching(dir) != nil {
		t.Error("nobody keeps it running")
	}
	k, err := Keep(dir, "otto")
	if err != nil {
		t.Fatal(err)
	}
	k.Say(func(w *Watch) { w.Working = true })
	if w := Watching(dir); w == nil || !w.Working || w.By != "otto" || w.Since.IsZero() {
		t.Errorf("%+v", w)
	}
	if _, err := Keep(dir, "rita"); !errors.Is(err, ErrKept) {
		t.Error("two keepers:", err)
	}
	k.lock.Close() // as when the process is killed: the file stays
	if Watching(dir) != nil {
		t.Error("a killed process still counts")
	}
}

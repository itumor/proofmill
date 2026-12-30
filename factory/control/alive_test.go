package control

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The panel loads a page again when this value changes, and the sign changes every minute.
func TestWatchingLeavesOutTheSign(t *testing.T) {
	dir := t.TempDir()
	k, err := Keep(dir, "otto")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(dir); err == nil {
		t.Error("the start of a keeper counts as a sign of life")
	}
	before := Watching(dir)
	if err := k.Sign(); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(dir); err != nil {
		t.Error("control: no sign was stored:", err)
	}
	if after := Watching(dir); before == nil || !reflect.DeepEqual(before, after) {
		t.Errorf("%+v became %+v", before, after)
	}
	if err := k.Say(func(w *Watch) { w.Working = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(dir); err != nil {
		t.Error("other news of the keeper take the sign away:", err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(dir); err == nil {
		t.Error("a keeper that ended is alive")
	}
}

// Another page of the panel can hold the lock at the same moment. A single run is no keeper then either.
func TestTheSignOfASingleRunIsNoKeeper(t *testing.T) {
	dir := t.TempDir()
	if err := Sign(dir); err != nil {
		t.Fatal(err)
	}
	f, err := hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if w := Watching(dir); w != nil {
		t.Errorf("%+v", w)
	}
}

func TestAliveKnowsTheAge(t *testing.T) {
	for _, tt := range []struct {
		age  time.Duration
		want string // of the reason; empty: alive
	}{{0, ""}, {9 * time.Minute, ""}, {11 * time.Minute, "11m0s ago"}, {-time.Minute, ""}, {-time.Hour, "from the future"}} {
		dir := t.TempDir()
		if err := replace(watchFile(dir), Watch{Sign: time.Now().Add(-tt.age)}); err != nil {
			t.Fatal(err)
		}
		if _, err := Alive(dir); tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s old: %v, want %q", tt.age, err, tt.want)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "watch.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Alive(dir); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Error("a broken file:", err)
	}
}

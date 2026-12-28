package larder

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	in := &Pantry{Items: []Item{{Name: "flour", Qty: 2, Unit: "kg", Expires: "2030-01-01"}}}
	if err := in.Save(path); err != nil {
		t.Fatal(err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0] != in.Items[0] {
		t.Fatalf("got %+v", out.Items)
	}
}

func TestLoadMissingFile(t *testing.T) {
	p, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || len(p.Items) != 0 {
		t.Fatalf("got %+v, %v", p, err)
	}
}

func TestLoadBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("broken file accepted")
	}
}

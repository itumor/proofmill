package larder

import (
	"errors"
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse(DateLayout, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestAddMerges(t *testing.T) {
	p := &Pantry{}
	for _, it := range []Item{
		{Name: "rice", Qty: 500, Unit: "g", Expires: "2030-05-01"},
		{Name: "rice", Qty: 250, Unit: "g", Expires: "2030-03-01"},
	} {
		if err := p.Add(it); err != nil {
			t.Fatal(err)
		}
	}
	got := p.Find("rice")
	if got == nil || got.Qty != 750 || got.Unit != "g" || got.Expires != "2030-03-01" {
		t.Fatalf("got %+v", got)
	}
}

func TestAddRejectsBadInput(t *testing.T) {
	p := &Pantry{}
	if err := p.Add(Item{Name: "", Qty: 1}); err == nil {
		t.Error("empty name accepted")
	}
	if err := p.Add(Item{Name: "salt", Qty: 0}); err == nil {
		t.Error("zero quantity accepted")
	}
}

func TestUseToZeroKeepsItem(t *testing.T) {
	p := &Pantry{Items: []Item{{Name: "eggs", Qty: 2}}}
	if err := p.Use("eggs", 2); err != nil {
		t.Fatal(err)
	}
	got := p.Find("eggs")
	if got == nil || got.Qty != 0 {
		t.Fatalf("got %+v, want eggs with quantity 0", got)
	}
}

func TestRemove(t *testing.T) {
	p := &Pantry{Items: []Item{{Name: "tea", Qty: 1}}}
	if err := p.Remove("tea"); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove("tea"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestExpiring(t *testing.T) {
	p := &Pantry{Items: []Item{
		{Name: "ham", Qty: 1, Expires: "2030-01-09"},
		{Name: "milk", Qty: 1, Expires: "2030-01-03"},
		{Name: "old", Qty: 1, Expires: "2029-12-01"},
		{Name: "oats", Qty: 1},
		{Name: "brie", Qty: 1, Expires: "2030-01-02"},
	}}
	got := p.Expiring(day("2030-01-01"), 7)
	if len(got) != 2 || got[0].Name != "brie" || got[1].Name != "milk" {
		t.Fatalf("got %+v", got)
	}
}

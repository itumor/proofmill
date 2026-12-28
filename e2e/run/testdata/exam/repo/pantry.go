package larder

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// ErrNotFound is returned when the pantry has no item of that name.
var ErrNotFound = errors.New("no such item")

// Pantry is the whole stock.
type Pantry struct {
	Items []Item `json:"items"`
}

// Find returns the item with the given name, or nil.
func (p *Pantry) Find(name string) *Item {
	for i := range p.Items {
		if p.Items[i].Name == name {
			return &p.Items[i]
		}
	}
	return nil
}

// Add puts stock into the pantry. Adding to an item that is already there
// increases its quantity.
func (p *Pantry) Add(it Item) error {
	if it.Name == "" {
		return errors.New("item needs a name")
	}
	if it.Qty <= 0 {
		return fmt.Errorf("quantity must be positive, got %d", it.Qty)
	}
	have := p.Find(it.Name)
	if have == nil {
		p.Items = append(p.Items, it)
		return nil
	}
	have.Qty += it.Qty
	if it.Expires != "" && (have.Expires == "" || it.Expires < have.Expires) {
		have.Expires = it.Expires
	}
	return nil
}

// Use takes n of an item out of the pantry. An item that runs out stays
// in the pantry with quantity 0, so that you know to buy it again.
func (p *Pantry) Use(name string, n int) error {
	it := p.Find(name)
	it.Qty -= n
	return nil
}

// Remove forgets an item completely.
func (p *Pantry) Remove(name string) error {
	for i := range p.Items {
		if p.Items[i].Name == name {
			p.Items = append(p.Items[:i], p.Items[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrNotFound, name)
}

// List returns all items sorted by name.
func (p *Pantry) List() []Item {
	out := make([]Item, len(p.Items))
	copy(out, p.Items)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Expiring returns the items that expire within the next days days,
// soonest first. Items that have already expired are not included.
func (p *Pantry) Expiring(now time.Time, days int) []Item {
	window := time.Duration(days) * 24 * time.Hour
	var out []Item
	for _, it := range p.List() {
		exp, ok := it.ExpiryDate()
		if !ok {
			continue
		}
		left := exp.Sub(now)
		if left >= 0 && left <= window {
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Expires < out[j].Expires })
	return out
}

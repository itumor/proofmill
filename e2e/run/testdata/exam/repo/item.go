// Package larder keeps track of what is in the pantry.
package larder

import "time"

// DateLayout is the format of expiry dates.
const DateLayout = "2006-01-02"

// Item is one kind of thing in the pantry.
type Item struct {
	Name    string `json:"name"`
	Qty     int    `json:"qty"`
	Unit    string `json:"unit,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// ExpiryDate returns the parsed expiry date. The second result is false
// if the item has no usable date.
func (it Item) ExpiryDate() (time.Time, bool) {
	if it.Expires == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(DateLayout, it.Expires)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

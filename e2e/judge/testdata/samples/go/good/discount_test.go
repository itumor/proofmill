package price

import "testing"

func TestDiscount(t *testing.T) {
	if got := Discount(999, 10); got != 899 {
		t.Errorf("got %d", got)
	}
}

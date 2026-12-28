package gates

import "testing"

func TestAuthorize(t *testing.T) {
	for _, c := range []struct {
		r    Request
		want bool
	}{
		{Request{"a", "operator", "start", ""}, true},
		{Request{"a", "viewer", "start", ""}, false},
		{Request{"a", "nobody", "read", ""}, false},
		{Request{"", "admin", "start", ""}, false},
		{Request{"a", "admin", "merge", ""}, false},
		{Request{"a", "approver", "approve", "b"}, true},
		{Request{"a", "approver", "approve", "a"}, false},
		{Request{"a", "admin", "approve", "a"}, false},
		{Request{"a", "approver", "approve", ""}, false},
	} {
		if got, why := Authorize(c.r); got != c.want {
			t.Errorf("%+v: %v, %s", c.r, got, why)
		}
	}
}

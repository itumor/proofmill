package main

import (
	"fmt"
	"maps"
	"slices"
)

// compare returns one line per required property and enum value that old has
// and current lacks. A property that is only no longer required is still there,
// and so is an enum value that became a const.
func compare(old, current contents) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(old.required)) {
		// A branch may require a property that is declared elsewhere, so only
		// one that old never declared counts as kept by being required.
		if current.declared[path] || (!old.declared[path] && current.required[path]) {
			continue
		}
		out = append(out, "removed required property "+path)
	}
	for _, path := range slices.Sorted(maps.Keys(old.enums)) {
		for _, value := range slices.Sorted(maps.Keys(old.enums[path])) {
			if current.enums[path][value] || current.consts[path][value] {
				continue
			}
			out = append(out, fmt.Sprintf("removed enum value %s %s", display(path), value))
		}
	}
	return out
}

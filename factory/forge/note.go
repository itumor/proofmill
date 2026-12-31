package forge

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type comment struct {
	Body string `json:"body"`
}

// Note writes a comment on a request, unless the same one is there already. A write is never sent twice by itself,
// so whoever got an error calls again.
func (f *Forge) Note(ctx context.Context, repo, id, text string) error {
	if n, err := strconv.Atoi(id); err != nil || n < 1 {
		return fmt.Errorf("%q is not the number of a request", id)
	}
	text = short(text, 60_000)
	address, paged := f.comments(repo, id)
	var there []comment
	var err error
	if paged {
		there, err = pages[comment](ctx, f.client, address)
	} else {
		err = f.do(ctx, "GET", address, nil, &there)
	}
	if err != nil {
		return err
	}
	plain := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) } // a forge may change these
	if slices.ContainsFunc(there, func(c comment) bool { return plain(c.Body) == plain(text) }) {
		return nil
	}
	return f.do(ctx, "POST", address, comment{text}, nil)
}

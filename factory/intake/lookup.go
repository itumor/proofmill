package intake

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// FromFile finds a ticket by its key in the folders of all connections of type file, and reads the plan
// that a person wrote in it. It only reads. The error is ports.ErrNotFound when no file has the key.
func FromFile(c *config.Config, key string) (contract.Ticket, *contract.Plan, error) {
	var found *ticketFile
	var in string // the folder of found
	var bad []string
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		conn := c.Connections[name]
		dir := ticketFolder(c, conn)
		if conn.Type != "file" || seen[dir] {
			continue
		}
		seen[dir] = true
		list, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return contract.Ticket{}, nil, fmt.Errorf("cannot read the ticket folder: %w", err)
		}
		for _, entry := range list {
			if ext := filepath.Ext(entry.Name()); ext != ".yaml" && ext != ".json" || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			t, err := readTicket(filepath.Join(dir, entry.Name()))
			switch {
			case err != nil: // it may be the one, and its key may be what cannot be read
				bad = append(bad, fmt.Sprintf("%s: %v", entry.Name(), err))
			case t.Key != key:
			case found != nil:
				return contract.Ticket{}, nil, fmt.Errorf("ticket %s exists twice, in %s and %s", key, found.file, t.file)
			default:
				found, in = &t, dir
			}
		}
	}
	if found == nil {
		err := fmt.Errorf("%w: no ticket file has the key %s", ports.ErrNotFound, key)
		if len(bad) > 0 {
			err = fmt.Errorf("%w; refused files: %s", err, plain(strings.Join(bad, "; ")))
		}
		return contract.Ticket{}, nil, err
	}
	t := contract.Ticket{Key: found.Key, Title: found.Title, Body: found.Body, Author: found.Author, URL: "file:" + found.file, Labels: found.Labels}
	p, err := found.plan([]string{firstRepo(c, in, found.Labels)})
	if err != nil {
		err = fmt.Errorf("%s refused: %w", found.file, err)
	}
	return t, p, err
}

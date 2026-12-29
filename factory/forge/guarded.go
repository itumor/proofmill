package forge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/ports"
)

// The text of an approving review. It must not look like the word of a person.
const approving = "Approved by the factory itself: this project merges as soon as everything passes. The audit log has the reasons."

// Server is the address whose accounts MayWrite knows.
func (f *Forge) Server() string { return f.web }

// MayWrite reports whether this account may push to repo today.
func (f *Forge) MayWrite(ctx context.Context, repo, login string) (bool, error) {
	if login == "" || strings.ContainsAny(login, "/ @") {
		return false, nil // no login of a forge looks like this
	}
	return f.mayWrite(ctx, repo, login)
}

// writes is mayWrite of GitHub and Gitea.
func (c *client) writes(ctx context.Context, repo, login string) (bool, error) {
	var p struct{ Permission string }
	err := c.do(ctx, "GET", "/repos/"+repo+"/collaborators/"+url.PathEscape(login)+"/permission", nil, &p)
	if errors.Is(err, ports.ErrNotFound) { // no such account, or it has nothing to do with the repo
		return false, nil
	}
	return err == nil && slices.Contains([]string{"write", "admin", "owner"}, p.Permission), err
}

// approving returns the name of the second account, or "" when it cannot be read.
func (f *Forge) approving(ctx context.Context) string {
	if f.second == "" {
		var u struct{ Login, Username string }
		if f.other().do(ctx, "GET", "/user", nil, &u) == nil {
			if f.second = u.Login; f.second == "" {
				f.second = u.Username
			}
		}
	}
	return f.second
}

// other is the client of the second account.
func (f *Forge) other() *client {
	c := *f.client
	scheme, _, _ := strings.Cut(c.auth, " ")
	c.auth = scheme + " " + c.approver
	return &c
}

// Approve gives an approving review for exactly this commit from the second account. An approval of the
// account that wrote the request would be worth nothing, and some forges take it all the same.
func (f *Forge) Approve(ctx context.Context, repo, id, head string) (string, error) {
	if f.approver == "" {
		return "", nil
	}
	who := f.approving(ctx)
	if who == "" {
		return "", errors.New("the forge does not say whose credential the second account is")
	}
	r, err := f.get(ctx, repo, id)
	switch {
	case err != nil:
		return "", err
	case r.state != "open" || r.Head != head:
		return "", fmt.Errorf("the request changed: it is %s at %s", r.state, r.Head)
	case r.author == "" || strings.EqualFold(r.author, who):
		return "", fmt.Errorf("the second account %s must be another one than the author of the request", who)
	}
	if ok, err := f.mayWrite(ctx, repo, who); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("the second account %s may not write to %s, so its approval does not count", who, repo)
	}
	approved, _, err := f.reviews(ctx, repo, r)
	if err != nil || slices.Contains(approved, who) {
		return who, err
	}
	return who, f.approve(ctx, f.other(), repo, r)
}

// MainCI returns the CI result of the commit that a merged request put on its base branch.
func (f *Forge) MainCI(ctx context.Context, repo, id string) (state, link string, err error) {
	l, err := f.Landed(ctx, repo, id)
	if err != nil {
		return "", "", err
	}
	if l.State != "merged" || l.Commit == "" {
		return "", "", errors.New("the forge does not name the commit of the merge")
	}
	return f.CommitCI(ctx, repo, l.Commit)
}

// nobody is the name for an account that is gone, or for a team. Many of them share it, so what one of them
// says later takes nothing back that another one said.
const nobody = "somebody"

func somebody(u *struct{ Login string }) string {
	if u == nil || u.Login == "" || strings.EqualFold(u.Login, "ghost") { // so the forges call a deleted account
		return nobody
	}
	return u.Login
}

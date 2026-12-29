package web

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/itumor/proofmill/factory/gates/policy"
)

// identity checks an ID token and returns the value of the login claim. The library checks the
// signature, issuer, audience and time. An unsigned token, or one signed with a shared secret,
// is not in the list of algorithms.
func (s *server) identity(ctx context.Context, p *policy.File, raw, nonce string) (string, error) {
	v := s.provider.VerifierContext(s.life, &oidc.Config{ClientID: p.Login.ClientID,
		SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256, oidc.PS256, oidc.EdDSA}})
	t, err := v.Verify(ctx, raw)
	if err != nil {
		return "", err
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(t.Nonce), []byte(nonce)) != 1 {
		return "", errors.New("the token belongs to another login")
	}
	var c struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
		Party    string `json:"azp"`
	}
	if err := t.Claims(&c); err != nil {
		return "", err
	}
	if c.Party != "" && c.Party != p.Login.ClientID || len(t.Audience) > 1 && c.Party == "" {
		return "", errors.New("the token was made for another program")
	}
	if t.Issuer != p.Login.Issuer {
		return "", errors.New("the policy file names another issuer now, so restart the panel")
	}
	if p.Login.Claim == "sub" {
		return t.Subject, nil
	}
	if c.Email == "" || !c.Verified {
		return "", errors.New("the provider did not verify the address")
	}
	return c.Email, nil
}

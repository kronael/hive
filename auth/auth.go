package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
)

const (
	issuer    = "authd"
	clockSkew = 30 * time.Second
)

var (
	ErrInvalid = errors.New("invalid token")
	ErrNoOwner = errors.New("token has no owner")
)

type Caller struct {
	Sub     string
	Owner   string
	Scope   []string
	Expires time.Time
}

type Verifier struct {
	keys     *oidc.RemoteKeySet
	audience string
	now      func() time.Time
}

type claims struct {
	Sub       string   `json:"sub"`
	Typ       string   `json:"typ"`
	Scope     []string `json:"scope"`
	Aud       string   `json:"aud"`
	Iss       string   `json:"iss"`
	Iat       int64    `json:"iat"`
	Nbf       int64    `json:"nbf"`
	Exp       int64    `json:"exp"`
	ParentJTI string   `json:"parent_jti"`
	Folder    string   `json:"arz/folder"`
}

func NewVerifier(jwksURL, audience string) (*Verifier, error) {
	if audience == "" {
		return nil, errors.New("audience is empty")
	}
	u, err := url.Parse(jwksURL)
	if err != nil {
		return nil, fmt.Errorf("jwks url: %w", err)
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return nil, fmt.Errorf("jwks url %q: want https, or http on localhost or 127.0.0.1", jwksURL)
	}
	return &Verifier{
		keys:     oidc.NewRemoteKeySet(context.Background(), jwksURL),
		audience: audience,
		now:      time.Now,
	}, nil
}

func (v *Verifier) Verify(ctx context.Context, token string) (Caller, error) {
	jws, err := jose.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(jws.Signatures) != 1 {
		return Caller{}, ErrInvalid
	}
	payload, err := v.keys.VerifySignature(ctx, token)
	if err != nil {
		return Caller{}, ErrInvalid
	}
	var c claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return Caller{}, ErrInvalid
	}
	if c.Iss != issuer || c.Aud != v.audience || c.Exp == 0 || c.Nbf == 0 || c.Iat == 0 {
		return Caller{}, ErrInvalid
	}
	switch c.Typ {
	case "user", "service":
	case "downscoped":
		if c.ParentJTI == "" {
			return Caller{}, ErrInvalid
		}
	default:
		return Caller{}, ErrInvalid
	}
	now := v.now().Unix()
	skew := int64(clockSkew.Seconds())
	if now+skew < c.Nbf || now > c.Exp+skew {
		return Caller{}, ErrInvalid
	}
	if !ValidOwner(c.Folder) {
		return Caller{}, ErrNoOwner
	}
	return Caller{Sub: c.Sub, Owner: c.Folder, Scope: c.Scope, Expires: time.Unix(c.Exp, 0)}, nil
}

func HasScope(scope []string, resource, verb string) bool {
	for _, s := range scope {
		if s == resource+":"+verb || s == resource+":*" {
			return true
		}
	}
	return false
}

func Owns(owner, target string) bool {
	if owner == "" || target == "" {
		return false
	}
	return target == owner || strings.HasPrefix(target, owner+"/")
}

var ownerPath = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)

func ValidOwner(s string) bool {
	return ownerPath.MatchString(s)
}

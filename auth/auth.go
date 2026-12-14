package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	issuer    = "authd"
	clockSkew = 30 * time.Second

	fetchTimeout    = 5 * time.Second
	refreshInterval = 10 * time.Second
	maxKeySetBytes  = 1 << 20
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
	keys     *keySet
	audience string
	now      func() time.Time
}

type keySet struct {
	url      string
	client   *http.Client
	interval time.Duration
	mu       sync.Mutex
	keys     []jose.JSONWebKey
	fetched  time.Time
}

func newKeySet(jwksURL string) *keySet {
	return &keySet{
		url: jwksURL,
		client: &http.Client{
			Timeout:       fetchTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		interval: refreshInterval,
	}
}

func (k *keySet) find(ctx context.Context, kid string) (jose.JSONWebKey, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if key, ok := k.lookup(kid); ok {
		return key, true
	}
	if !k.fetched.IsZero() && time.Since(k.fetched) < k.interval {
		return jose.JSONWebKey{}, false
	}
	k.fetched = time.Now()
	if keys, err := k.fetch(context.WithoutCancel(ctx)); err == nil {
		k.keys = keys
	}
	return k.lookup(kid)
}

func (k *keySet) lookup(kid string) (jose.JSONWebKey, bool) {
	for _, key := range k.keys {
		if key.KeyID == kid {
			return key, true
		}
	}
	return jose.JSONWebKey{}, false
}

func (k *keySet) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body; close error unactionable
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks fetch: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeySetBytes))
	if err != nil {
		return nil, err
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, err
	}
	return set.Keys, nil
}

type claims struct {
	Sub       string
	Typ       string
	Scope     []string
	Aud       string
	Iss       string
	Iat       int64
	Nbf       int64
	Exp       int64
	ParentJTI string
	Folder    string
}

func parseClaims(payload []byte) (claims, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return claims{}, err
	}
	var c claims
	fields := map[string]any{
		"sub": &c.Sub, "typ": &c.Typ, "scope": &c.Scope, "aud": &c.Aud, "iss": &c.Iss,
		"iat": &c.Iat, "nbf": &c.Nbf, "exp": &c.Exp, "parent_jti": &c.ParentJTI, "arz/folder": &c.Folder,
	}
	for name, dst := range fields {
		if v, ok := raw[name]; ok {
			if err := json.Unmarshal(v, dst); err != nil {
				return claims{}, err
			}
		}
	}
	return c, nil
}

func NewVerifier(jwksURL, audience string) (*Verifier, error) {
	if audience == "" {
		return nil, errors.New("audience is empty")
	}
	u, err := url.Parse(jwksURL)
	if err != nil {
		return nil, fmt.Errorf("jwks url: %w", err)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("jwks url %q: no host", jwksURL)
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return nil, fmt.Errorf("jwks url %q: want https, or http on localhost or 127.0.0.1", jwksURL)
	}
	return &Verifier{
		keys:     newKeySet(jwksURL),
		audience: audience,
		now:      time.Now,
	}, nil
}

func (v *Verifier) Verify(ctx context.Context, token string) (Caller, error) {
	jws, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return Caller{}, ErrInvalid
	}
	kid := jws.Signatures[0].Header.KeyID
	if kid == "" {
		return Caller{}, ErrInvalid
	}
	key, ok := v.keys.find(ctx, kid)
	if !ok {
		return Caller{}, ErrInvalid
	}
	payload, err := jws.Verify(&key)
	if err != nil {
		return Caller{}, ErrInvalid
	}
	c, err := parseClaims(payload)
	if err != nil {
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

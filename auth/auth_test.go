package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/kronael/hive/auth/authtest"
)

type fixture struct {
	Token string          `json:"token"`
	JWKS  json.RawMessage `json:"jwks"`
	Iat   int64           `json:"iat"`
}

func serve(t *testing.T, jwks []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestVerifiesArizukoToken(t *testing.T) {
	raw, err := os.ReadFile("testdata/arizuko_token.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(serve(t, f.JWKS), "hive.test")
	if err != nil {
		t.Fatal(err)
	}
	v.now = func() time.Time { return time.Unix(f.Iat+60, 0) }
	c, err := v.Verify(context.Background(), f.Token)
	if err != nil {
		t.Fatal(err)
	}
	if c.Sub != "user:cli" || c.Owner != "acme/web" || !HasScope(c.Scope, "jobs", "write") ||
		!c.Expires.Equal(time.Unix(f.Iat+3600, 0)) {
		t.Fatalf("caller = %+v", c)
	}
	other, err := NewVerifier(serve(t, f.JWKS), "other.test")
	if err != nil {
		t.Fatal(err)
	}
	other.now = v.now
	if _, err := other.Verify(context.Background(), f.Token); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another receiver: err = %v", err)
	}
}

func TestVerifiesIssuerToken(t *testing.T) {
	iss := authtest.NewIssuer()
	v, err := NewVerifier(serve(t, iss.JWKS()), "hive.test")
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(context.Background(), iss.Token("user:a", "a/b", "hive.test", []string{"jobs:write"}, time.Hour))
	if err != nil || c.Owner != "a/b" {
		t.Fatalf("caller = %+v, err = %v", c, err)
	}
}

func TestVerifyRejects(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: key.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(serve(t, jwks), "hive.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	valid := func() map[string]any {
		return map[string]any{
			"sub": "user:a", "typ": "user", "scope": []string{"jobs:write"}, "aud": "hive.test",
			"iss": "authd", "iat": now, "nbf": now, "exp": now + 3600, "arz/folder": "acme/web",
		}
	}
	sign := func(alg jose.SignatureAlgorithm, signKey any, kid string, c map[string]any) string {
		payload, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: signKey},
			(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid))
		if err != nil {
			t.Fatal(err)
		}
		jws, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		token, err := jws.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	es := func(c map[string]any) string { return sign(jose.ES256, key, "k", c) }
	with := func(k string, val any) map[string]any {
		c := valid()
		if val == nil {
			delete(c, k)
		} else {
			c[k] = val
		}
		return c
	}
	if _, err := v.Verify(context.Background(), es(valid())); err != nil {
		t.Fatalf("valid token: %v", err)
	}

	invalid := map[string]string{
		"no aud":                es(with("aud", nil)),
		"another aud":           es(with("aud", "other.test")),
		"HS256":                 sign(jose.HS256, make([]byte, 32), "k", valid()),
		"alg none":              "eyJhbGciOiJub25lIiwia2lkIjoiayJ9." + "e30" + ".",
		"wrong iss":             es(with("iss", "evil")),
		"no exp":                es(with("exp", nil)),
		"no nbf":                es(with("nbf", nil)),
		"no iat":                es(with("iat", nil)),
		"expired":               es(with("exp", now-3600)),
		"unknown typ":           es(with("typ", "admin")),
		"downscoped no parent":  es(with("typ", "downscoped")),
		"unknown kid":           sign(jose.ES256, key, "other", valid()),
		"not a token":           "x",
		"signed by another key": mustOtherKey(t, sign, valid()),
	}
	for name, token := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(context.Background(), token); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}

	noOwner := map[string]map[string]any{
		"no folder":      with("arz/folder", nil),
		"empty folder":   with("arz/folder", ""),
		"upper case":     with("arz/folder", "A"),
		"space":          with("arz/folder", "a b"),
		"semicolon":      with("arz/folder", "a;b"),
		"dot dot path":   with("arz/folder", "a/../b"),
		"double dot":     with("arz/folder", "a..b"),
		"trailing slash": with("arz/folder", "a/"),
		"leading dash":   with("arz/folder", "-a"),
	}
	for name, c := range noOwner {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(context.Background(), es(c)); !errors.Is(err, ErrNoOwner) {
				t.Fatalf("err = %v, want ErrNoOwner", err)
			}
		})
	}

	downscoped := with("typ", "downscoped")
	downscoped["parent_jti"] = "p"
	if _, err := v.Verify(context.Background(), es(downscoped)); err != nil {
		t.Fatalf("downscoped with parent: %v", err)
	}
}

func mustOtherKey(t *testing.T, sign func(jose.SignatureAlgorithm, any, string, map[string]any) string, c map[string]any) string {
	t.Helper()
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return sign(jose.ES256, other, "k", c)
}

func TestValidOwner(t *testing.T) {
	for _, s := range []string{"a", "a/b", "a.b", "a__b", "a--b", "localhost"} {
		if !ValidOwner(s) {
			t.Errorf("ValidOwner(%q) = false", s)
		}
	}
	for _, s := range []string{"", "A", "a b", "a;b", "a/../b", "a..b", "a/", "-a"} {
		if ValidOwner(s) {
			t.Errorf("ValidOwner(%q) = true", s)
		}
	}
}

func TestOwns(t *testing.T) {
	cases := []struct {
		owner, target string
		want          bool
	}{
		{"a", "a", true},
		{"a", "a/b", true},
		{"a", "ab", false},
		{"a/b", "a", false},
		{"", "a", false},
		{"a", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := Owns(c.owner, c.target); got != c.want {
			t.Errorf("Owns(%q, %q) = %v", c.owner, c.target, got)
		}
	}
}

func TestOwnsRepo(t *testing.T) {
	cases := []struct {
		owner, repo string
		want        bool
	}{
		{"a", "a/app", true},
		{"a/b", "a/b/app", true},
		{"a", "a/b/app", false},
		{"a/b", "a/app", false},
		{"a", "a", false},
		{"a", "ab/app", false},
		{"", "a", false},
		{"", "/app", false},
	}
	for _, c := range cases {
		if got := OwnsRepo(c.owner, c.repo); got != c.want {
			t.Errorf("OwnsRepo(%q, %q) = %v", c.owner, c.repo, got)
		}
	}
}

func TestHasScope(t *testing.T) {
	cases := []struct {
		scope []string
		want  bool
	}{
		{[]string{"jobs:write"}, true},
		{[]string{"jobs:*"}, true},
		{[]string{"images:write"}, false},
		{[]string{"*"}, false},
		{[]string{"*:*"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := HasScope(c.scope, "jobs", "write"); got != c.want {
			t.Errorf("HasScope(%v) = %v", c.scope, got)
		}
	}
}

func TestJWKSURL(t *testing.T) {
	for _, u := range []string{"https://example.com/v1/keys", "http://127.0.0.1:9999/v1/keys", "http://localhost:9999/v1/keys"} {
		if _, err := NewVerifier(u, "hive.test"); err != nil {
			t.Errorf("NewVerifier(%q): %v", u, err)
		}
	}
	for _, u := range []string{"http://example.com/v1/keys", "ftp://localhost/keys", "://", "https://", "https:///v1/keys"} {
		if _, err := NewVerifier(u, "hive.test"); err == nil {
			t.Errorf("NewVerifier(%q): no error", u)
		}
	}
	if _, err := NewVerifier("https://example.com/v1/keys", ""); err == nil {
		t.Error("empty audience accepted")
	}
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func jwksOf(t *testing.T, keys ...jose.JSONWebKey) []byte {
	t.Helper()
	b, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func claimsAt(now int64) map[string]any {
	return map[string]any{
		"sub": "user:a", "typ": "user", "scope": []string{"jobs:write"}, "aud": "hive.test",
		"iss": "authd", "iat": now, "nbf": now, "exp": now + 3600, "arz/folder": "acme/web",
	}
}

func signWith(t *testing.T, opts []jose.SigningKey, c map[string]any, kids ...string) *jose.JSONWebSignature {
	t.Helper()
	payload, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var signer jose.Signer
	if len(opts) == 1 {
		signer, err = jose.NewSigner(opts[0], (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kids[0]))
	} else {
		signer, err = jose.NewMultiSigner(opts, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kids[0]))
	}
	if err != nil {
		t.Fatal(err)
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	return jws
}

func compact(t *testing.T, jws *jose.JSONWebSignature) string {
	t.Helper()
	s, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newTestVerifier(t *testing.T, url string, now int64) *Verifier {
	t.Helper()
	v, err := NewVerifier(url, "hive.test")
	if err != nil {
		t.Fatal(err)
	}
	v.now = func() time.Time { return time.Unix(now, 0) }
	return v
}

func TestVerifyTimes(t *testing.T) {
	key := newKey(t)
	url := serve(t, jwksOf(t, jose.JSONWebKey{Key: key.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig"}))
	const now = 1_800_000_000
	v := newTestVerifier(t, url, now)
	sign := func(c map[string]any) string {
		return compact(t, signWith(t, []jose.SigningKey{{Algorithm: jose.ES256, Key: key}}, c, "k"))
	}
	with := func(k string, val any) map[string]any {
		c := claimsAt(now)
		c[k] = val
		return c
	}
	cases := []struct {
		name string
		c    map[string]any
		ok   bool
	}{
		{"future nbf", with("nbf", now+3600), false},
		{"nbf inside skew", with("nbf", now+30), true},
		{"nbf outside skew", with("nbf", now+31), false},
		{"exp inside skew", with("exp", now-30), true},
		{"exp outside skew", with("exp", now-31), false},
		{"service token", with("typ", "service"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := v.Verify(context.Background(), sign(tc.c))
			if tc.ok && err != nil {
				t.Fatalf("err = %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestVerifyPinsES256(t *testing.T) {
	ec := newKey(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	url := serve(t, jwksOf(t,
		jose.JSONWebKey{Key: ec.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig"},
		jose.JSONWebKey{Key: &rsaKey.PublicKey, KeyID: "rsa", Algorithm: "RS256", Use: "sig"},
	))
	const now = 1_800_000_000
	v := newTestVerifier(t, url, now)
	rs := compact(t, signWith(t, []jose.SigningKey{{Algorithm: jose.RS256, Key: rsaKey}}, claimsAt(now), "rsa"))
	if _, err := jose.ParseSignedCompact(rs, []jose.SignatureAlgorithm{jose.RS256}); err != nil {
		t.Fatalf("control token does not parse as RS256: %v", err)
	}
	if _, err := v.Verify(context.Background(), rs); !errors.Is(err, ErrInvalid) {
		t.Fatalf("RS256 token: err = %v, want ErrInvalid", err)
	}
}

func TestKeyFetchBounded(t *testing.T) {
	key := newKey(t)
	set := jwksOf(t, jose.JSONWebKey{Key: key.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig"})
	const now = 1_800_000_000
	sign := func(kid string) string {
		return compact(t, signWith(t, []jose.SigningKey{{Algorithm: jose.ES256, Key: key}}, claimsAt(now), kid))
	}

	t.Run("unknown kid refetches once per interval", func(t *testing.T) {
		var fetches atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fetches.Add(1)
			_, _ = w.Write(set)
		}))
		t.Cleanup(srv.Close)
		v := newTestVerifier(t, srv.URL, now)
		for range 100 {
			if _, err := v.Verify(context.Background(), sign("forged")); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v", err)
			}
		}
		if n := fetches.Load(); n != 1 {
			t.Fatalf("fetches = %d, want 1", n)
		}
		if _, err := v.Verify(context.Background(), sign("k")); err != nil {
			t.Fatalf("known kid: %v", err)
		}
	})

	t.Run("known kid does not wait for a fetch in flight", func(t *testing.T) {
		var slow atomic.Bool
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if slow.Load() {
				close(started)
				<-release
			}
			_, _ = w.Write(set)
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })
		v := newTestVerifier(t, srv.URL, now)
		if _, err := v.Verify(context.Background(), sign("k")); err != nil {
			t.Fatalf("warm: %v", err)
		}
		v.keys.fetched = time.Time{}
		slow.Store(true)
		done := make(chan error, 1)
		go func() {
			_, err := v.Verify(context.Background(), sign("forged"))
			done <- err
		}()
		<-started
		fast := make(chan error, 1)
		go func() {
			_, err := v.Verify(context.Background(), sign("k"))
			fast <- err
		}()
		select {
		case err := <-fast:
			if err != nil {
				t.Fatalf("known kid: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("known kid waited for the fetch")
		}
		select {
		case err := <-done:
			t.Fatalf("unknown kid returned before the fetch ended: %v", err)
		default:
		}
	})

	t.Run("unknown kid waits for the fetch in flight", func(t *testing.T) {
		var fetches atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if fetches.Add(1) == 1 {
				close(started)
			}
			<-release
			_, _ = w.Write(set)
		}))
		t.Cleanup(srv.Close)
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		v := newTestVerifier(t, srv.URL, now)
		errs := make(chan error, 2)
		verify := func() {
			_, err := v.Verify(context.Background(), sign("k"))
			errs <- err
		}
		go verify()
		<-started
		go verify()
		select {
		case err := <-errs:
			t.Fatalf("a cold-start caller returned before the fetch ended: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		unblock()
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatalf("cold-start caller: %v", err)
			}
		}
		if n := fetches.Load(); n != 1 {
			t.Fatalf("fetches = %d, want 1", n)
		}
	})

	t.Run("redirect off the configured host is refused", func(t *testing.T) {
		var hit atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hit.Store(true)
			_, _ = w.Write(set)
		}))
		t.Cleanup(target.Close)
		srv := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
		t.Cleanup(srv.Close)
		v := newTestVerifier(t, srv.URL, now)
		if _, err := v.Verify(context.Background(), sign("k")); !errors.Is(err, ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
		if hit.Load() {
			t.Fatal("redirect followed")
		}
	})

	t.Run("hung fetch times out", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-release }))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })
		v := newTestVerifier(t, srv.URL, now)
		v.keys.client.Timeout = 100 * time.Millisecond
		done := make(chan error, 1)
		go func() {
			_, err := v.Verify(context.Background(), sign("k"))
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("fetch did not time out")
		}
	})
}

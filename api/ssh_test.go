package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
)

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type metadata struct{ ssh.ConnMetadata }

func (metadata) User() string { return "hive" }

func TestCert(t *testing.T) {
	ca := newSigner(t)
	user := newSigner(t)
	now := time.Now().Truncate(time.Second)
	checker := &ssh.CertChecker{
		SupportedCriticalOptions: []string{"force-command"},
		IsUserAuthority:          func(k ssh.PublicKey) bool { return string(k.Marshal()) == string(ca.PublicKey().Marshal()) },
	}

	cases := []struct {
		name    string
		expires time.Time
		want    time.Duration
	}{
		{"long bearer", now.Add(time.Hour), 10 * time.Minute},
		{"short bearer", now.Add(3 * time.Minute), 3 * time.Minute},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			caller := auth.Caller{Sub: "user:1", Owner: "acme/team", Expires: c.expires}
			cert, err := signCert(ca, user.PublicKey(), caller, now)
			if err != nil {
				t.Fatal(err)
			}
			if cert.CertType != ssh.UserCert || cert.KeyId != "user:1 acme/team" {
				t.Fatalf("type %d key id %q", cert.CertType, cert.KeyId)
			}
			if len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != "hive" {
				t.Fatalf("principals %v", cert.ValidPrincipals)
			}
			if got := time.Duration(cert.ValidBefore-cert.ValidAfter) * time.Second; got != c.want {
				t.Fatalf("validity %v, want %v", got, c.want)
			}
			co := cert.CriticalOptions
			if len(co) != 1 || co["force-command"] != "exec /usr/local/bin/hive enter acme/team" {
				t.Fatalf("critical options %v", co)
			}
			ext := cert.Extensions
			if _, ok := ext["permit-pty"]; !ok || len(ext) != 1 {
				t.Fatalf("extensions %v", ext)
			}
			if string(cert.Key.Marshal()) != string(user.PublicKey().Marshal()) {
				t.Fatal("certified key differs")
			}

			end := time.Unix(int64(cert.ValidBefore), 0)
			checker.Clock = func() time.Time { return end.Add(-time.Second) }
			if err := checker.CheckCert("hive", cert); err != nil {
				t.Fatalf("before end: %v", err)
			}
			checker.Clock = func() time.Time { return end.Add(time.Second) }
			if err := checker.CheckCert("hive", cert); err == nil {
				t.Fatal("accepted one second past the end")
			}
			checker.Clock = func() time.Time { return now }
			if err := checker.CheckCert("root", cert); err == nil {
				t.Fatal("accepted another principal")
			}
		})
	}

	t.Run("serials differ", func(t *testing.T) {
		caller := auth.Caller{Sub: "s", Owner: "a", Expires: now.Add(time.Hour)}
		first, err := signCert(ca, user.PublicKey(), caller, now)
		if err != nil {
			t.Fatal(err)
		}
		second, err := signCert(ca, user.PublicKey(), caller, now)
		if err != nil {
			t.Fatal(err)
		}
		if first.Serial == 0 || first.Serial == second.Serial {
			t.Fatalf("serials %d and %d", first.Serial, second.Serial)
		}
	})

	t.Run("ca", func(t *testing.T) {
		cert, err := signCert(ca, user.PublicKey(), auth.Caller{Sub: "s", Owner: "a", Expires: now.Add(time.Hour)}, now)
		if err != nil {
			t.Fatal(err)
		}
		checker.Clock = func() time.Time { return now }
		perms, err := checker.Authenticate(metadata{}, cert)
		if err != nil {
			t.Fatal(err)
		}
		if perms.CriticalOptions["force-command"] != "exec /usr/local/bin/hive enter a" {
			t.Fatalf("critical options %v", perms.CriticalOptions)
		}
	})

	t.Run("other ca", func(t *testing.T) {
		cert, err := signCert(newSigner(t), user.PublicKey(), auth.Caller{Sub: "s", Owner: "a", Expires: now.Add(time.Hour)}, now)
		if err != nil {
			t.Fatal(err)
		}
		checker.Clock = func() time.Time { return now }
		if _, err := checker.Authenticate(metadata{}, cert); err == nil {
			t.Fatal("accepted a certificate of another CA")
		}
	})
}

func TestCertRefuses(t *testing.T) {
	ca := newSigner(t)
	user := newSigner(t)
	now := time.Now()
	for name, c := range map[string]auth.Caller{
		"zero expiry":   {Sub: "user:1", Owner: "acme"},
		"before 1970":   {Sub: "user:1", Owner: "acme", Expires: time.Unix(-1, 0)},
		"expired":       {Sub: "user:1", Owner: "acme", Expires: now.Add(-time.Second)},
		"invalid owner": {Sub: "user:1", Owner: "acme;id", Expires: now.Add(time.Hour)},
		"empty owner":   {Sub: "user:1", Expires: now.Add(time.Hour)},
	} {
		if _, err := signCert(ca, user.PublicKey(), c, now); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

func TestCertExpiredCaller(t *testing.T) {
	_, err := signCert(newSigner(t), newSigner(t).PublicKey(), auth.Caller{Sub: "u", Owner: "acme", Expires: time.Now().Add(-time.Second)}, time.Now())
	if f := failure(err); f.status != http.StatusUnauthorized {
		t.Fatalf("status = %d", f.status)
	}
}

package api

import (
	"crypto/rand"
	"errors"
	"net/http"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
)

const (
	certPrincipal = "hive"
	certValidity  = 10 * time.Minute
)

func signCert(ca ssh.Signer, pub ssh.PublicKey, c auth.Caller, now time.Time) (*ssh.Certificate, error) {
	if !auth.ValidOwner(c.Owner) {
		return nil, errors.New("invalid owner")
	}
	if !c.Expires.After(now) {
		return nil, &refusal{http.StatusUnauthorized, auth.ErrInvalid.Error()}
	}
	end := now.Add(certValidity)
	if c.Expires.Before(end) {
		end = c.Expires
	}
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		KeyId:           c.Sub,
		ValidPrincipals: []string{certPrincipal},
		ValidAfter:      uint64(now.Unix()),
		ValidBefore:     uint64(end.Unix()),
		Permissions: ssh.Permissions{
			CriticalOptions: map[string]string{"force-command": "/usr/local/bin/hive enter " + c.Owner},
			Extensions:      map[string]string{"permit-pty": ""},
		},
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		return nil, err
	}
	return cert, nil
}

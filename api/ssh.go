package api

import (
	"crypto/rand"
	"encoding/binary"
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
	var serial [8]byte
	if _, err := rand.Read(serial[:]); err != nil {
		return nil, err
	}
	cert := &ssh.Certificate{
		Key:             pub,
		Serial:          binary.BigEndian.Uint64(serial[:]),
		CertType:        ssh.UserCert,
		KeyId:           c.Sub + " " + c.Owner,
		ValidPrincipals: []string{certPrincipal},
		ValidAfter:      uint64(now.Unix()),
		ValidBefore:     uint64(end.Unix()),
		Permissions: ssh.Permissions{
			CriticalOptions: map[string]string{"force-command": "exec /usr/local/bin/hive enter " + c.Owner},
			Extensions:      map[string]string{"permit-pty": ""},
		},
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		return nil, err
	}
	return cert, nil
}

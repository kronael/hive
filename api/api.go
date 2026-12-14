package api

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

const (
	defaultTail = 100
	maxTail     = 1000
	maxBody     = 1 << 20
	minRSABits  = 2048
	probeImage  = "a/a:1"
	probeOwner  = "a"
)

type Jobs interface {
	Run(ctx context.Context, j job.Job) (job.Status, error)
	Get(ctx context.Context, name string) (job.Status, error)
	List(ctx context.Context) ([]job.Status, error)
	Kill(ctx context.Context, st job.Status) error
	Logs(ctx context.Context, id string, tail int) (string, error)
}

type Server struct {
	Verify  *auth.Verifier
	Jobs    Jobs
	Domain  string
	SSHCA   ssh.Signer
	HostKey string
}

type callerKey struct{}

type refusal struct {
	status int
	text   string
}

func (e *refusal) Error() string { return e.text }

type sshCert struct {
	Certificate string `json:"certificate"`
	KnownHost   string `json:"known_host"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		// client disconnect; nothing to do
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /internal/tls", s.tls)
	mux.Handle("GET /internal/registry", registryVerdict(s.Verify))
	mux.Handle("PUT /v1/jobs/{name}", s.gate(http.HandlerFunc(s.restRun)))
	mux.Handle("GET /v1/jobs", s.gate(http.HandlerFunc(s.restList)))
	mux.Handle("DELETE /v1/jobs/{name}", s.gate(http.HandlerFunc(s.restKill)))
	mux.Handle("GET /v1/jobs/{name}/logs", s.gate(http.HandlerFunc(s.restLogs)))
	mux.Handle("POST /v1/ssh_certs", s.gate(http.HandlerFunc(s.restSSHCert)))
	mux.Handle("/mcp", s.gate(s.mcpHandler()))
	return mux
}

func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			unauthorized(w)
			return
		}
		caller, err := s.Verify.Verify(r.Context(), token)
		switch {
		case errors.Is(err, auth.ErrNoOwner):
			writeError(w, http.StatusForbidden, err.Error())
			return
		case err != nil:
			unauthorized(w)
			return
		case !auth.HasScope(caller.Scope, "jobs", "write"):
			writeError(w, http.StatusForbidden, "missing scope jobs:write")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, auth.ErrInvalid.Error())
}

func (s *Server) tls(w http.ResponseWriter, r *http.Request) {
	label, ok := strings.CutSuffix(r.URL.Query().Get("domain"), "."+s.Domain)
	if !ok || job.Validate(job.Job{Name: label, Owner: probeOwner, Image: probeImage}) != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.Jobs.Get(r.Context(), label); err != nil {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) run(ctx context.Context, c auth.Caller, j job.Job) (any, error) {
	j.Owner = c.Owner
	if err := job.Validate(j); err != nil {
		return nil, &refusal{http.StatusBadRequest, err.Error()}
	}
	if !auth.Owns(c.Owner, imageRepo(j.Image)) {
		return nil, &refusal{http.StatusForbidden, "image outside " + c.Owner}
	}
	st, err := s.Jobs.Run(ctx, j)
	if err != nil {
		return nil, err
	}
	slog.Info("job_run", "sub", c.Sub, "owner", c.Owner, "action", "job_run", "job", j.Name, "image_id", st.ImageID)
	return st, nil
}

func (s *Server) list(ctx context.Context, c auth.Caller) (any, error) {
	all, err := s.Jobs.List(ctx)
	if err != nil {
		return nil, err
	}
	own := []job.Status{}
	for _, st := range all {
		if auth.Owns(c.Owner, st.Owner) {
			own = append(own, st)
		}
	}
	slices.SortFunc(own, func(a, b job.Status) int { return strings.Compare(a.Name, b.Name) })
	return own, nil
}

func (s *Server) own(ctx context.Context, c auth.Caller, name string) (job.Status, error) {
	st, err := s.Jobs.Get(ctx, name)
	if err == nil && !auth.Owns(c.Owner, st.Owner) {
		return job.Status{}, job.ErrNotFound
	}
	return st, err
}

func (s *Server) kill(ctx context.Context, c auth.Caller, name string) (any, error) {
	st, err := s.own(ctx, c, name)
	if err != nil {
		return nil, err
	}
	if err := s.Jobs.Kill(ctx, st); err != nil {
		return nil, err
	}
	slog.Info("job_kill", "sub", c.Sub, "owner", c.Owner, "action", "job_kill", "job", name)
	return nil, nil
}

func (s *Server) logs(ctx context.Context, c auth.Caller, name string, tail int) (any, error) {
	if tail < 1 || tail > maxTail {
		return nil, &refusal{http.StatusBadRequest, "tail must be 1 to " + strconv.Itoa(maxTail)}
	}
	st, err := s.own(ctx, c, name)
	if err != nil {
		return nil, err
	}
	return s.Jobs.Logs(ctx, st.ID, tail)
}

func (s *Server) sshCert(c auth.Caller, line string) (any, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, &refusal{http.StatusBadRequest, "invalid public_key"}
	}
	if _, isCert := pub.(*ssh.Certificate); isCert {
		return nil, &refusal{http.StatusBadRequest, "public_key must not be a certificate"}
	}
	if ck, ok := pub.(ssh.CryptoPublicKey); ok {
		if k, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok && k.N.BitLen() < minRSABits {
			return nil, &refusal{http.StatusBadRequest, "RSA public_key under " + strconv.Itoa(minRSABits) + " bits"}
		}
	}
	cert, err := signCert(s.SSHCA, pub, c, time.Now())
	if err != nil {
		return nil, err
	}
	slog.Info("ssh_cert", "sub", c.Sub, "owner", c.Owner, "action", "ssh_cert")
	return sshCert{
		Certificate: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))),
		KnownHost:   s.Domain + " " + s.HostKey,
	}, nil
}

func imageRepo(image string) string {
	repo, _, _ := strings.Cut(image, "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo
}

func failure(err error) *refusal {
	var r *refusal
	switch {
	case errors.As(err, &r):
		return r
	case errors.Is(err, job.ErrNotFound):
		return &refusal{http.StatusNotFound, job.ErrNotFound.Error()}
	case errors.Is(err, job.ErrHeld):
		return &refusal{http.StatusConflict, job.ErrHeld.Error()}
	}
	slog.Error("action failed", "err", err)
	return &refusal{http.StatusInternalServerError, "internal error"}
}

func caller(ctx context.Context) auth.Caller {
	c, _ := ctx.Value(callerKey{}).(auth.Caller)
	return c
}

func writeError(w http.ResponseWriter, status int, text string) {
	writeJSON(w, status, map[string]string{"error": text})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// client disconnect; nothing to do
	_ = json.NewEncoder(w).Encode(v)
}

func reply(w http.ResponseWriter, out any, err error) {
	if err != nil {
		f := failure(err)
		writeError(w, f.status, f.text)
		return
	}
	switch v := out.(type) {
	case nil:
		w.WriteHeader(http.StatusNoContent)
	case string:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		// client disconnect; nothing to do
		_, _ = w.Write([]byte(v))
	default:
		writeJSON(w, http.StatusOK, v)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &refusal{http.StatusBadRequest, "invalid body: " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return &refusal{http.StatusBadRequest, "invalid body: trailing data"}
	}
	return nil
}

func (s *Server) restRun(w http.ResponseWriter, r *http.Request) {
	var j job.Job
	if err := decode(w, r, &j); err != nil {
		reply(w, nil, err)
		return
	}
	j.Name = r.PathValue("name")
	out, err := s.run(r.Context(), caller(r.Context()), j)
	reply(w, out, err)
}

func (s *Server) restList(w http.ResponseWriter, r *http.Request) {
	out, err := s.list(r.Context(), caller(r.Context()))
	reply(w, out, err)
}

func (s *Server) restKill(w http.ResponseWriter, r *http.Request) {
	out, err := s.kill(r.Context(), caller(r.Context()), r.PathValue("name"))
	reply(w, out, err)
}

func (s *Server) restLogs(w http.ResponseWriter, r *http.Request) {
	tail := defaultTail
	if raw := r.URL.Query().Get("tail"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			reply(w, nil, &refusal{http.StatusBadRequest, fmt.Sprintf("invalid tail %q", raw)})
			return
		}
		tail = n
	}
	out, err := s.logs(r.Context(), caller(r.Context()), r.PathValue("name"), tail)
	reply(w, out, err)
}

func (s *Server) restSSHCert(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PublicKey string `json:"public_key"`
	}
	if err := decode(w, r, &body); err != nil {
		reply(w, nil, err)
		return
	}
	out, err := s.sshCert(caller(r.Context()), body.PublicKey)
	reply(w, out, err)
}

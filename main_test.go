package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

func TestReadConfig(t *testing.T) {
	full := map[string]string{
		"HIVE_DOMAIN":       "hive.test",
		"HIVE_JWKS_URL":     "https://authd.test/v1/keys",
		"HIVE_SOCKET":       "/run/hive.sock",
		"HIVE_SSH_CA":       "/srv/key/hive/ssh_ca",
		"HIVE_SSH_HOST_KEY": "/etc/ssh/host.pub",
	}
	with := func(edit func(map[string]string)) func(string) string {
		env := map[string]string{}
		for k, v := range full {
			env[k] = v
		}
		edit(env)
		return func(k string) string { return env[k] }
	}

	cfg, err := readConfig(with(func(map[string]string) {}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Verify == nil {
		t.Fatal("config has no verifier")
	}
	cfg.Verify = nil
	if cfg != (config{"hive.test", "https://authd.test/v1/keys", "/run/hive.sock", "/srv/key/hive/ssh_ca", "/etc/ssh/host.pub", nil}) {
		t.Fatalf("config %+v", cfg)
	}

	for name := range full {
		_, err := readConfig(with(func(env map[string]string) { delete(env, name) }))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s unset: err %v", name, err)
		}
	}

	_, err = readConfig(func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "HIVE_DOMAIN") {
		t.Errorf("all unset names %v, want HIVE_DOMAIN first", err)
	}

	_, err = readConfig(with(func(env map[string]string) { env["HIVE_JWKS_URL"] = "http://authd.test/v1/keys" }))
	if err == nil || !strings.Contains(err.Error(), "HIVE_JWKS_URL") {
		t.Errorf("plain http key url: err %v", err)
	}
}

type noJobs struct{}

func (noJobs) Run(context.Context, job.Job) (job.Status, error) { return job.Status{}, nil }
func (noJobs) Get(context.Context, string) (job.Status, error) {
	return job.Status{}, job.ErrNotFound
}
func (noJobs) List(context.Context, string) ([]job.Status, error) { return nil, nil }
func (noJobs) Kill(context.Context, job.Status) error             { return nil }
func (noJobs) Logs(context.Context, string, int) (string, error)  { return "", nil }

func TestRun(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{
		Domain:     "hive.test",
		JWKSURL:    "http://127.0.0.1:1/v1/keys",
		Socket:     filepath.Join(dir, "hive.sock"),
		SSHCA:      filepath.Join(dir, "ssh_ca"),
		SSHHostKey: filepath.Join(dir, "host.pub"),
	}
	cfg.Verify, err = auth.NewVerifier(cfg.JWKSURL, cfg.Domain)
	if err != nil {
		t.Fatal(err)
	}
	write(t, cfg.SSHCA, pem.EncodeToMemory(block))
	write(t, cfg.SSHHostKey, ssh.MarshalAuthorizedKey(sshPub))
	write(t, cfg.Socket, []byte("stale"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, noJobs{}) }()

	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", cfg.Socket)
		},
	}}
	var body string
	for range 100 {
		resp, err := client.Get("http://hive/health")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close() //nolint:errcheck // body read; close error unactionable
			body = string(b)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if body != "ok" {
		t.Fatalf("/health body %q", body)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return")
	}
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownWait(t *testing.T) {
	unit, err := os.ReadFile("box/hive.service")
	if err != nil {
		t.Fatal(err)
	}
	var seconds int
	for _, line := range strings.Split(string(unit), "\n") {
		if v, ok := strings.CutPrefix(line, "TimeoutStopSec="); ok {
			seconds, _ = strconv.Atoi(v)
		}
	}
	if stopTime <= job.FinishTime {
		t.Errorf("stopTime %v does not outlast a replace's %v", stopTime, job.FinishTime)
	}
	if time.Duration(seconds)*time.Second <= stopTime {
		t.Errorf("TimeoutStopSec=%d does not outlast stopTime %v", seconds, stopTime)
	}
}

func TestReadmePushKeepsDockerContext(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("needs the docker CLI")
	}
	const contextName = "readme-operator"
	var pushes atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("API-Version", "1.45")
		switch {
		case r.URL.Path == "/_ping":
			_, _ = w.Write([]byte("OK"))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/push"):
			pushes.Add(1)
			_, _ = w.Write([]byte("{\"status\":\"pushed\"}\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(engine.Close)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	create := exec.Command("docker", "context", "create", contextName, "--docker", "host="+strings.Replace(engine.URL, "http:", "tcp:", 1))
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("context create: %v %s", err, out)
	}
	t.Setenv("DOCKER_CONTEXT", contextName)
	data, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(data), "docker tag busybox:1 \"$D/$owner/hello:1\"\n")
	block, _, _ := strings.Cut(rest, "\njq -n")
	// Login is stubbed; push runs the real Docker CLI.
	cmd := exec.Command("sh", "-c", `docker() { if [ "$1" = login ]; then cat >/dev/null; else command docker "$@"; fi; }`+"\n"+block)
	cmd.Env = append(os.Environ(), "D=hive.test", "owner=a", "HIVE_PUSH_TOKEN=fixture")
	out, err := cmd.CombinedOutput()
	if err != nil || pushes.Load() != 1 {
		t.Fatalf("push: %v, pushes %d: %s", err, pushes.Load(), strings.TrimSpace(string(out)))
	}
}

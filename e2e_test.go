package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kronael/hive/auth/authtest"
	"github.com/kronael/hive/job"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	e2eDomain = "hive.test"
	e2eDir    = "/tmp/hive-e2e"
	caddyRoot = "/srv/data/hive/caddy/caddy/pki/authorities/local/root.crt"
	hello     = `echo hello >/data/index.html; echo started; exec httpd -f -p 8080 -h /data`
)

type box struct {
	iss  *authtest.Issuer
	pool *x509.CertPool
	hc   *http.Client
	tok  map[string]string
}

var (
	setupOnce sync.Once
	theBox    *box
	setupErr  error
)

func setup(t *testing.T) *box {
	t.Helper()
	if testing.Short() {
		t.Skip("runs inside the throwaway host")
	}
	setupOnce.Do(func() { theBox, setupErr = newBox() })
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	return theBox
}

func newBox() (*box, error) {
	b := &box{iss: authtest.NewIssuer(), tok: map[string]string{}}
	if err := os.MkdirAll(filepath.Join(e2eDir, "v1"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(e2eDir, "v1", "keys"), b.iss.JWKS(), 0o644); err != nil {
		return nil, err
	}
	for _, c := range []struct{ file, folder, scope string }{
		{"a.token", "a", "jobs:write"}, {"a.push_token", "a", "images:write"},
		{"b.token", "b", "jobs:write"}, {"b.push_token", "b", "images:write"},
	} {
		tok := b.token("e2e", c.folder, e2eDomain, c.scope)
		b.tok[c.file] = tok
		if err := os.WriteFile(filepath.Join(e2eDir, c.file), []byte(tok), 0o600); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:9999")
	if err != nil {
		return nil, err
	}
	go func() { _ = http.Serve(ln, http.FileServer(http.Dir(e2eDir))) }()

	if err := waitFor(2*time.Minute, func() error { _, err := os.Stat(caddyRoot); return err }); err != nil {
		return nil, fmt.Errorf("caddy root: %w", err)
	}
	pem, err := os.ReadFile(caddyRoot)
	if err != nil {
		return nil, err
	}
	b.pool = x509.NewCertPool()
	if !b.pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("caddy root holds no certificate")
	}
	certs := "/etc/docker/certs.d/" + e2eDomain
	if err := os.MkdirAll(certs, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(certs+"/ca.crt", pem, 0o644); err != nil {
		return nil, err
	}
	b.hc = &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: b.pool},
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				_, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+port)
			},
		},
	}

	// A fresh key set under the old kid: hive caches keys, so it restarts to read this one.
	if _, err := sh("", "systemctl", "restart", "hive"); err != nil {
		return nil, err
	}
	if err := b.waitHealth(); err != nil {
		return nil, err
	}
	for _, who := range []string{"a", "b"} {
		login := exec.Command("docker", "login", e2eDomain, "-u", "hive", "--password-stdin")
		login.Env = b.dockerEnv(who)
		login.Stdin = strings.NewReader(b.tok[who+".push_token"])
		if out, err := login.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("docker login %s: %v: %s", who, err, out)
		}
	}
	if err := b.ensureImage("a", "a/hello:1"); err != nil {
		return nil, err
	}
	return b, b.ensureHello()
}

func (b *box) token(sub, folder, aud, scope string) string {
	return b.iss.Token(sub, folder, aud, []string{scope}, 24*time.Hour)
}

func (b *box) dockerEnv(who string) []string {
	return append(os.Environ(), "DOCKER_CONFIG="+filepath.Join(e2eDir, "docker-"+who))
}

func (b *box) ensureImage(who, ref string) error {
	repo, tag, _ := strings.Cut(ref, ":")
	code, _, err := b.do("GET", "/v2/"+repo+"/manifests/"+tag, basic(b.tok[who+".push_token"]), "", "", "Accept", manifestTypes)
	if err != nil || code == 200 {
		return err
	}
	if _, err := sh("", "docker", "image", "inspect", "busybox:1"); err != nil {
		if _, err := sh("", "docker", "pull", "busybox:1"); err != nil {
			return err
		}
	}
	full := e2eDomain + "/" + ref
	if _, err := sh("", "docker", "tag", "busybox:1", full); err != nil {
		return err
	}
	push := exec.Command("docker", "push", full)
	push.Env = b.dockerEnv(who)
	if out, err := push.CombinedOutput(); err != nil {
		return fmt.Errorf("docker push %s: %v: %s", full, err, out)
	}
	return nil
}

func (b *box) ensureHello() error {
	body, err := json.Marshal(job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})
	if err != nil {
		return err
	}
	code, out, err := b.do("GET", "/v1/jobs", bearer(b.tok["a.token"]), "", "")
	if err != nil {
		return err
	}
	var list []job.Status
	if code == 200 {
		_ = json.Unmarshal([]byte(out), &list)
	}
	for _, s := range list {
		if s.Name == "hello" && s.State == "running" {
			return nil
		}
	}
	code, out, err = b.do("PUT", "/v1/jobs/hello", bearer(b.tok["a.token"]), "application/json", string(body))
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("run hello: %d %s", code, out)
	}
	return nil
}

func (b *box) waitHealth() error {
	return waitFor(time.Minute, func() error {
		code, _, err := b.do("GET", "/health", "", "", "")
		if err != nil {
			return err
		}
		if code != 200 {
			return fmt.Errorf("health %d", code)
		}
		return nil
	})
}

const manifestTypes = "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"

func bearer(tok string) string { return "Bearer " + tok }

func basic(tok string) string {
	r := &http.Request{Header: http.Header{}}
	r.SetBasicAuth("hive", tok)
	return r.Header.Get("Authorization")
}

func (b *box) do(method, path, auth, ctype, body string, hdr ...string) (int, string, error) {
	url := path
	if strings.HasPrefix(path, "/") {
		url = "https://" + e2eDomain + path
	}
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), err
}

func (b *box) call(t *testing.T, want int, method, path, auth, body string, hdr ...string) string {
	t.Helper()
	ctype := ""
	if body != "" {
		ctype = "application/json"
	}
	code, out, err := b.do(method, path, auth, ctype, body, hdr...)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, out)
	}
	return out
}

func (b *box) run(t *testing.T, tok, name string, j job.Job) job.Status {
	t.Helper()
	body, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var s job.Status
	if err := json.Unmarshal([]byte(b.call(t, 200, "PUT", "/v1/jobs/"+name, bearer(tok), string(body))), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (b *box) killLater(t *testing.T, name string) {
	t.Cleanup(func() { _, _, _ = b.do("DELETE", "/v1/jobs/"+name, bearer(b.tok["a.token"]), "", "") })
}

func (b *box) status(t *testing.T, tok, name string) (job.Status, bool) {
	t.Helper()
	var list []job.Status
	if err := json.Unmarshal([]byte(b.call(t, 200, "GET", "/v1/jobs", bearer(tok), "")), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Name == name {
			return s, true
		}
	}
	return job.Status{}, false
}

func (b *box) waitURL(t *testing.T, name, want string) {
	t.Helper()
	err := waitFor(time.Minute, func() error {
		code, out, err := b.do("GET", "https://"+name+"."+e2eDomain+"/", "", "", "")
		if err != nil {
			return err
		}
		if code != 200 || strings.TrimSpace(out) != want {
			return fmt.Errorf("%d %q", code, out)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("https://%s.%s/: %v", name, e2eDomain, err)
	}
}

func (b *box) mcp(t *testing.T, tok string) *client.Client {
	t.Helper()
	c, err := client.NewStreamableHttpClient("https://"+e2eDomain+"/mcp",
		transport.WithHTTPBasicClient(b.hc),
		transport.WithHTTPHeaders(map[string]string{"Authorization": bearer(tok)}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	var init mcp.InitializeRequest
	init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	init.Params.ClientInfo = mcp.Implementation{Name: "hive-e2e", Version: "0"}
	if _, err := c.Initialize(ctx, init); err != nil {
		t.Fatal(err)
	}
	return c
}

func callTool(t *testing.T, c *client.Client, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	var req mcp.CallToolRequest
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := c.CallTool(context.Background(), req)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func toolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %v", res.Content)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content: %v", res.Content)
	}
	text, ok := res.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("content: %T", res.Content[0])
	}
	return text.Text
}

func sh(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, out.String())
	}
	return out.String(), nil
}

func must(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := sh("", name, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func waitFor(d time.Duration, f func() error) error {
	deadline := time.Now().Add(d)
	for {
		err := f()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func asNobody(args ...string) (string, error) {
	return sh("", "setpriv", append([]string{"--reuid=65534", "--regid=65534", "--clear-groups"}, args...)...)
}

func registryReach(t *testing.T) {
	t.Helper()
	bridge := must(t, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.hivebox.IPAddress}}", "hivebox-registry")
	for _, addr := range []string{"127.0.0.1:5000", bridge + ":5000"} {
		curl := []string{"curl", "-sS", "-m", "5", "-o", "/dev/null", "http://" + addr + "/v2/"}
		if out, err := sh("", curl[0], curl[1:]...); err != nil || out != "" {
			t.Fatalf("root cannot reach the registry at %s: %v", addr, err)
		}
		if out, err := asNobody(curl...); err == nil {
			t.Fatalf("a non-root user reaches the registry at %s: %q", addr, out)
		}
		if out, err := asNobody("curl", "-sS", "-m", "5", "-X", "POST", "-o", "/dev/null", "http://"+addr+"/v2/a/x/blobs/uploads/"); err == nil {
			t.Fatalf("a non-root user pushes to the registry at %s: %q", addr, out)
		}
	}
}

func firewallOnce(t *testing.T) {
	t.Helper()
	rules := must(t, "nft", "list", "table", "inet", "hive")
	for rule, want := range map[string]int{"reject with tcp reset": 2, "drop": 3, "ct state new accept": 1} {
		if n := strings.Count(rules, rule); n != want {
			t.Fatalf("%q appears %d times in the firewall, want %d:\n%s", rule, n, want, rules)
		}
	}
	registryReach(t)
}

// privateServer listens on port 8080 of a private address that traffic from
// this host reaches only by forwarding, and returns the address.
func privateServer(t *testing.T) string {
	t.Helper()
	must(t, "ip", "netns", "add", "hvpriv")
	t.Cleanup(func() { _, _ = sh("", "ip", "netns", "del", "hvpriv"); _, _ = sh("", "ip", "link", "del", "hvprivh") })
	must(t, "ip", "link", "add", "hvprivh", "type", "veth", "peer", "name", "hvprivp")
	must(t, "ip", "link", "set", "hvprivp", "netns", "hvpriv")
	must(t, "ip", "addr", "add", "10.99.1.1/24", "dev", "hvprivh")
	must(t, "ip", "link", "set", "hvprivh", "up")
	in := func(args ...string) string {
		return must(t, "ip", append([]string{"netns", "exec", "hvpriv"}, args...)...)
	}
	in("ip", "addr", "add", "10.99.1.2/24", "dev", "hvprivp")
	in("ip", "link", "set", "hvprivp", "up")
	in("ip", "route", "add", "default", "via", "10.99.1.1")
	must(t, "sysctl", "-w", "net.ipv4.ip_forward=1")
	srv := exec.Command("ip", "netns", "exec", "hvpriv", "socat", "TCP-LISTEN:8080,fork,reuseaddr", "SYSTEM:true")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	reach := func() error {
		_, err := sh("", "socat", "-u", "/dev/null", "TCP:10.99.1.2:8080,connect-timeout=3")
		return err
	}
	if err := waitFor(20*time.Second, reach); err != nil {
		t.Fatalf("the host cannot reach the private server: %v", err)
	}
	return "10.99.1.2"
}

// leaveReplace puts a job in the state of a hive that stopped between starting
// the new container and renaming it: the new one runs as next-hive-<name> and
// a stopped container holds hive-<name>.
func (b *box) leaveReplace(t *testing.T, name string) job.Status {
	t.Helper()
	b.killLater(t, name)
	s := b.run(t, b.tok["a.token"], name, job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})
	must(t, "docker", "rename", "hive-"+name, "next-hive-"+name)
	must(t, "docker", "create", "--name", "hive-"+name, "--label", "hive.job="+name, "--label", "hive.owner=a", "busybox:1")
	return s
}

func (b *box) settled(t *testing.T, name, id string) {
	t.Helper()
	err := waitFor(30*time.Second, func() error {
		got := must(t, "docker", "ps", "-a", "--no-trunc", "--filter", "name=^/hive-"+name+"$", "--format", "{{.ID}} {{.State}}")
		if got != id+" running" {
			return fmt.Errorf("containers named like hive-%s: %q, want %s running", name, got, id)
		}
		if left := must(t, "docker", "ps", "-aq", "--filter", "name=next-hive-"+name); left != "" {
			return fmt.Errorf("next container left: %s", left)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBox(t *testing.T) {
	b := setup(t)
	a, aPush := b.tok["a.token"], b.tok["a.push_token"]
	bTok, bPush := b.tok["b.token"], b.tok["b.push_token"]
	helloCmd := []string{"sh", "-c", hello}
	layerOf := func(t *testing.T) string {
		t.Helper()
		var m struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
		out := b.call(t, 200, "GET", "/v2/a/hello/manifests/1", basic(aPush), "", "Accept", manifestTypes)
		if err := json.Unmarshal([]byte(out), &m); err != nil || m.Config.Digest == "" {
			t.Fatalf("manifest of a/hello:1: %v: %s", err, out)
		}
		return m.Config.Digest
	}

	t.Run("Registry/push_and_mount", func(t *testing.T) {
		b.call(t, 201, "POST", "/v2/a/other/blobs/uploads/?mount="+layerOf(t)+"&from=a/hello", basic(aPush), "")
	})
	t.Run("Registry/other_owner", func(t *testing.T) {
		layer := layerOf(t)
		b.call(t, 403, "GET", "/v2/a/hello/manifests/1", basic(bPush), "")
		b.call(t, 403, "POST", "/v2/a/hello/blobs/uploads/", basic(bPush), "")
		b.call(t, 403, "POST", "/v2/b/x/blobs/uploads/?mount="+layer+"&from=a/hello", basic(bPush), "")
		code, out, err := b.do("GET", "/v2/b/x/blobs/"+layer, basic(bPush), "", "")
		if err != nil || code == 200 {
			t.Fatalf("b reads the blob under b/x: %d %v %s", code, err, out)
		}
	})
	t.Run("Registry/form_post", func(t *testing.T) {
		layer := layerOf(t)
		code, out, err := b.do("POST", "/v2/b/x/blobs/uploads/", basic(bPush),
			"application/x-www-form-urlencoded", "mount="+layer+"&from=a/hello")
		if err != nil || code != 403 {
			t.Fatalf("form post: %d %v %s", code, err, out)
		}
	})
	t.Run("Registry/forwarded_header", func(t *testing.T) {
		b.call(t, 403, "GET", "/v2/a/hello/manifests/1", basic(bPush), "",
			"X-Forwarded-Uri", "/v2/b/x/manifests/1", "X-Forwarded-Method", "HEAD")
	})
	t.Run("Registry/job_token", func(t *testing.T) {
		b.call(t, 403, "GET", "/v2/", basic(a), "")
	})

	t.Run("Registry/routed_traffic_dropped", func(t *testing.T) {
		must(t, "ip", "netns", "add", "hvtest")
		t.Cleanup(func() { _, _ = sh("", "ip", "netns", "del", "hvtest"); _, _ = sh("", "ip", "link", "del", "hvhost") })
		must(t, "ip", "link", "add", "hvhost", "type", "veth", "peer", "name", "hvpeer")
		must(t, "ip", "link", "set", "hvpeer", "netns", "hvtest")
		must(t, "ip", "addr", "add", "10.99.0.1/24", "dev", "hvhost")
		must(t, "ip", "link", "set", "hvhost", "up")
		in := func(args ...string) string {
			return must(t, "ip", append([]string{"netns", "exec", "hvtest"}, args...)...)
		}
		in("ip", "addr", "add", "10.99.0.2/24", "dev", "hvpeer")
		in("ip", "link", "set", "hvpeer", "up")
		in("ip", "route", "add", "default", "via", "10.99.0.1")
		must(t, "sysctl", "-w", "net.ipv4.ip_forward=1")
		url := func(container string, port int) string {
			return fmt.Sprintf("http://%s:%d/", must(t, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.hivebox.IPAddress}}", container), port)
		}
		t.Cleanup(func() { _, _ = sh("", "docker", "rm", "-f", "hvcontrol") })
		must(t, "docker", "run", "-d", "--name", "hvcontrol", "--network", "hivebox", "-p", "127.0.0.1:5002:5002", "busybox:1", "httpd", "-f", "-p", "5002")
		if err := waitFor(20*time.Second, func() error {
			_, err := sh("", "ip", "netns", "exec", "hvtest", "curl", "-sS", "-m", "3", "-o", "/dev/null", url("hvcontrol", 5002))
			return err
		}); err != nil {
			t.Fatalf("routed traffic does not reach a published port; the check below proves nothing: %v", err)
		}
		if out, err := sh("", "ip", "netns", "exec", "hvtest", "curl", "-sS", "-m", "5", "-o", "/dev/null", url("hivebox-registry", 5000)+"v2/"); err == nil {
			t.Fatalf("routed traffic reaches the registry: %s", out)
		}
	})
	t.Run("Registry/root_only", func(t *testing.T) { registryReach(t) })

	t.Run("Jobs/run_and_url", func(t *testing.T) {
		s := b.run(t, a, "hello", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		if s.Name != "hello" || s.Owner != "a" || s.Image != "a/hello:1" {
			t.Fatalf("status: %+v", s)
		}
		b.waitURL(t, "hello", "hello")
	})
	t.Run("Jobs/limits", func(t *testing.T) {
		got := must(t, "docker", "inspect", "-f", "{{.HostConfig.Runtime}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}}", "hive-hello")
		if got != "runsc 536870912 512" {
			t.Fatalf("limits: %q", got)
		}
	})
	t.Run("Jobs/mcp_run", func(t *testing.T) {
		b.killLater(t, "hello2")
		c := b.mcp(t, a)
		tools, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
		if err != nil || len(tools.Tools) != 5 {
			t.Fatalf("tools: %v %v", tools, err)
		}
		res := callTool(t, c, "job_run", map[string]any{"name": "hello2", "image": "a/hello:1", "cmd": helloCmd, "restart": true})
		var s job.Status
		if err := json.Unmarshal([]byte(toolText(t, res)), &s); err != nil || s.Name != "hello2" {
			t.Fatalf("job_run: %v %+v", err, s)
		}
		b.waitURL(t, "hello2", "hello")
	})
	t.Run("Jobs/refusals", func(t *testing.T) {
		b.call(t, 403, "GET", "/v1/jobs", bearer(aPush), "")
		b.call(t, 401, "GET", "/v1/jobs", "", "")
		b.call(t, 401, "GET", "/v1/jobs", bearer(b.token("e2e", "a", "other.test", "jobs:write")), "")
	})
	t.Run("Jobs/other_owner", func(t *testing.T) {
		if err := b.ensureImage("b", "b/hello:1"); err != nil {
			t.Fatal(err)
		}
		b.call(t, 404, "GET", "/v1/jobs/hello/logs", bearer(bTok), "")
		b.call(t, 404, "DELETE", "/v1/jobs/hello", bearer(bTok), "")
		body, err := json.Marshal(job.Job{Image: "b/hello:1", Cmd: helloCmd, Restart: true})
		if err != nil {
			t.Fatal(err)
		}
		b.call(t, 409, "PUT", "/v1/jobs/hello", bearer(bTok), string(body))
	})
	t.Run("Jobs/transient_and_logs", func(t *testing.T) {
		b.killLater(t, "once")
		b.run(t, a, "once", job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", "echo hi; exit 3"}})
		err := waitFor(time.Minute, func() error {
			s, ok := b.status(t, a, "once")
			if !ok || s.State != "exited" || s.ExitCode != 3 {
				return fmt.Errorf("status %+v", s)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := b.call(t, 200, "GET", "/v1/jobs/once/logs?tail=10", bearer(a), ""); got != "hi\n" {
			t.Fatalf("REST logs: %q", got)
		}
		res := callTool(t, b.mcp(t, a), "job_logs", map[string]any{"name": "once", "tail": 10})
		if got := toolText(t, res); got != "hi\n" {
			t.Fatalf("MCP logs: %q", got)
		}
	})

	t.Run("Jobs/failed_replace_keeps_job", func(t *testing.T) {
		b.killLater(t, "swap")
		b.run(t, a, "swap", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		b.waitURL(t, "swap", "hello")
		body, err := json.Marshal(job.Job{Image: "a/hello:1", Cmd: []string{"/nonexistent"}, Restart: true})
		if err != nil {
			t.Fatal(err)
		}
		if out := b.call(t, 500, "PUT", "/v1/jobs/swap", bearer(a), string(body)); !strings.Contains(out, "job start failed") {
			t.Fatalf("replace error: %s", out)
		}
		b.waitURL(t, "swap", "hello")
		s, ok := b.status(t, a, "swap")
		if !ok || s.State != "running" {
			t.Fatalf("job after failed replace: %+v", s)
		}
		if n := must(t, "docker", "ps", "-q", "--filter", "label=hive.job=swap"); len(strings.Fields(n)) != 1 {
			t.Fatalf("running containers of swap: %q", n)
		}
		if left := must(t, "docker", "ps", "-aq", "--filter", "name=next-hive-swap"); left != "" {
			t.Fatalf("a failed replace left a container: %s", left)
		}
		b.run(t, a, "swap", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		b.waitURL(t, "swap", "hello")
	})
	t.Run("Jobs/host_unreachable", func(t *testing.T) {
		for _, network := range []string{"hive", "hivebox"} {
			gw := must(t, "docker", "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", network)
			out, _ := sh("", "docker", "exec", "hive-hello", "sh", "-c", "echo | nc -w 3 "+gw+" 22")
			if strings.Contains(out, "SSH-") {
				t.Fatalf("a job reaches sshd on %s: %q", gw, out)
			}
		}
		if out, err := sh("", "docker", "exec", "hive-hello", "wget", "-q", "-T", "10", "-O", "-", "http://example.com"); err != nil || !strings.Contains(out, "Example Domain") {
			t.Fatalf("a job cannot fetch from the internet: %v", err)
		}
		reg := must(t, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.hivebox.IPAddress}}", "hivebox-registry")
		if out, err := sh("", "docker", "exec", "hive-hello", "nc", "-z", "-w", "3", reg, "5000"); err == nil {
			t.Fatalf("a job reaches the registry at %s: %s", reg, out)
		}
		hostIP := strings.Fields(must(t, "hostname", "-I"))[0]
		for _, addr := range []string{must(t, "docker", "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", "hive"), hostIP} {
			get := "printf 'GET / HTTP/1.0\\r\\nHost: hello.hive.test\\r\\n\\r\\n' | nc -w 5 " + addr + " 80"
			if out, _ := sh("", "docker", "exec", "hive-hello", "sh", "-c", get); !strings.HasPrefix(out, "HTTP/1.") {
				t.Fatalf("a job cannot fetch the box URL by the host address %s: %q", addr, out)
			}
			if out, err := sh("", "docker", "exec", "hive-hello", "nc", "-z", "-w", "5", addr, "443"); err != nil {
				t.Fatalf("a job cannot connect to %s:443: %v %s", addr, err, out)
			}
		}
		b.waitURL(t, "hello", "hello")
	})

	t.Run("Jobs/private_egress_dropped", func(t *testing.T) {
		addr := privateServer(t)
		b.killLater(t, "peer")
		b.run(t, a, "peer", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		b.waitURL(t, "peer", "hello")
		nc := func(target, port string, from ...string) error {
			args := append(append([]string{}, from...), "nc", "-z", "-w", "3", target, port)
			_, err := sh("", "docker", args...)
			return err
		}
		if err := nc(addr, "8080", "run", "--rm", "--network", "bridge", "busybox:1"); err != nil {
			t.Fatalf("a container on the default bridge cannot reach the private server; the check below proves nothing: %v", err)
		}
		peer := must(t, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.hive.IPAddress}}", "hive-peer")
		if err := nc(peer, "8080", "exec", "hive-hello"); err != nil {
			t.Fatalf("a job cannot reach another job at %s: %v", peer, err)
		}
		if err := nc(addr, "8080", "exec", "hive-hello"); err == nil {
			t.Fatalf("a job reaches the private address %s", addr)
		}
	})
	t.Run("Jobs/host_users_blocked", func(t *testing.T) {
		ip := must(t, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.hive.IPAddress}}", "hive-hello")
		curl := []string{"curl", "-sS", "-m", "5", "-o", "/dev/null", "http://" + ip + ":8080/"}
		if _, err := sh("", curl[0], curl[1:]...); err != nil {
			t.Fatalf("root cannot reach the job at %s: %v", ip, err)
		}
		if out, err := asNobody(curl...); err == nil {
			t.Fatalf("a non-root user reaches the job at %s: %q", ip, out)
		}
	})
	t.Run("Units/require_firewall", func(t *testing.T) {
		for _, unit := range []string{"hive", "hivebox-proxy", "hivebox-registry"} {
			if got := must(t, "systemctl", "show", "-p", "Requires", "--value", unit); !strings.Contains(got, "hive-firewall.service") {
				t.Fatalf("%s requires %q, want hive-firewall.service", unit, got)
			}
		}
	})

	t.Run("Jobs/replace_settled_by_run", func(t *testing.T) {
		old := b.leaveReplace(t, "settlerun")
		b.run(t, a, "settlerun", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		if n := must(t, "docker", "ps", "-aq", "--filter", "label=hive.job=settlerun"); len(strings.Fields(n)) != 1 {
			t.Fatalf("containers of the job after Run: %q (the interrupted replace ran as %s)", n, old.ID)
		}
		b.waitURL(t, "settlerun", "hello")
	})
	t.Run("Jobs/replace_settled_by_kill", func(t *testing.T) {
		b.killLater(t, "settlekill")
		b.run(t, a, "settlekill", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		must(t, "docker", "create", "--name", "next-hive-settlekill", "--label", "hive.job=settlekill", "--label", "hive.owner=a",
			"-v", "hive-settlekill:/data", "busybox:1")
		b.call(t, 204, "DELETE", "/v1/jobs/settlekill", bearer(a), "")
		if left := must(t, "docker", "ps", "-aq", "--filter", "name=hive-settlekill"); left != "" {
			t.Fatalf("containers after Kill: %s", left)
		}
		if left := must(t, "docker", "volume", "ls", "-q", "--filter", "name=hive-settlekill"); left != "" {
			t.Fatalf("volume after Kill: %s", left)
		}
	})
	t.Run("Jobs/replace_settled_at_startup", func(t *testing.T) {
		s := b.leaveReplace(t, "settleboot")
		must(t, "systemctl", "restart", "hive")
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		b.settled(t, "settleboot", s.ID)
		b.waitURL(t, "settleboot", "hello")
	})
	t.Run("Jobs/foreign_next_untouched", func(t *testing.T) {
		b.killLater(t, "foreign")
		for _, labels := range [][]string{nil, {"--label", "hive.job=foreign", "--label", "hive.owner=a"}} {
			id := must(t, "docker", append(append([]string{"create", "--name", "next-hive-foreign"}, labels...), "busybox:1")...)
			body, err := json.Marshal(job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
			if err != nil {
				t.Fatal(err)
			}
			b.call(t, 409, "PUT", "/v1/jobs/foreign", bearer(a), string(body))
			must(t, "systemctl", "restart", "hive")
			if err := b.waitHealth(); err != nil {
				t.Fatal(err)
			}
			if got := must(t, "docker", "ps", "-aq", "--no-trunc", "--filter", "name=next-hive-foreign"); got != id {
				t.Fatalf("foreign container after Run and restart: %q, want %s", got, id)
			}
			must(t, "docker", "rm", "-f", id)
		}
	})
	t.Run("Jobs/restart_waits_for_replace", func(t *testing.T) {
		b.killLater(t, "slow")
		stubborn := job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", `trap "" TERM; while :; do sleep 1; done`}, Restart: true}
		b.run(t, a, "slow", stubborn)
		body, err := json.Marshal(stubborn)
		if err != nil {
			t.Fatal(err)
		}
		type reply struct {
			code int
			out  string
			err  error
		}
		done := make(chan reply, 1)
		go func() {
			code, out, err := b.do("PUT", "/v1/jobs/slow", bearer(a), "application/json", string(body))
			done <- reply{code, out, err}
		}()
		time.Sleep(time.Second)
		must(t, "systemctl", "restart", "hive")
		if r := <-done; r.err != nil || r.code != 200 {
			t.Fatalf("replace across a hive restart: %d %v %s", r.code, r.err, r.out)
		}
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		if got := must(t, "docker", "ps", "-a", "--filter", "label=hive.job=slow", "--format", "{{.Names}} {{.State}}"); got != "hive-slow running" {
			t.Fatalf("containers of slow: %q", got)
		}
	})

	t.Run("Jobs/restart_cancels_pull", func(t *testing.T) {
		b.killLater(t, "pull")
		spec := job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true}
		old := b.run(t, a, "pull", spec)
		body, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		must(t, "docker", "pause", "hivebox-registry")
		t.Cleanup(func() { _, _ = sh("", "docker", "unpause", "hivebox-registry") })
		code := make(chan int, 1)
		go func() {
			c, _, _ := b.do("PUT", "/v1/jobs/pull", bearer(a), "application/json", string(body))
			code <- c
		}()
		time.Sleep(3 * time.Second)
		start := time.Now()
		must(t, "systemctl", "restart", "hive")
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("restart took %v with a pull in flight", took)
		}
		if c := <-code; c == 200 {
			t.Error("the replace answered 200 across a restart that cancelled its pull")
		}
		must(t, "docker", "unpause", "hivebox-registry")
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		if got := must(t, "docker", "ps", "-a", "--no-trunc", "--filter", "label=hive.job=pull", "--format", "{{.ID}} {{.State}}"); got != old.ID+" running" {
			t.Fatalf("containers of pull: %q, want %s running", got, old.ID)
		}
	})

	t.Run("TLS/internal_paths_not_public", func(t *testing.T) {
		b.call(t, 404, "GET", "/internal/tls?domain=hello.hive.test", "", "")
		b.call(t, 404, "GET", "/internal/registry", "", "")
	})
	t.Run("TLS/unknown_name_refused", func(t *testing.T) {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 30 * time.Second}, "tcp", "127.0.0.1:443",
			&tls.Config{ServerName: "nope." + e2eDomain, RootCAs: b.pool})
		if err == nil {
			_ = conn.Close()
			t.Fatal("handshake for nope.hive.test succeeded")
		}
	})

	t.Run("Restarts/hive", func(t *testing.T) {
		b.killLater(t, "after")
		must(t, "systemctl", "restart", "hive")
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		b.waitURL(t, "hello", "hello")
		b.run(t, a, "after", job.Job{Image: "a/hello:1", Cmd: helloCmd, Restart: true})
		b.waitURL(t, "after", "hello")
	})
	t.Run("Restarts/registry_and_proxy", func(t *testing.T) {
		must(t, "systemctl", "restart", "hivebox-registry", "hivebox-proxy")
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		firewallOnce(t)
		must(t, "docker", "rmi", e2eDomain+"/a/hello:1")
		pull := exec.Command("docker", "pull", e2eDomain+"/a/hello:1")
		pull.Env = b.dockerEnv("a")
		if out, err := pull.CombinedOutput(); err != nil {
			t.Fatalf("pull after restart: %v: %s", err, out)
		}
		b.waitURL(t, "hello", "hello")
	})
	t.Run("Restarts/docker", func(t *testing.T) {
		must(t, "systemctl", "restart", "docker")
		if err := b.waitHealth(); err != nil {
			t.Fatal(err)
		}
		firewallOnce(t)
		b.waitURL(t, "hello", "hello")
	})
	t.Run("Role/socket_directory_recreated", func(t *testing.T) {
		must(t, "systemctl", "stop", "hive")
		must(t, "rmdir", "/srv/run/hive")
		must(t, "env", "ANSIBLE_ROLES_PATH=/src/minsrv/ansible/roles", "ansible-playbook", "-c", "local", "-i", "localhost,", "/src/hive/e2e/box.yml")
		if err := b.waitHealth(); err != nil {
			t.Fatalf("the proxy does not reach hive after the role recreated its socket directory: %v", err)
		}
	})
}

// TestCraneDeploy runs the Deploy recipe of arizuko/skills/ship/app.md
// as written, with the crane that arizuko/install.sh installs, against the box,
// then runs the pushed image as a job. HIVE_E2E_CRANE names the crane binary.
func TestCraneDeploy(t *testing.T) {
	b := setup(t)
	crane := os.Getenv("HIVE_E2E_CRANE")
	if crane == "" {
		t.Skip("HIVE_E2E_CRANE is not set")
	}
	guide, err := os.ReadFile("arizuko/skills/ship/app.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```sh\n(.*?)```").FindSubmatch(guide)
	if m == nil || !strings.Contains(string(m[1]), "crane append") {
		t.Fatal("app.md has no crane recipe as its first sh block")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "crane.txt"), []byte("crane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	layer := filepath.Join(dir, "layer.tar")
	must(t, "tar", "-cf", layer, "-C", dir, "crane.txt")

	recipe := exec.Command("sh", "-c", string(m[1]))
	recipe.Env = append(os.Environ(),
		"PATH="+filepath.Dir(crane)+":"+os.Getenv("PATH"),
		"HOME="+dir,
		"SSL_CERT_FILE="+caddyRoot,
		"HIVE_PUSH_TOKEN="+b.tok["a.push_token"],
		"base=busybox:1", "layer="+layer, "image=a/crane:1", "platform=linux/amd64")
	out, err := recipe.CombinedOutput()
	t.Logf("recipe output:\n%s", out)
	if err != nil {
		t.Fatalf("the app.md deploy recipe failed: %v", err)
	}

	t.Cleanup(func() { _, _ = sh("", "docker", "rmi", "127.0.0.1:5000/a/crane:1") })
	b.killLater(t, "crane")
	b.run(t, b.tok["a.token"], "crane", job.Job{Image: "a/crane:1", Restart: true,
		Cmd: []string{"sh", "-c", "cp /crane.txt /data/index.html; exec httpd -f -p 8080 -h /data"}})
	b.waitURL(t, "crane", "crane")
}

// TestProxyResolves has the proxy container look up the ACME directory
// host that the box's own resolver answers. The host's resolver has a private
// address here, and the proxy's queries leave through the jobs' bridge.
func TestProxyResolves(t *testing.T) {
	if testing.Short() {
		t.Skip("runs inside the throwaway host")
	}
	const name = "acme-v02.api.letsencrypt.org"
	t.Logf("host resolver: %s", must(t, "grep", "nameserver", "/etc/resolv.conf"))
	must(t, "getent", "hosts", name)
	if out, err := sh("", "docker", "exec", "hivebox-proxy", "nslookup", "-timeout=3", name); err != nil {
		t.Fatalf("the host resolves %s and the proxy container does not: %v: %s", name, err, out)
	}
}

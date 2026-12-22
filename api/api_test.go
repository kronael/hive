package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/auth/authtest"
	"github.com/kronael/hive/job"
)

type fakeJobs struct {
	mu      sync.Mutex
	jobs    map[string]job.Status
	calls   map[string]int
	lastRun job.Job
	runErr  error
	getErr  error
}

func (f *fakeJobs) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeJobs) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = map[string]int{}
	f.lastRun = job.Job{}
	f.runErr, f.getErr = nil, nil
}

func (f *fakeJobs) Run(_ context.Context, j job.Job) (job.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Run"]++
	f.lastRun = j
	if f.runErr != nil {
		return job.Status{}, f.runErr
	}
	return job.Status{ID: "id-" + j.Name, Name: j.Name, Owner: j.Owner, Image: j.Image, ImageID: "sha256:img", State: "running"}, nil
}

func (f *fakeJobs) Get(_ context.Context, name string) (job.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Get"]++
	if f.getErr != nil {
		return job.Status{}, f.getErr
	}
	st, ok := f.jobs[name]
	if !ok {
		return job.Status{}, job.ErrNotFound
	}
	return st, nil
}

func (f *fakeJobs) List(_ context.Context, owner string) ([]job.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["List"]++
	out := []job.Status{}
	for _, st := range f.jobs {
		if auth.Owns(owner, st.Owner) {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b job.Status) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (f *fakeJobs) Kill(context.Context, job.Status) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Kill"]++
	return nil
}

func (f *fakeJobs) Logs(_ context.Context, id string, tail int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Logs"]++
	return id + " " + strconv.Itoa(tail) + "\n", nil
}

type rig struct {
	url    string
	jobs   *fakeJobs
	tokens map[string]string
	hostCA ssh.PublicKey
}

const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHostHostHostHostHostHostHostHostHostHostHost"

func newRig(t *testing.T) *rig {
	t.Helper()
	iss := authtest.NewIssuer()
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(iss.JWKS())
	}))
	t.Cleanup(jwks.Close)
	verifier, err := auth.NewVerifier(jwks.URL, domain)
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	jobs := &fakeJobs{calls: map[string]int{}, jobs: map[string]job.Status{
		"hello":   {ID: "id-hello", Name: "hello", Owner: "a", State: "running"},
		"kid":     {ID: "id-kid", Name: "kid", Owner: "a/b", State: "running"},
		"other":   {ID: "id-other", Name: "other", Owner: "b", State: "running"},
		"sibling": {ID: "id-sibling", Name: "sibling", Owner: "ab", State: "running"},
	}}
	srv := httptest.NewServer((&Server{Verify: verifier, Jobs: jobs, Domain: domain, SSHCA: ca, HostKey: hostKey}).Handler())
	t.Cleanup(srv.Close)
	tok := func(folder, aud string, scope ...string) string {
		return iss.Token("user:"+folder, folder, aud, scope, time.Hour)
	}
	return &rig{url: srv.URL, jobs: jobs, hostCA: ca.PublicKey(), tokens: map[string]string{
		"a":        tok("a", domain, "jobs:write"),
		"a/b":      tok("a/b", domain, "jobs:write"),
		"b":        tok("b", domain, "jobs:write"),
		"push":     tok("a", domain, "images:write"),
		"noowner":  tok("", domain, "jobs:write"),
		"otheraud": tok("a", "elsewhere", "jobs:write"),
		"none":     "",
	}}
}

type action struct {
	method, path, body string
	tool               string
	args               map[string]any
}

func (r *rig) rest(t *testing.T, token string, a action) (int, string) {
	t.Helper()
	req, err := http.NewRequest(a.method, r.url+a.path, strings.NewReader(a.body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test body
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (r *rig) rpc(t *testing.T, token, method string, params any) (int, []byte) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, r.url+"/mcp", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test body
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func (r *rig) mcp(t *testing.T, token string, a action) (int, string) {
	t.Helper()
	status, body := r.rpc(t, token, "tools/call", map[string]any{"name": a.tool, "arguments": a.args})
	if status != http.StatusOK {
		return status, string(body)
	}
	var res struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &res); err != nil || len(res.Result.Content) != 1 {
		t.Fatalf("bad tool result %s: %v", body, err)
	}
	text := res.Result.Content[0].Text
	if res.Result.IsError {
		code, msg, _ := strings.Cut(text, " ")
		n, err := strconv.Atoi(code)
		if err != nil {
			t.Fatalf("error text %q does not start with a status", text)
		}
		return n, msg
	}
	if text == "ok" {
		return http.StatusNoContent, ""
	}
	return http.StatusOK, text
}

func put(name, body string) action {
	return action{method: "PUT", path: "/v1/jobs/" + name, body: body}
}

func run(name, image string, extra map[string]any) action {
	args := map[string]any{"name": name, "image": image}
	for k, v := range extra {
		args[k] = v
	}
	body, _ := json.Marshal(args)
	var rest map[string]any
	_ = json.Unmarshal(body, &rest)
	delete(rest, "name")
	body, _ = json.Marshal(rest)
	a := put(name, string(body))
	a.tool, a.args = "job_run", args
	return a
}

func list() action {
	return action{method: "GET", path: "/v1/jobs", tool: "job_list", args: map[string]any{}}
}

func kill(name string) action {
	return action{method: "DELETE", path: "/v1/jobs/" + name, tool: "job_kill", args: map[string]any{"name": name}}
}

func logs(name string, tail *int) action {
	a := action{method: "GET", path: "/v1/jobs/" + name + "/logs", tool: "job_logs", args: map[string]any{"name": name}}
	if tail != nil {
		a.path += "?tail=" + strconv.Itoa(*tail)
		a.args["tail"] = *tail
	}
	return a
}

func sshCertAction(key string) action {
	body, _ := json.Marshal(map[string]string{"public_key": key})
	return action{method: "POST", path: "/v1/ssh_certs", body: string(body), tool: "ssh_cert", args: map[string]any{"public_key": key}}
}

func ptr(n int) *int { return &n }

func TestActions(t *testing.T) {
	r := newRig(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	secret := map[string]any{"env": map[string]string{"TOKEN": "S3CRET"}, "cmd": []string{"x"}}

	cases := []struct {
		name   string
		token  string
		act    action
		want   int
		has    string
		hasNot string
		calls  map[string]int
	}{
		{"no bearer", "none", list(), 401, "invalid token", "", map[string]int{"List": 0}},
		{"another aud", "otheraud", list(), 401, "invalid token", "", map[string]int{"List": 0}},
		{"no owner", "noowner", list(), 403, "no owner", "", map[string]int{"List": 0}},
		{"images scope alone", "push", list(), 403, "jobs:write", "", map[string]int{"List": 0}},
		{"images scope on ssh", "push", sshCertAction(line), 403, "jobs:write", "", nil},
		{"run", "a", run("fresh", "a/app:1", secret), 200, `"name":"fresh"`, "S3CRET", map[string]int{"Run": 1}},
		{"run own image digest", "a", run("fresh", "a/app@sha256:"+strings.Repeat("0", 64), nil), 200, `"name":"fresh"`, "", map[string]int{"Run": 1}},
		{"run child path image", "a", run("fresh", "a/team/app:1", nil), 403, "image outside", "", map[string]int{"Run": 0}},
		{"run foreign image", "a", run("fresh", "b/app:1", nil), 403, "image outside", "", map[string]int{"Run": 0}},
		{"run sibling prefix image", "a", run("fresh", "ab/app:1", nil), 403, "image outside", "", map[string]int{"Run": 0}},
		{"run parent image", "a/b", run("fresh", "a/app:1", nil), 403, "image outside", "", map[string]int{"Run": 0}},
		{"run bad name", "a", run("BAD", "a/app:1", nil), 400, "invalid name", "", map[string]int{"Run": 0}},
		{"run bad image", "a", run("fresh", "app", nil), 400, "invalid image", "", map[string]int{"Run": 0}},
		{"run bad env key", "a", run("fresh", "a/app:1", map[string]any{"env": map[string]string{"1X": "v"}}), 400, "invalid env key", "", map[string]int{"Run": 0}},
		{"list a", "a", list(), 200, `"name":"hello"`, `"name":"other"`, nil},
		{"logs other folder", "a", logs("other", nil), 404, "no such job", "", map[string]int{"Logs": 0}},
		{"logs missing", "a", logs("nope", nil), 404, "no such job", "", map[string]int{"Logs": 0}},
		{"logs parent folder", "a/b", logs("hello", nil), 404, "no such job", "", map[string]int{"Logs": 0}},
		{"logs child folder", "a", logs("kid", nil), 200, "id-kid 100", "", map[string]int{"Logs": 1}},
		{"logs tail", "a", logs("hello", ptr(7)), 200, "id-hello 7", "", nil},
		{"logs tail 0", "a", logs("hello", ptr(0)), 400, "tail", "", map[string]int{"Logs": 0}},
		{"logs tail 1001", "a", logs("hello", ptr(1001)), 400, "tail", "", map[string]int{"Logs": 0}},
		{"kill other folder", "a", kill("other"), 404, "no such job", "", map[string]int{"Kill": 0}},
		{"kill sibling prefix", "a", kill("sibling"), 404, "no such job", "", map[string]int{"Kill": 0}},
		{"kill", "a", kill("hello"), 204, "", "", map[string]int{"Kill": 1}},
		{"ssh_cert", "a", sshCertAction(line), 200, `"known_host":"` + domain + " " + hostKey + `"`, "", nil},
		{"ssh_cert bad key", "a", sshCertAction("nonsense"), 400, "public_key", "", nil},
	}
	for _, c := range cases {
		for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
			t.Run(c.name+"/"+face, func(t *testing.T) {
				r.jobs.reset()
				status, body := call(t, r.tokens[c.token], c.act)
				if status != c.want {
					t.Fatalf("status %d, want %d: %s", status, c.want, body)
				}
				if c.has != "" && !strings.Contains(body, c.has) {
					t.Errorf("body %q lacks %q", body, c.has)
				}
				if face == "mcp" && c.has == job.ErrNotFound.Error() && body != c.has {
					t.Errorf("refusal text %q, want exactly %q", body, c.has)
				}
				if c.hasNot != "" && strings.Contains(body, c.hasNot) {
					t.Errorf("body %q holds %q", body, c.hasNot)
				}
				for name, n := range c.calls {
					if got := r.jobs.count(name); got != n {
						t.Errorf("%s calls %d, want %d", name, got, n)
					}
				}
			})
		}
	}

	t.Run("list is scoped and sorted", func(t *testing.T) {
		for token, want := range map[string]string{"a": "hello,kid", "a/b": "kid", "b": "other"} {
			_, body := r.rest(t, r.tokens[token], list())
			var got []job.Status
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, st := range got {
				names = append(names, st.Name)
			}
			if strings.Join(names, ",") != want {
				t.Errorf("%s sees %v, want %s", token, names, want)
			}
		}
		if _, body := r.rest(t, r.tokens["noowner"], list()); strings.Contains(body, "other") {
			t.Error("a caller without an owner sees jobs")
		}
	})

	t.Run("empty list is an array", func(t *testing.T) {
		r.jobs.mu.Lock()
		saved := r.jobs.jobs
		r.jobs.jobs = nil
		r.jobs.mu.Unlock()
		defer func() { r.jobs.mu.Lock(); r.jobs.jobs = saved; r.jobs.mu.Unlock() }()
		for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
			if _, body := call(t, r.tokens["a"], list()); strings.TrimSpace(body) != "[]" {
				t.Errorf("%s: %q", face, body)
			}
		}
	})

	t.Run("held and failures", func(t *testing.T) {
		for _, c := range []struct {
			err  error
			want int
			text string
		}{
			{job.ErrHeld, 409, job.ErrHeld.Error()},
			{fmt.Errorf("%w: manifest unknown", job.ErrPull), 400, "image pull failed: manifest unknown"},
			{fmt.Errorf("%w: failed to load /nonexistent", job.ErrStart), 500, "job start failed: failed to load /nonexistent"},
			{errors.New("docker exploded: secret detail"), 500, "internal error"},
		} {
			for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
				r.jobs.reset()
				r.jobs.runErr = c.err
				status, body := call(t, r.tokens["a"], run("fresh", "a/app:1", nil))
				if status != c.want || !strings.Contains(body, c.text) || strings.Contains(body, "secret detail") {
					t.Errorf("%s: %d %q", face, status, body)
				}
			}
		}
	})

	t.Run("rest body errors", func(t *testing.T) {
		for _, body := range []string{`{"image":"a/app:1","name":"x"}`, `{"image":"a/app:1","owner":"b"}`, `{"image":"a/app:1","bogus":1}`, `not json`, ``} {
			r.jobs.reset()
			if status, out := r.rest(t, r.tokens["a"], put("fresh", body)); status != 400 {
				t.Errorf("%q: %d %s", body, status, out)
			}
			if r.jobs.count("Run") != 0 {
				t.Errorf("%q reached Run", body)
			}
		}
		if status, _ := r.rest(t, r.tokens["a"], action{method: "GET", path: "/v1/jobs/hello/logs?tail=x"}); status != 400 {
			t.Errorf("tail=x: %d", status)
		}
		if status, _ := r.rest(t, r.tokens["a"], action{method: "POST", path: "/v1/ssh_certs", body: `{"public_key":"x","y":1}`}); status != 400 {
			t.Errorf("ssh_certs unknown field: %d", status)
		}
	})

	t.Run("ssh_cert answer", func(t *testing.T) {
		for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
			_, body := call(t, r.tokens["a/b"], sshCertAction(line))
			var out sshCert
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatal(err)
			}
			parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(out.Certificate))
			if err != nil {
				t.Fatalf("%s: %v", face, err)
			}
			cert, ok := parsed.(*ssh.Certificate)
			if !ok || cert.CriticalOptions["force-command"] != "exec /usr/local/bin/hive enter a/b" {
				t.Errorf("%s: certificate %+v", face, parsed)
			}
			if out.KnownHost != domain+" "+hostKey {
				t.Errorf("%s: known_host %q", face, out.KnownHost)
			}
		}
	})

	t.Run("mutations log one line", func(t *testing.T) {
		var buf bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
		defer slog.SetDefault(old)
		r.jobs.reset()
		r.rest(t, r.tokens["a"], run("fresh", "a/app:1", nil))
		r.rest(t, r.tokens["a"], kill("hello"))
		r.jobs.runErr = fmt.Errorf("%w: boom", job.ErrStart)
		r.rest(t, r.tokens["a"], run("bad", "a/app:1", nil))
		r.rest(t, r.tokens["a"], kill("other"))
		_, certBody := r.rest(t, r.tokens["a"], sshCertAction(line))
		r.rest(t, r.tokens["a"], list())
		var lines []map[string]any
		for _, l := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
			var m map[string]any
			dec := json.NewDecoder(bytes.NewReader(l))
			dec.UseNumber()
			if err := dec.Decode(&m); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, m)
		}
		if len(lines) != 5 {
			t.Fatalf("%d lines: %s", len(lines), buf.String())
		}
		want := []map[string]any{
			{"sub": "user:a", "owner": "a", "msg": "job_run", "job": "fresh", "image_id": "sha256:img"},
			{"sub": "user:a", "owner": "a", "msg": "job_kill", "job": "hello"},
			{"sub": "user:a", "owner": "a", "msg": "job_run", "job": "bad", "err": "job start failed: boom"},
			{"sub": "user:a", "owner": "a", "msg": "job_kill", "job": "other", "err": job.ErrNotFound.Error()},
			{"sub": "user:a", "owner": "a", "msg": "ssh_cert"},
		}
		for i, w := range want {
			for k, v := range w {
				if lines[i][k] != v {
					t.Errorf("line %d %s = %v, want %v", i, k, lines[i][k], v)
				}
			}
		}
		var issued sshCert
		if err := json.Unmarshal([]byte(certBody), &issued); err != nil {
			t.Fatal(err)
		}
		parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(issued.Certificate))
		if err != nil {
			t.Fatal(err)
		}
		cert := parsed.(*ssh.Certificate)
		if cert.KeyId != "user:a a" {
			t.Errorf("key id %q", cert.KeyId)
		}
		if got := fmt.Sprint(lines[4]["serial"]); got != strconv.FormatUint(cert.Serial, 10) || cert.Serial == 0 {
			t.Errorf("logged serial %s, certificate %d", got, cert.Serial)
		}
		if got := lines[4]["fingerprint"]; got != ssh.FingerprintSHA256(cert.Key) {
			t.Errorf("logged fingerprint %v, key %s", got, ssh.FingerprintSHA256(cert.Key))
		}
	})
}

func TestFaces(t *testing.T) {
	r := newRig(t)
	extra := map[string]any{"cmd": []string{"sh", "-c", "x"}, "env": map[string]string{"K": "v"}, "restart": true}
	var seen [2]job.Job
	for i, call := range []func(*testing.T, string, action) (int, string){r.rest, r.mcp} {
		r.jobs.reset()
		if status, body := call(t, r.tokens["a/b"], run("same", "a/b/app:2", extra)); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		seen[i] = r.jobs.lastRun
	}
	if !reflect.DeepEqual(seen[0], seen[1]) {
		t.Errorf("rest %+v, mcp %+v", seen[0], seen[1])
	}
	want := job.Job{Name: "same", Owner: "a/b", Image: "a/b/app:2", Cmd: []string{"sh", "-c", "x"}, Env: map[string]string{"K": "v"}, Restart: true}
	if !reflect.DeepEqual(seen[0], want) {
		t.Errorf("job %+v, want %+v", seen[0], want)
	}
}

func TestFacesRefuse(t *testing.T) {
	r := newRig(t)
	a := r.tokens["a"]
	user := newSigner(t)
	ca := newSigner(t)
	cert, err := signCert(ca, user.PublicKey(), auth.Caller{Sub: "s", Owner: "a", Expires: time.Now().Add(time.Hour)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	certLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))
	rsaLine := func(bits int) string {
		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			t.Fatal(err)
		}
		pub, err := ssh.NewPublicKey(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	}
	for name, key := range map[string]string{"certificate": certLine, "rsa 1024": rsaLine(1024)} {
		for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
			if status, body := call(t, a, sshCertAction(key)); status != 400 {
				t.Errorf("%s %s: %d %s", face, name, status, body)
			}
		}
	}
	if status, body := r.rest(t, a, sshCertAction(rsaLine(2048))); status != 200 {
		t.Errorf("rsa 2048: %d %s", status, body)
	}

	for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
		for _, extra := range []map[string]any{{"owner": "b"}, {"bogus": 1}} {
			if status, body := call(t, a, run("x", "a/app:1", extra)); status != 400 {
				t.Errorf("%s %v: %d %s", face, extra, status, body)
			}
		}
	}

	if status, body := r.rest(t, a, put("x", `{"image":"a/app:1"} {"image":"a/other:1"}`)); status != 400 || !strings.Contains(body, "trailing") {
		t.Errorf("trailing data: %d %s", status, body)
	}
	if status, body := r.rest(t, a, put("x", "{\"image\":\"a/app:1\"}\n")); status != 200 {
		t.Errorf("trailing newline: %d %s", status, body)
	}

	for _, m := range []string{"GET", "DELETE", "PUT"} {
		status, body := r.rest(t, a, action{method: m, path: "/mcp"})
		if status != 405 || !strings.HasPrefix(body, `{"error":`) {
			t.Errorf("%s /mcp: %d %s", m, status, body)
		}
	}
	big := strings.Repeat("x", maxBody+1)
	if status, _ := r.rest(t, a, action{method: "POST", path: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"` + big + `"}`}); status == 200 {
		t.Errorf("oversize /mcp body accepted")
	}

	req, err := http.NewRequest("GET", r.url+"/v1/jobs", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "bEaReR "+a)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("lower-case scheme: %d", resp.StatusCode)
	}
	for _, header := range []string{"", "Basic " + a, "Bearer"} {
		req.Header.Set("Authorization", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%q: %d %q", header, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

func TestTLS(t *testing.T) {
	r := newRig(t)
	ask := func(name string) int {
		status, _ := r.rest(t, "", action{method: "GET", path: "/internal/tls?domain=" + name})
		return status
	}
	for _, c := range []struct {
		name string
		want int
		gets int
	}{
		{"hello." + domain, 200, 1},
		{"nope." + domain, 404, 1},
		{domain, 404, 0},
		{"a.b." + domain, 404, 1},
		{"Bad_Label." + domain, 404, 1},
		{"-x." + domain, 404, 1},
		{"hello.other.test", 404, 0},
		{"", 404, 0},
	} {
		r.jobs.reset()
		if got := ask(c.name); got != c.want {
			t.Errorf("%q: %d, want %d", c.name, got, c.want)
		}
		if got := r.jobs.count("Get"); got != c.gets {
			t.Errorf("%q: %d Get calls, want %d", c.name, got, c.gets)
		}
	}
	r.jobs.reset()
	r.jobs.getErr = errors.New("docker down")
	if got := ask("hello." + domain); got != 404 {
		t.Errorf("Get error: %d", got)
	}
	if status, body := r.rest(t, "", action{method: "GET", path: "/health"}); status != 200 || body != "ok" {
		t.Errorf("health %d %q", status, body)
	}
}

// TestKeySetOutageRecovers sends a valid token while the key set URL answers
// 503 and expects it accepted as soon as the URL answers again.
func TestKeySetOutageRecovers(t *testing.T) {
	iss := authtest.NewIssuer()
	var up atomic.Bool
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			http.Error(w, "authd is restarting", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(iss.JWKS())
	}))
	defer keys.Close()
	v, err := auth.NewVerifier(keys.URL, "hive.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&Server{Verify: v, Domain: "hive.test",
		Jobs: &fakeJobs{jobs: map[string]job.Status{}, calls: map[string]int{}}}).Handler())
	defer srv.Close()
	tok := iss.Token("sub", "a", "hive.test", []string{"jobs:write"}, time.Hour)
	list := func() (int, string) {
		req, err := http.NewRequest("GET", srv.URL+"/v1/jobs", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	list()
	up.Store(true)
	if code, body := list(); code != http.StatusOK {
		t.Errorf("the key set is back and the valid token gets %d %s", code, body)
	}
}

func TestRunRefusesNull(t *testing.T) {
	r := newRig(t)
	a := r.tokens["a"]
	for name, extra := range map[string]map[string]any{
		"env":     {"env": map[string]any{"REGION": nil}},
		"cmd":     {"cmd": []any{"report", nil}},
		"restart": {"restart": nil},
	} {
		for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
			r.jobs.reset()
			if status, body := call(t, a, run("fresh", "a/app:1", extra)); status != 400 || r.jobs.count("Run") != 0 {
				t.Errorf("%s null %s: %d %s, Run calls %d", face, name, status, body, r.jobs.count("Run"))
			}
		}
	}
	valid := map[string]any{"env": map[string]any{"REGION": "", "NOTE": "null"}, "cmd": []any{"", "null"}, "restart": false}
	for face, call := range map[string]func(*testing.T, string, action) (int, string){"rest": r.rest, "mcp": r.mcp} {
		r.jobs.reset()
		if status, body := call(t, a, run("fresh", "a/app:1", valid)); status != 200 || r.jobs.count("Run") != 1 {
			t.Errorf("%s valid values: %d %s", face, status, body)
		}
	}
}

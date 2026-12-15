package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kronael/hive/api"
	"github.com/kronael/hive/job"
)

const sshCA = "/srv/key/hive/ssh_ca"

type sshID struct {
	key, cert, known string
}

func keygen(t *testing.T, dir string) string {
	t.Helper()
	key := filepath.Join(dir, "k")
	must(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key)
	return key
}

func (b *box) issue(t *testing.T, tok string) sshID {
	t.Helper()
	dir := t.TempDir()
	key := keygen(t, dir)
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"public_key": strings.TrimSpace(string(pub))})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Certificate string `json:"certificate"`
		KnownHost   string `json:"known_host"`
	}
	if err := json.Unmarshal([]byte(b.call(t, 200, "POST", "/v1/ssh_certs", bearer(tok), string(body))), &out); err != nil {
		t.Fatal(err)
	}
	id := sshID{key: key, cert: filepath.Join(dir, "cert.pub"), known: filepath.Join(dir, "known_hosts")}
	if err := os.WriteFile(id.cert, []byte(out.Certificate), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id.known, []byte(strings.TrimSpace(out.KnownHost)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return id
}

func (id sshID) cmd(extra []string, remote ...string) *exec.Cmd {
	args := []string{"-F", "none", "-i", id.key, "-o", "IdentitiesOnly=yes",
		"-o", "UserKnownHostsFile=" + id.known, "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes", "-o", "ConnectTimeout=20"}
	if id.cert != "" {
		args = append(args, "-o", "CertificateFile="+id.cert)
	}
	args = append(args, extra...)
	args = append(args, "hive@"+e2eDomain)
	return exec.Command("ssh", append(args, remote...)...)
}

func (id sshID) run(extra []string, remote ...string) (string, int) {
	out, err := id.cmd(extra, remote...).CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	return strings.TrimSpace(string(out)), code
}

func TestSSH(t *testing.T) {
	b := setup(t)
	idA := b.issue(t, b.tok["a.token"])

	t.Run("enter", func(t *testing.T) {
		want := must(t, "docker", "inspect", "-f", "{{.Config.Hostname}}", "hive-hello")
		if got, code := idA.run(nil, "hello", "hostname"); got != want || code != 0 {
			t.Fatalf("hostname: %q (exit %d), want %q", got, code, want)
		}
	})
	t.Run("session_dies_with_client", func(t *testing.T) {
		sessionEnds(t, idA, func(cmd *exec.Cmd, _ string) { _ = cmd.Process.Kill() })
	})
	t.Run("session_dies_with_sshd", func(t *testing.T) {
		sessionEnds(t, idA, func(_ *exec.Cmd, pid string) {
			must(t, "kill", "-9", must(t, "ps", "-o", "ppid=", "-p", pid))
		})
	})
	t.Run("audit_line", func(t *testing.T) {
		since := time.Now().Add(-time.Second)
		if got, code := idA.run(nil, "hello", "echo", "audited"); got != "audited" || code != 0 {
			t.Fatalf("echo: %q (exit %d)", got, code)
		}
		err := waitFor(30*time.Second, func() error {
			for _, m := range journal(t, since, "hive") {
				msg, _ := m["MESSAGE"].(string)
				var rec map[string]any
				if json.Unmarshal([]byte(msg), &rec) != nil || rec["msg"] != "job_enter" || rec["command"] != "echo audited" {
					continue
				}
				if fmt.Sprint(m["SYSLOG_FACILITY"]) != "19" || rec["owner"] != "a" || rec["job"] != "hello" {
					return fmt.Errorf("audit line: facility %v, %s", m["SYSLOG_FACILITY"], msg)
				}
				if ppid, _ := rec["ppid"].(float64); ppid < 2 {
					return fmt.Errorf("audit line lacks ppid: %s", msg)
				}
				conn := strings.Fields(fmt.Sprint(rec["ssh_connection"]))
				if len(conn) != 4 {
					return fmt.Errorf("audit line lacks ssh_connection: %s", msg)
				}
				if !strings.Contains(must(t, "journalctl", "-u", "ssh", "--no-pager", "--since", "@"+strconv.FormatInt(since.Unix(), 10)), "Accepted publickey for hive from "+conn[0]+" port "+conn[1]+" ") {
					return fmt.Errorf("no sshd accept line for %v", conn)
				}
				return nil
			}
			return fmt.Errorf("no job_enter line since the test began")
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("audit_refusal", func(t *testing.T) {
		since := time.Now().Add(-time.Second)
		if _, code := idA.run(nil, "nojob", "true"); code == 0 {
			t.Fatal("enter of a missing job succeeded")
		}
		err := waitFor(30*time.Second, func() error {
			for _, m := range journal(t, since, "hive") {
				msg, _ := m["MESSAGE"].(string)
				var rec map[string]any
				if json.Unmarshal([]byte(msg), &rec) == nil && rec["msg"] == "job_enter" && rec["job"] == "nojob" && rec["err"] != nil && rec["ssh_connection"] != "" {
					return nil
				}
			}
			return fmt.Errorf("no job_enter refusal line since the test began")
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("other_host_key", func(t *testing.T) {
		other := keygen(t, t.TempDir())
		pub, err := os.ReadFile(other + ".pub")
		if err != nil {
			t.Fatal(err)
		}
		bad := idA
		bad.known = filepath.Join(t.TempDir(), "known_hosts")
		if err := os.WriteFile(bad.known, []byte(e2eDomain+" "+string(pub)), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, code := bad.run(nil, "hello", "hostname"); code == 0 {
			t.Fatalf("a wrong host key was accepted: %q", got)
		}
	})
	t.Run("other_owner", func(t *testing.T) {
		idB := b.issue(t, b.tok["b.token"])
		if got, code := idB.run(nil, "hello", "hostname"); got != "no such job" || code != 1 {
			t.Fatalf("b: %q (exit %d)", got, code)
		}
	})
	t.Run("plain_key", func(t *testing.T) {
		plain := idA
		plain.key, plain.cert = keygen(t, t.TempDir()), ""
		if got, code := plain.run(nil, "hello", "hostname"); code == 0 {
			t.Fatalf("a plain key was accepted: %q", got)
		}
	})
	t.Run("expired_certificate", func(t *testing.T) {
		old := idA
		old.key = keygen(t, t.TempDir())
		must(t, "ssh-keygen", "-q", "-s", sshCA, "-I", "expired", "-n", "hive", "-V", "-2h:-1h",
			"-O", "clear", "-O", "permit-pty", "-O", "force-command=exec /usr/local/bin/hive enter a", old.key+".pub")
		old.cert = old.key + "-cert.pub"
		if got, code := old.run(nil, "hello", "hostname"); code == 0 {
			t.Fatalf("an expired certificate was accepted: %q", got)
		}
	})
	t.Run("forwarding", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		cmd := idA.cmd([]string{"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:22", port)}, "hello", "sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		var conn net.Conn
		err = waitFor(20*time.Second, func() (err error) {
			conn, err = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			return err
		})
		if err != nil {
			t.Fatalf("ssh -L does not listen: %v", err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if line, _ := bufio.NewReader(conn).ReadString('\n'); strings.HasPrefix(line, "SSH-") {
			t.Fatalf("-L forwarded to sshd: %q", line)
		}
	})
	t.Run("push_token_refused", func(t *testing.T) {
		b.call(t, 403, "POST", "/v1/ssh_certs", bearer(b.tok["a.push_token"]), `{"public_key":"x"}`)
	})
}

func sessionEnds(t *testing.T, id sshID, end func(cmd *exec.Cmd, execPID string)) {
	t.Helper()
	cid := must(t, "docker", "inspect", "-f", "{{.Id}}", "hive-hello")
	cmd := id.cmd(nil, "hello", "sleep", "100000")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	execs := func() string {
		out, _ := sh("", "pgrep", "-f", "^/usr/bin/docker exec -i "+cid)
		return strings.TrimSpace(out)
	}
	var pid string
	if err := waitFor(20*time.Second, func() error {
		if pid = execs(); pid == "" {
			return fmt.Errorf("no docker exec of the session yet")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	end(cmd, pid)
	if err := waitFor(10*time.Second, func() error {
		if pids := execs(); pids != "" {
			return fmt.Errorf("docker exec outlives its session: %s", pids)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func journal(t *testing.T, since time.Time, tag string) []map[string]any {
	t.Helper()
	out := must(t, "journalctl", "-t", tag, "-o", "json", "--no-pager", "--since", "@"+strconv.FormatInt(since.Unix(), 10))
	var lines []map[string]any
	for _, l := range strings.Split(out, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			lines = append(lines, m)
		}
	}
	return lines
}

func TestLogs(t *testing.T) {
	b := setup(t)
	since := time.Now().Add(-time.Second)
	b.killLater(t, "logs")
	b.run(t, b.tok["a.token"], "logs", job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})

	t.Run("job_line_facility", func(t *testing.T) {
		err := waitFor(30*time.Second, func() error {
			for _, m := range journal(t, since, "hive-logs") {
				if m["MESSAGE"] == "started" && fmt.Sprint(m["SYSLOG_FACILITY"]) == "19" {
					return nil
				}
			}
			return fmt.Errorf("no line `started` with facility 19 since the test began")
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("mutation_line", func(t *testing.T) {
		err := waitFor(30*time.Second, func() error {
			for _, m := range journal(t, since, "hive") {
				msg, _ := m["MESSAGE"].(string)
				var rec map[string]any
				if json.Unmarshal([]byte(msg), &rec) != nil || rec["job"] != "logs" {
					continue
				}
				if rec["msg"] != "job_run" {
					return fmt.Errorf("mutation line names another action: %s", msg)
				}
				for _, k := range []string{"sub", "owner", "job", "image_id"} {
					if s, _ := rec[k].(string); s == "" {
						return fmt.Errorf("mutation line lacks %s: %s", k, msg)
					}
				}
				return nil
			}
			return fmt.Errorf("no mutation line for job logs since the test began")
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func rssKiB(t *testing.T, pid string) int {
	t.Helper()
	f, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(f), "\n") {
		if rest, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			n, err := strconv.Atoi(strings.Fields(rest)[0])
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("no VmRSS for pid %s", pid)
	return 0
}

func cpuTicks(t *testing.T, pid string) int {
	t.Helper()
	f, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	s := string(f)
	fields := strings.Fields(s[strings.LastIndex(s, ")")+2:])
	u, err1 := strconv.Atoi(fields[11])
	k, err2 := strconv.Atoi(fields[12])
	if err1 != nil || err2 != nil {
		t.Fatalf("stat of pid %s: %v %v", pid, err1, err2)
	}
	return u + k
}

func TestBudget(t *testing.T) {
	const (
		hiveRSSKiB = 20 * 1024
		hiveCPUms  = 50
		boxRSSKiB  = 130 * 1024
		startP50ms = 1000
		clockTick  = 10 // ms per tick at CLK_TCK 100
	)
	b := setup(t)
	hivePID := must(t, "systemctl", "show", "-p", "MainPID", "--value", "hive")
	caddy := must(t, "docker", "inspect", "-f", "{{.State.Pid}}", "hivebox-proxy")
	registry := must(t, "docker", "inspect", "-f", "{{.State.Pid}}", "hivebox-registry")

	cpu0 := cpuTicks(t, hivePID)
	time.Sleep(60 * time.Second)
	hiveRSS := rssKiB(t, hivePID)
	hiveCPU := (cpuTicks(t, hivePID) - cpu0) * clockTick
	boxRSS := hiveRSS + rssKiB(t, caddy) + rssKiB(t, registry)
	fmt.Printf("budget hive_rss_kib=%d\n", hiveRSS)
	fmt.Printf("budget hive_cpu_ms=%d\n", hiveCPU)
	fmt.Printf("budget box_rss_kib=%d\n", boxRSS)
	if hiveRSS > hiveRSSKiB {
		t.Errorf("hive_rss_kib=%d over %d", hiveRSS, hiveRSSKiB)
	}
	if hiveCPU > hiveCPUms {
		t.Errorf("hive_cpu_ms=%d over %d", hiveCPU, hiveCPUms)
	}
	if boxRSS > boxRSSKiB {
		t.Errorf("box_rss_kib=%d over %d", boxRSS, boxRSSKiB)
	}

	a := b.tok["a.token"]
	b.killLater(t, "bench")
	var took []int
	for i := 0; i < 20; i++ {
		start := time.Now()
		s := b.run(t, a, "bench", job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})
		took = append(took, int(time.Since(start).Milliseconds()))
		if s.State != "running" {
			t.Fatalf("run %d: state %q", i, s.State)
		}
	}
	sort.Ints(took)
	p50 := took[len(took)/2]
	fmt.Printf("budget start_ms_p50=%d\n", p50)
	if p50 > startP50ms {
		t.Errorf("start_ms_p50=%d over %d", p50, startP50ms)
	}
}

func TestSessionCap(t *testing.T) {
	b := setup(t)
	a := b.tok["a.token"]
	idA := b.issue(t, a)
	b.killLater(t, "cap")
	spec := job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true}
	b.run(t, a, "cap", spec)
	var sessions []*exec.Cmd
	for i := range api.MaxSessions {
		cmd := idA.cmd(nil, "cap", "sleep", "100000")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, cmd)
		// sshd drops unauthenticated connections past MaxStartups, so open one at a time
		err := waitFor(30*time.Second, func() error {
			if got := must(t, "docker", "inspect", "-f", "{{len .ExecIDs}}", "hive-cap"); got != strconv.Itoa(i+1) {
				return fmt.Errorf("%s execs, want %d", got, i+1)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, c := range sessions {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	})
	refused := func() error {
		out, code := idA.run(nil, "cap", "true")
		if code != 1 || !strings.Contains(out, "too many sessions") {
			return fmt.Errorf("17th session: %q (exit %d), want too many sessions (exit 1)", out, code)
		}
		return nil
	}
	if err := refused(); err != nil {
		t.Fatal(err)
	}
	for _, c := range sessions {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	time.Sleep(5 * time.Second)
	if err := refused(); err != nil {
		t.Fatalf("after the clients left: %v", err)
	}
	b.run(t, a, "cap", spec)
	if out, code := idA.run(nil, "cap", "echo", "again"); out != "again" || code != 0 {
		t.Fatalf("session after a rerun: %q (exit %d)", out, code)
	}
}

// TestDisconnect runs last: its many unauthenticated hangups make sshd refuse
// the source address for a while.
func TestDisconnect(t *testing.T) {
	b := setup(t)
	idA := b.issue(t, b.tok["a.token"])
	b.killLater(t, "disc")
	b.run(t, b.tok["a.token"], "disc", job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})
	cid := must(t, "docker", "inspect", "-f", "{{.Id}}", "hive-disc")
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 25 {
				cmd := idA.cmd(nil, "disc", "sleep", "60")
				if cmd.Start() != nil {
					continue
				}
				time.Sleep(time.Duration(50+(w*25+i)*3%550) * time.Millisecond)
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()
	}
	wg.Wait()
	time.Sleep(5 * time.Second)
	out, _ := sh("", "pgrep", "-f", "^/usr/bin/docker exec -i "+cid)
	for _, pid := range strings.Fields(out) {
		if ppid, _ := sh("", "ps", "-o", "ppid=", "-p", pid); strings.TrimSpace(ppid) == "1" {
			t.Errorf("docker exec %s outlived its session", pid)
		}
	}
}

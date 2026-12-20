package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kronael/hive/job"
)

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
	var took []int
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("bench%d", i)
		b.killLater(t, name)
		start := time.Now()
		s := b.run(t, a, name, job.Job{Image: "a/hello:1", Cmd: []string{"sh", "-c", hello}, Restart: true})
		took = append(took, int(time.Since(start).Milliseconds()))
		if s.State != "running" {
			t.Fatalf("run %d: state %q", i, s.State)
		}
		b.call(t, 204, "DELETE", "/v1/jobs/"+name, bearer(a), "")
	}
	sort.Ints(took)
	p50 := took[len(took)/2]
	fmt.Printf("budget start_ms_p50=%d\n", p50)
	if p50 > startP50ms {
		t.Errorf("start_ms_p50=%d over %d", p50, startP50ms)
	}
}

func TestLogTextBoundary(t *testing.T) {
	setup(t)
	d, err := job.NewDocker(t.Context(), dockerConfig())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("text-%d", time.Now().UnixNano())
	cmd := []string{"awk", `BEGIN { printf "é%02045d\n", 0; for(i=1;i<512;i++) printf "%02047d\n", i; print "" }`}
	st, err := d.Run(t.Context(), job.Job{Name: name, Owner: "a", Image: "a/hello:1", Cmd: cmd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := d.Kill(ctx, st); err != nil {
			t.Errorf("cleanup %s: %v", name, err)
		}
	})
	if out, err := exec.Command("docker", "wait", st.ID).CombinedOutput(); err != nil || string(out) != "0\n" {
		t.Fatalf("docker wait: %v %q", err, out)
	}
	full, err := exec.Command("docker", "logs", st.ID).CombinedOutput()
	if err != nil || len(full) != (1<<20)+1 || !utf8.Valid(full) || !bytes.HasPrefix(full, []byte("é")) {
		t.Fatalf("docker source: %d bytes, valid=%t, err=%v", len(full), utf8.Valid(full), err)
	}
	got, err := d.Logs(t.Context(), st.ID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(got) || got != string(full[len("é"):]) {
		t.Fatalf("Docker %d bytes, valid text; hive %d bytes, valid=%t", len(full), len(got), utf8.ValidString(got))
	}
}

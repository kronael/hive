package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

func TestMCP(t *testing.T) {
	r := newRig(t)

	t.Run("gate statuses are HTTP", func(t *testing.T) {
		for token, want := range map[string]int{"none": 401, "otheraud": 401, "noowner": 403, "push": 403} {
			if status, body := r.rpc(t, r.tokens[token], "tools/list", map[string]any{}); status != want {
				t.Errorf("%s: %d %s", token, status, body)
			}
		}
	})

	t.Run("tools", func(t *testing.T) {
		status, body := r.rpc(t, r.tokens["a"], "tools/list", map[string]any{})
		if status != http.StatusOK {
			t.Fatalf("%d %s", status, body)
		}
		var res struct {
			Result struct {
				Tools []struct {
					Name        string `json:"name"`
					InputSchema struct {
						Type       string         `json:"type"`
						Properties map[string]any `json:"properties"`
					} `json:"inputSchema"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range res.Result.Tools {
			names = append(names, tool.Name)
			if tool.InputSchema.Type != "object" {
				t.Errorf("%s has no input schema", tool.Name)
			}
		}
		slices.Sort(names)
		want := []string{"job_kill", "job_list", "job_logs", "job_run", "ssh_cert"}
		if !slices.Equal(names, want) {
			t.Errorf("tools %v, want %v", names, want)
		}
	})
}

func TestMCPSchemas(t *testing.T) {
	r := newRig(t)
	status, body := r.rpc(t, r.tokens["a"], "tools/list", map[string]any{})
	var res struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					AdditionalProperties *bool                     `json:"additionalProperties"`
					Properties           map[string]map[string]any `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &res); err != nil || status != http.StatusOK {
		t.Fatalf("tools/list: %d %v", status, err)
	}
	calls := map[string]action{
		"job_run":  run("hello", "a/app:1", nil),
		"job_list": list(), "job_kill": kill("hello"), "job_logs": logs("hello", nil),
		"ssh_cert": sshCertAction(string(ssh.MarshalAuthorizedKey(r.hostCA))),
	}
	for _, tool := range res.Result.Tools {
		t.Run(tool.Name, func(t *testing.T) {
			if p := tool.InputSchema.AdditionalProperties; p == nil || *p {
				t.Error("schema allows extra fields")
			}
			a := calls[tool.Name]
			a.args["note"] = "poll"
			if status, msg := r.mcp(t, r.tokens["a"], a); status != 400 || !strings.Contains(msg, "unknown field") {
				t.Errorf("extra field: %d %s", status, msg)
			}
		})
		if tool.Name == "job_logs" {
			tail := tool.InputSchema.Properties["tail"]
			if tail["minimum"] != float64(1) || tail["maximum"] != float64(maxTail) || tail["multipleOf"] != float64(1) {
				t.Errorf("tail schema %v", tail)
			}
		}
	}
}

func TestMCPListRefusesFilter(t *testing.T) {
	r := newRig(t)
	r.jobs.reset()
	status, body := r.mcp(t, r.tokens["a"], action{tool: "job_list", args: map[string]any{"name": "hello"}})
	if status != 400 || r.jobs.count("List") != 0 {
		t.Errorf("filter: %d %s, List calls %d", status, body, r.jobs.count("List"))
	}
	if status, body := r.mcp(t, r.tokens["a"], list()); status != 200 {
		t.Errorf("list: %d %s", status, body)
	}
}

func TestMCPMissingName(t *testing.T) {
	r := newRig(t)
	for _, tool := range []string{"job_logs", "job_kill"} {
		t.Run(tool, func(t *testing.T) {
			r.jobs.reset()
			status, body := r.mcp(t, r.tokens["a"], action{tool: tool, args: map[string]any{}})
			if status != 400 || r.jobs.count("Get") != 0 {
				t.Errorf("%d %s, Get calls %d; want 400 before lookup", status, body, r.jobs.count("Get"))
			}
		})
	}
}

// Needs docker, runsc and HIVE_E2E_ARM_TAR: a tar holding the arm64 executable /probe.
func TestAppPlatformMismatch(t *testing.T) {
	rootfs := os.Getenv("HIVE_E2E_ARM_TAR")
	if testing.Short() || rootfs == "" || runtime.GOARCH != "amd64" {
		t.Skip("needs the e2e host and an arm64 rootfs tar")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	reg := docker("run", "--rm", "-d", "-p", "127.0.0.1::5000", "registry:3.1.4")
	t.Cleanup(func() { docker("stop", "-t", "2", reg) })
	addr := docker("port", reg, "5000/tcp")
	ready := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get("http://" + addr + "/v2/")
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == 200 {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("registry did not become ready: %s", docker("logs", reg))
	}
	name := fmt.Sprintf("platform-%d", time.Now().UnixNano())
	ref := "a/" + name + ":1"
	full := addr + "/" + ref
	docker("import", "--platform", "linux/arm64", "--change", `CMD ["/probe"]`, rootfs, full)
	t.Cleanup(func() { docker("image", "rm", full) })
	docker("push", full)
	d, err := job.NewDocker(t.Context(), job.Config{Network: "hive", Registry: addr, Runtime: "runsc"})
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Server{Jobs: d}).mcpHandler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), callerKey{}, auth.Caller{Owner: "a", Sub: "e2e"})
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(server.Close)
	r := &rig{url: server.URL}
	runCode, runMsg := r.mcp(t, "", run(name, ref, nil))
	if runCode == 200 {
		t.Cleanup(func() { r.mcp(t, "", kill(name)) })
	}
	logCode, logMsg := r.mcp(t, "", logs(name, nil))
	doc, err := os.ReadFile("../arizuko/skills/ship/app.md")
	if err != nil {
		t.Fatal(err)
	}
	develop, _, _ := strings.Cut(string(doc), "Bind the HTTP server")
	tool, diagnostic := "`hive_job_logs`", logMsg
	if strings.Contains(develop, "`hive_job_run`") {
		tool, diagnostic = "`hive_job_run`", runMsg
	}
	if !strings.Contains(develop, tool) || !strings.Contains(strings.ToLower(diagnostic), "exec format") {
		t.Fatalf("recipe names %s; job_run: %d %s\njob_logs: %d %s", tool, runCode, runMsg, logCode, logMsg)
	}
}

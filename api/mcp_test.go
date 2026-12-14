package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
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

	t.Run("refusal is an error result", func(t *testing.T) {
		status, text := r.mcp(t, r.tokens["a"], kill("other"))
		if status != 404 || text != "no such job" {
			t.Errorf("%d %q", status, text)
		}
	})
}

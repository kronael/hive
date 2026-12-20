package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/kronael/hive/job"
)

type runArgs struct {
	Name string `json:"name"`
	job.Job
}

type nameArgs struct {
	Name string `json:"name"`
}

type logsArgs struct {
	nameArgs
	Tail *int `json:"tail"`
}

type certArgs struct {
	PublicKey string `json:"public_key"`
}

func (s *Server) mcpHandler() http.Handler {
	m := server.NewMCPServer("hive", "1")
	name := mcp.WithString("name", mcp.Required(), mcp.Description("job name"))
	strict := mcp.WithSchemaAdditionalProperties(false)
	m.AddTool(mcp.NewTool("job_run",
		mcp.WithDescription("Run a job, or replace the job of that name"),
		name,
		strict,
		mcp.WithString("image", mcp.Required(), mcp.Description("image under your owner path, with a tag or digest")),
		mcp.WithArray("cmd", mcp.WithStringItems(), mcp.Description("command and arguments")),
		mcp.WithObject("env", mcp.AdditionalProperties(map[string]any{"type": "string"}), mcp.Description("environment")),
		mcp.WithBoolean("restart", mcp.Description("restart the job when it exits")),
	), tool(func(ctx context.Context, req mcp.CallToolRequest) (any, error) {
		var a runArgs
		if err := bind(req, &a); err != nil {
			return nil, &refusal{http.StatusBadRequest, err.Error()}
		}
		a.Job.Name = a.Name
		return s.run(ctx, caller(ctx), a.Job)
	}))
	m.AddTool(mcp.NewTool("job_list",
		mcp.WithDescription("List your jobs with their state"),
		mcp.WithReadOnlyHintAnnotation(true),
		strict,
	), tool(func(ctx context.Context, req mcp.CallToolRequest) (any, error) {
		if err := bind(req, &struct{}{}); err != nil {
			return nil, &refusal{http.StatusBadRequest, err.Error()}
		}
		return s.list(ctx, caller(ctx))
	}))
	m.AddTool(mcp.NewTool("job_kill",
		mcp.WithDescription("Remove a job, its data and its name"),
		name,
		strict,
	), tool(func(ctx context.Context, req mcp.CallToolRequest) (any, error) {
		var a nameArgs
		if err := bind(req, &a); err != nil {
			return nil, &refusal{http.StatusBadRequest, err.Error()}
		}
		return s.kill(ctx, caller(ctx), a.Name)
	}))
	m.AddTool(mcp.NewTool("job_logs",
		mcp.WithDescription("Last log lines of a job"),
		mcp.WithReadOnlyHintAnnotation(true),
		name,
		strict,
		mcp.WithNumber("tail", mcp.Min(1), mcp.Max(maxTail), mcp.MultipleOf(1), mcp.Description("lines, 1 to 1000, default 100")),
	), tool(func(ctx context.Context, req mcp.CallToolRequest) (any, error) {
		var a logsArgs
		if err := bind(req, &a); err != nil {
			return nil, &refusal{http.StatusBadRequest, err.Error()}
		}
		tail := defaultTail
		if a.Tail != nil {
			tail = *a.Tail
		}
		return s.logs(ctx, caller(ctx), a.Name, tail)
	}))
	m.AddTool(mcp.NewTool("ssh_cert",
		mcp.WithDescription("Sign an SSH certificate for a public key and return the server's host key line"),
		strict,
		mcp.WithString("public_key", mcp.Required(), mcp.Description("one authorized_keys line")),
	), tool(func(ctx context.Context, req mcp.CallToolRequest) (any, error) {
		var a certArgs
		if err := bind(req, &a); err != nil {
			return nil, &refusal{http.StatusBadRequest, err.Error()}
		}
		return s.sshCert(caller(ctx), a.PublicKey)
	}))
	h := server.NewStreamableHTTPServer(m,
		server.WithStateLess(true),
		server.WithDisableStreaming(true),
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		h.ServeHTTP(w, r)
	})
}

func bind(req mcp.CallToolRequest, v any) error {
	// Arguments decoded from JSON always marshal.
	raw, _ := json.Marshal(req.GetRawArguments())
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func tool(act func(context.Context, mcp.CallToolRequest) (any, error)) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		out, err := act(ctx, req)
		if err != nil {
			f := failure(err)
			return mcp.NewToolResultError(fmt.Sprintf("%d %s", f.status, f.text)), nil
		}
		switch v := out.(type) {
		case nil:
			return mcp.NewToolResultText("ok"), nil
		case string:
			return mcp.NewToolResultText(v), nil
		}
		body, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return mcp.NewToolResultText(string(body)), nil
	}
}

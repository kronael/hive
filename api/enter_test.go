package api

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kronael/hive/job"
)

type fakeEnter struct {
	jobs  map[string]job.Status
	boom  error
	execs map[string]int
}

func (f fakeEnter) Get(_ context.Context, name string) (job.Status, error) {
	if name == "boom" {
		return job.Status{}, f.boom
	}
	st, ok := f.jobs[name]
	if !ok {
		return job.Status{}, job.ErrNotFound
	}
	return st, nil
}

func (f fakeEnter) Execs(_ context.Context, id string) (int, error) { return f.execs[id], nil }

func TestEnter(t *testing.T) {
	jobs := map[string]job.Status{
		"web":   {ID: "c1", Name: "web", Owner: "acme/team"},
		"other": {ID: "c2", Name: "other", Owner: "acme2"},
		"deep":  {ID: "c3", Name: "deep", Owner: "acme/team/sub"},
		"busy":  {ID: "c4", Name: "busy", Owner: "acme/team"},
	}
	boom := errors.New("docker down")
	store := fakeEnter{jobs: jobs, boom: boom, execs: map[string]int{"c1": MaxSessions - 1, "c2": MaxSessions, "c4": MaxSessions + 3}}
	docker := "/usr/bin/docker"
	cases := []struct {
		name     string
		owner    string
		original string
		tty      bool
		want     []string
		err      string
	}{
		{"shell", "acme/team", "web", false, []string{docker, "exec", "-i", "c1", "sh"}, ""},
		{"shell tty", "acme/team", "web", true, []string{docker, "exec", "-i", "-t", "c1", "sh"}, ""},
		{"command", "acme/team", "web hostname", false, []string{docker, "exec", "-i", "c1", "sh", "-c", "hostname"}, ""},
		{"command tty", "acme/team", "web ls -l", true, []string{docker, "exec", "-i", "-t", "c1", "sh", "-c", "ls -l"}, ""},
		{"trailing space is an empty command", "acme/team", "web ", false, []string{docker, "exec", "-i", "c1", "sh"}, ""},
		{"metacharacters stay one element", "acme/team", `web echo "a b"; $(id) 'x'`, false,
			[]string{docker, "exec", "-i", "c1", "sh", "-c", `echo "a b"; $(id) 'x'`}, ""},
		{"child subtree", "acme/team", "deep", false, []string{docker, "exec", "-i", "c3", "sh"}, ""},
		{"parent is outside", "acme/team/sub", "web", false, nil, "no such job"},
		{"sibling prefix is outside", "acme", "other", false, nil, "no such job"},
		{"missing", "acme/team", "gone", false, nil, "no such job"},
		{"empty job", "acme/team", "", false, nil, "no job given"},
		{"leading space is an empty job", "acme/team", " web", false, nil, "no job given"},
		{"bad owner", "Acme", "web", false, nil, "invalid owner"},
		{"empty owner", "", "web", false, nil, "invalid owner"},
		{"owner with dotdot", "acme/../x", "web", false, nil, "invalid owner"},
		{"full job", "acme2", "other", false, nil, "too many sessions"},
		{"over full job", "acme/team", "busy", false, nil, "too many sessions"},
		{"store failure", "acme/team", "boom", false, nil, "docker down"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name, command, _ := strings.Cut(c.original, " ")
			got, err := EnterCommand(t.Context(), store, c.owner, name, command, c.tty)
			if c.err != "" {
				if err == nil || err.Error() != c.err {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				if got != nil {
					t.Fatalf("argv %v with an error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("argv %q, want %q", got, c.want)
			}
		})
	}
}

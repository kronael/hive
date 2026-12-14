package api

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/kronael/hive/job"
)

func TestEnter(t *testing.T) {
	jobs := map[string]job.Status{
		"web":   {ID: "c1", Name: "web", Owner: "acme/team"},
		"other": {ID: "c2", Name: "other", Owner: "acme2"},
		"deep":  {ID: "c3", Name: "deep", Owner: "acme/team/sub"},
	}
	boom := errors.New("docker down")
	get := func(_ context.Context, name string) (job.Status, error) {
		if name == "boom" {
			return job.Status{}, boom
		}
		st, ok := jobs[name]
		if !ok {
			return job.Status{}, job.ErrNotFound
		}
		return st, nil
	}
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
		{"store failure", "acme/team", "boom", false, nil, "docker down"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := EnterCommand(t.Context(), get, c.owner, c.original, c.tty)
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

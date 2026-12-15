package job

import (
	"errors"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	ok := Job{Name: "web", Owner: "acme", Image: "acme/web:1"}
	cases := []struct {
		name string
		mod  func(*Job)
		ok   bool
	}{
		{"base", func(*Job) {}, true},
		{"one char name", func(j *Job) { j.Name = "a" }, true},
		{"58 char name", func(j *Job) { j.Name = strings.Repeat("a", 58) }, true},
		{"59 char name", func(j *Job) { j.Name = strings.Repeat("a", 59) }, false},
		{"empty name", func(j *Job) { j.Name = "" }, false},
		{"upper name", func(j *Job) { j.Name = "Web" }, false},
		{"leading hyphen", func(j *Job) { j.Name = "-web" }, false},
		{"trailing hyphen", func(j *Job) { j.Name = "web-" }, false},
		{"dot in name", func(j *Job) { j.Name = "a.b" }, false},
		{"slash in name", func(j *Job) { j.Name = "a/b" }, false},
		{"nested owner", func(j *Job) { j.Owner, j.Image = "acme/team", "acme/team/web:v1.2-rc_3" }, true},
		{"owner with dot is a path", func(j *Job) { j.Owner, j.Image = "a.b", "a.b/web:1" }, true},
		{"folder localhost is a path", func(j *Job) { j.Owner, j.Image = "localhost", "localhost/web:1" }, true},
		{"digest", func(j *Job) { j.Image = "acme/web" + digest }, true},
		{"one component", func(j *Job) { j.Image = "web:1" }, false},
		{"no tag", func(j *Job) { j.Image = "acme/web" }, false},
		{"empty tag", func(j *Job) { j.Image = "acme/web:" }, false},
		{"tag starts with dot", func(j *Job) { j.Image = "acme/web:.1" }, false},
		{"tag too long", func(j *Job) { j.Image = "acme/web:" + strings.Repeat("a", 129) }, false},
		{"registry host with port", func(j *Job) { j.Image = "host:5000/acme/web:1" }, false},
		{"tag and digest", func(j *Job) { j.Image = "acme/web:1" + digest }, false},
		{"short digest", func(j *Job) { j.Image = "acme/web@sha256:abc" }, false},
		{"upper digest", func(j *Job) { j.Image = "acme/web@sha256:" + strings.Repeat("A", 64) }, false},
		{"upper repo", func(j *Job) { j.Image = "acme/Web:1" }, false},
		{"empty component", func(j *Job) { j.Image = "acme//web:1" }, false},
		{"leading slash", func(j *Job) { j.Image = "/acme/web:1" }, false},
		{"dot dot", func(j *Job) { j.Image = "acme/../web:1" }, false},
		{"200 char repository", func(j *Job) { j.Owner, j.Image = strings.Repeat("a", 198), strings.Repeat("a", 198)+"/b:1" }, true},
		{"201 char repository", func(j *Job) { j.Image = strings.Repeat("a", 199) + "/b:1" }, false},
		{"empty owner", func(j *Job) { j.Owner = "" }, false},
		{"upper owner", func(j *Job) { j.Owner = "Acme" }, false},
		{"owner with slash end", func(j *Job) { j.Owner = "acme/" }, false},
		{"nested job owner", func(j *Job) { j.Owner, j.Image = "acme/team", "acme/team/web:1" }, true},
		{"env", func(j *Job) { j.Env = map[string]string{"_A1": "x", "b": ""} }, true},
		{"env digit first", func(j *Job) { j.Env = map[string]string{"1A": "x"} }, false},
		{"env equals", func(j *Job) { j.Env = map[string]string{"A=B": "x"} }, false},
		{"env empty key", func(j *Job) { j.Env = map[string]string{"": "x"} }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			j := ok
			c.mod(&j)
			if err := Validate(j); (err == nil) != c.ok {
				t.Fatalf("Validate(%+v) = %v, want ok=%v", j, err, c.ok)
			}
		})
	}
}

func TestValidateOutside(t *testing.T) {
	for _, image := range []string{"acme2/web:1", "acme/team/web:1", "other/acme/web:1"} {
		err := Validate(Job{Name: "web", Owner: "acme", Image: image})
		if !errors.Is(err, ErrOutside) {
			t.Errorf("Validate(%s) = %v, want ErrOutside", image, err)
		}
	}
	if err := Validate(Job{Name: "web", Owner: "acme", Image: "web:1"}); errors.Is(err, ErrOutside) || err == nil {
		t.Errorf("malformed image = %v, want a malformed-job error", err)
	}
}

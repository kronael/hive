package job

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/kronael/hive/auth"
)

var (
	ErrHeld     = errors.New("name held by another owner")
	ErrNotFound = errors.New("no such job")
	ErrPull     = errors.New("image pull failed")
	ErrStart    = errors.New("job start failed")
	ErrOutside  = errors.New("image outside")
)

type Job struct {
	Name    string            `json:"-"`
	Owner   string            `json:"-"`
	Image   string            `json:"image"`
	Cmd     []string          `json:"cmd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Restart bool              `json:"restart"`
}

type Status struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Owner     string    `json:"owner"`
	Image     string    `json:"image"`
	ImageID   string    `json:"image_id"`
	Restart   bool      `json:"restart"`
	State     string    `json:"state"`
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
}

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,56}[a-z0-9])?$`)
	imageRe  = regexp.MustCompile(`^([^:@]+)(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[0-9a-f]{64})$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const MaxRepository = 200

// Validate is the one check of a submitted job. An image outside the owner's
// own repositories is ErrOutside; every other refusal is a malformed job.
func Validate(j Job) error {
	if !nameRe.MatchString(j.Name) {
		return fmt.Errorf("invalid name %q", j.Name)
	}
	if !auth.ValidOwner(j.Owner) {
		return fmt.Errorf("invalid owner %q", j.Owner)
	}
	m := imageRe.FindStringSubmatch(j.Image)
	if m == nil || len(m[1]) > MaxRepository || !strings.Contains(m[1], "/") || !auth.ValidOwner(m[1]) {
		return fmt.Errorf("invalid image %q", j.Image)
	}
	for k := range j.Env {
		if !envKeyRe.MatchString(k) {
			return fmt.Errorf("invalid env key %q", k)
		}
	}
	if !auth.OwnsRepo(j.Owner, m[1]) {
		return fmt.Errorf("%w %s", ErrOutside, j.Owner)
	}
	return nil
}

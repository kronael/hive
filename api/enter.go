package api

import (
	"context"
	"errors"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

// MaxSessions is the most running execs a job takes from `hive enter`. An exec
// whose session ended keeps running, so the count bounds what such orphans
// cost the host.
const MaxSessions = 16

type Enterable interface {
	Get(ctx context.Context, name string) (job.Status, error)
	Execs(ctx context.Context, id string) (int, error)
}

func EnterCommand(ctx context.Context, jobs Enterable, owner, name, command string, tty bool) ([]string, error) {
	if !auth.ValidOwner(owner) {
		return nil, errors.New("invalid owner")
	}
	if name == "" {
		return nil, errors.New("no job given")
	}
	st, err := jobs.Get(ctx, name)
	if errors.Is(err, job.ErrNotFound) || err == nil && !auth.Owns(owner, st.Owner) {
		return nil, job.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n, err := jobs.Execs(ctx, st.ID)
	if err != nil {
		return nil, err
	}
	if n >= MaxSessions {
		return nil, errors.New("too many sessions")
	}
	argv := []string{"/usr/bin/docker", "exec", "-i"}
	if tty {
		argv = append(argv, "-t")
	}
	argv = append(argv, st.ID, "sh")
	if command != "" {
		argv = append(argv, "-c", command)
	}
	return argv, nil
}

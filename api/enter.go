package api

import (
	"context"
	"errors"
	"strings"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

func EnterCommand(ctx context.Context, get func(context.Context, string) (job.Status, error), owner, original string, tty bool) ([]string, error) {
	if !auth.ValidOwner(owner) {
		return nil, errors.New("invalid owner")
	}
	name, command, _ := strings.Cut(original, " ")
	if name == "" {
		return nil, errors.New("no job given")
	}
	st, err := get(ctx, name)
	if errors.Is(err, job.ErrNotFound) || err == nil && !auth.Owns(owner, st.Owner) {
		return nil, job.ErrNotFound
	}
	if err != nil {
		return nil, err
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

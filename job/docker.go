package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/jsonmessage"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/kronael/hive/auth"
)

const (
	prefix       = "hive-"
	nextPrefix   = "next-hive-"
	labelJob     = "hive.job"
	labelOwner   = "hive.owner"
	runtimeArg   = "--overlay2=root:memory,size=64m"
	dataPath     = "/data"
	resolvPath   = "/etc/hive/resolv.conf"
	memoryBytes  = 512 << 20
	pidsLimit    = 512
	nanoCPUs     = 1e9
	logDriver    = "syslog"
	logFacility  = "local3"
	maxLogBytes  = 1 << 20
	FinishTime   = 30 * time.Second
	discardTries = 5
)

type Config struct {
	Network, Registry, Runtime string
}

type Docker struct {
	cli   *client.Client
	cfg   Config
	names nameLocks
	limit time.Duration // bounds the cleanup after a request ends
}

func NewDocker(ctx context.Context, cfg Config) (*Docker, error) {
	if cfg.Network == "" || cfg.Registry == "" || cfg.Runtime == "" {
		return nil, errors.New("docker config needs a network, a registry and a runtime")
	}
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	info, err := cli.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	if err := checkHost(info, cfg.Runtime); err != nil {
		return nil, err
	}
	return &Docker{cli: cli, cfg: cfg, names: nameLocks{locks: map[string]*nameLock{}}, limit: FinishTime}, nil
}

func checkHost(info system.Info, runtime string) error {
	rt, ok := info.Runtimes[runtime]
	if !ok {
		return fmt.Errorf("docker has no runtime %q", runtime)
	}
	if !slices.Contains(rt.Args, runtimeArg) {
		return fmt.Errorf("runtime %q is registered without %s", runtime, runtimeArg)
	}
	for limit, ok := range map[string]bool{"memory": info.MemoryLimit, "swap": info.SwapLimit, "pids": info.PidsLimit, "cpu quota": info.CPUCfsQuota} {
		if !ok {
			return fmt.Errorf("docker reports no %s limit", limit)
		}
	}
	return nil
}

func containerSpec(j Job, cfg Config) (*container.Config, *container.HostConfig) {
	env := make([]string, 0, len(j.Env))
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	pids := int64(pidsLimit)
	policy := container.RestartPolicyDisabled
	if j.Restart {
		policy = container.RestartPolicyUnlessStopped
	}
	name := prefix + j.Name
	return &container.Config{
		Image:       cfg.Registry + "/" + j.Image,
		Cmd:         j.Cmd,
		Env:         env,
		Labels:      map[string]string{labelJob: j.Name, labelOwner: j.Owner},
		Healthcheck: &container.HealthConfig{Test: []string{"NONE"}},
	}, &container.HostConfig{
		NetworkMode:   container.NetworkMode(cfg.Network),
		Runtime:       cfg.Runtime,
		CapDrop:       []string{"ALL"},
		SecurityOpt:   []string{"no-new-privileges"},
		RestartPolicy: container.RestartPolicy{Name: policy},
		Resources:     container.Resources{Memory: memoryBytes, MemorySwap: memoryBytes, PidsLimit: &pids, NanoCPUs: nanoCPUs},
		LogConfig: container.LogConfig{
			Type:   logDriver,
			Config: map[string]string{"syslog-facility": logFacility, "tag": name},
		},
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: name, Target: dataPath},
			{Type: mount.TypeBind, Source: resolvPath, Target: "/etc/resolv.conf", ReadOnly: true},
		},
	}
}

// Run starts j, which has passed Validate, or replaces the job of its name.
func (d *Docker) Run(ctx context.Context, j Job) (Status, error) {
	cfg, host := containerSpec(j, d.cfg)
	if err := d.pull(ctx, cfg.Image); err != nil {
		return Status{}, fmt.Errorf("%w: %w", ErrPull, err)
	}
	defer d.names.lock(j.Name)()
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if held, err := d.settle(ctx, j.Name); held {
		return Status{}, ErrHeld
	} else if err != nil {
		return Status{}, err
	}
	old, err := d.cli.ContainerInspect(ctx, prefix+j.Name)
	switch {
	case err == nil:
		if st, ok := d.status(old); !ok || st.Owner != j.Owner {
			return Status{}, ErrHeld
		}
	case !client.IsErrNotFound(err):
		return Status{}, err
	}
	_, err = d.cli.VolumeInspect(ctx, prefix+j.Name)
	if err != nil && !client.IsErrNotFound(err) {
		return Status{}, err
	}
	firstDeploy := err != nil
	vol, err := d.cli.VolumeCreate(ctx, volume.CreateOptions{Name: prefix + j.Name, Labels: map[string]string{labelOwner: j.Owner}})
	if err != nil {
		return Status{}, err
	}
	if vol.Labels[labelOwner] != j.Owner {
		return Status{}, ErrHeld
	}
	ctx, cancel := d.finish(ctx)
	defer cancel()
	replaced := old.ContainerJSONBase != nil
	if replaced {
		if err := d.cli.ContainerStop(ctx, old.ID, container.StopOptions{}); err != nil {
			return Status{}, err
		}
		host.VolumesFrom = []string{old.ID}
	}
	created, err := d.cli.ContainerCreate(ctx, cfg, host, nil, nil, nextPrefix+j.Name)
	if err == nil {
		if err = d.cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
			d.discard(created.ID)
		}
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrStart, err)
		switch {
		case replaced && old.State.Running:
			rctx, rcancel := d.bounded()
			defer rcancel()
			if rerr := d.cli.ContainerStart(rctx, old.ID, container.StartOptions{}); rerr != nil {
				err = fmt.Errorf("%w (the old job did not restart: %v)", err, rerr)
			}
		case !replaced && firstDeploy:
			rctx, rcancel := d.bounded()
			defer rcancel()
			_ = d.cli.VolumeRemove(rctx, prefix+j.Name, false)
		}
		return Status{}, err
	}
	if replaced {
		if err := d.remove(ctx, old.ID); err != nil {
			return Status{}, err
		}
	}
	if err := d.rename(ctx, created.ID, j.Name); err != nil {
		return Status{}, err
	}
	return d.get(ctx, created.ID)
}

func (d *Docker) pull(ctx context.Context, ref string) error {
	rc, err := d.cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	return jsonmessage.DisplayJSONMessagesStream(rc, io.Discard, 0, false, nil)
}

func (d *Docker) finish(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d.limit)
}

func (d *Docker) remove(ctx context.Context, id string) error {
	return d.cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true})
}

// bounded is the context of cleanup that must run after the request's own ended.
func (d *Docker) bounded() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d.limit)
}

func (d *Docker) discard(id string) {
	ctx, cancel := d.bounded()
	defer cancel()
	for i := range discardTries {
		if err := d.remove(ctx, id); err == nil || client.IsErrNotFound(err) {
			return
		}
		if i < discardTries-1 {
			time.Sleep(time.Second)
		}
	}
	// the leftover is not a job, and the next run of the name removes it
}

// settle finishes a replace that stopped before its rename. A next-hive-<name>
// of this job that is running, or has run and exited while the old one is not
// running, takes the name; any other is removed. held is true when the name belongs to a container
// that is not this job's. The caller holds the name lock.
func (d *Docker) settle(ctx context.Context, name string) (held bool, err error) {
	next, err := d.cli.ContainerInspect(ctx, nextPrefix+name)
	if client.IsErrNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if next.ContainerJSONBase == nil || next.Config == nil || next.State == nil || next.Config.Labels[labelJob] != name {
		return true, nil
	}
	vol, err := d.cli.VolumeInspect(ctx, prefix+name)
	if client.IsErrNotFound(err) || err == nil && vol.Labels[labelOwner] != next.Config.Labels[labelOwner] {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	ctx, cancel := d.finish(ctx)
	defer cancel()
	old, err := d.cli.ContainerInspect(ctx, prefix+name)
	oldRunning := err == nil && old.State != nil && old.State.Running
	if started, _ := time.Parse(time.RFC3339Nano, next.State.StartedAt); !next.State.Running && (started.IsZero() || oldRunning) {
		return false, d.remove(ctx, next.ID)
	}
	if err == nil {
		if _, ok := d.status(old); !ok {
			return true, nil
		}
		if err := d.remove(ctx, old.ID); err != nil {
			return false, err
		}
	} else if !client.IsErrNotFound(err) {
		return false, err
	}
	return false, d.rename(ctx, next.ID, name)
}

// rename gives a container its job's name. Docker cannot rename a container
// that is between restarts, so that one is stopped for the rename.
func (d *Docker) rename(ctx context.Context, id, name string) error {
	err := d.cli.ContainerRename(ctx, id, prefix+name)
	if err == nil || d.cli.ContainerStop(ctx, id, container.StopOptions{}) != nil {
		return err
	}
	if err := d.cli.ContainerRename(ctx, id, prefix+name); err != nil {
		return err
	}
	return d.cli.ContainerStart(ctx, id, container.StartOptions{})
}

// Settle runs settle for every next-hive-<name> container.
func (d *Docker) Settle(ctx context.Context) error {
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("name", nextPrefix))})
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range cs {
		for _, n := range c.Names {
			name, ok := strings.CutPrefix(n, "/"+nextPrefix)
			if !ok || !nameRe.MatchString(name) {
				continue
			}
			func() {
				defer d.names.lock(name)()
				held, err := d.settle(ctx, name)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", name, err))
				}
				if held {
					slog.Warn("settle refused", "container", nextPrefix+name)
				}
			}()
		}
	}
	return errors.Join(errs...)
}

func (d *Docker) Get(ctx context.Context, name string) (Status, error) {
	if !nameRe.MatchString(name) {
		return Status{}, ErrNotFound
	}
	defer d.names.lock(name)()
	if _, err := d.settle(ctx, name); err != nil {
		return Status{}, err
	}
	return d.get(ctx, prefix+name)
}

func (d *Docker) get(ctx context.Context, ref string) (Status, error) {
	c, err := d.cli.ContainerInspect(ctx, ref)
	if client.IsErrNotFound(err) {
		return Status{}, ErrNotFound
	}
	if err != nil {
		return Status{}, err
	}
	st, ok := d.status(c)
	if !ok {
		return Status{}, ErrNotFound
	}
	return st, nil
}

func (d *Docker) status(c types.ContainerJSON) (Status, bool) {
	if c.ContainerJSONBase == nil || c.Config == nil || c.State == nil || c.HostConfig == nil {
		return Status{}, false
	}
	name, owner := c.Config.Labels[labelJob], c.Config.Labels[labelOwner]
	if !nameRe.MatchString(name) || c.Name != "/"+prefix+name || !auth.ValidOwner(owner) {
		return Status{}, false
	}
	started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
	return Status{
		ID:        c.ID,
		Name:      name,
		Owner:     owner,
		Image:     strings.TrimPrefix(c.Config.Image, d.cfg.Registry+"/"),
		ImageID:   c.Image,
		Restart:   c.HostConfig.RestartPolicy.Name == container.RestartPolicyUnlessStopped,
		State:     c.State.Status,
		ExitCode:  c.State.ExitCode,
		StartedAt: started,
	}, true
}

// List returns the jobs of owner and its descendants. Only those containers are inspected.
func (d *Docker) List(ctx context.Context, owner string) ([]Status, error) {
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", labelJob))})
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for _, c := range cs {
		name := c.Labels[labelJob]
		if !auth.Owns(owner, c.Labels[labelOwner]) || !slices.Contains(c.Names, "/"+prefix+name) {
			continue
		}
		st, err := d.get(ctx, c.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b Status) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (d *Docker) Kill(ctx context.Context, st Status) error {
	defer d.names.lock(st.Name)()
	if _, err := d.settle(ctx, st.Name); err != nil {
		return err
	}
	cur, err := d.get(ctx, st.ID)
	if err != nil {
		return err
	}
	vol, err := d.cli.VolumeInspect(ctx, prefix+cur.Name)
	noVolume := client.IsErrNotFound(err)
	if err != nil && !noVolume {
		return err
	}
	if !noVolume && vol.Labels[labelOwner] != cur.Owner {
		return ErrHeld
	}
	ctx, cancel := d.finish(ctx)
	defer cancel()
	if err := d.remove(ctx, cur.ID); err != nil {
		return err
	}
	if noVolume {
		return nil
	}
	return d.cli.VolumeRemove(ctx, prefix+cur.Name, false)
}

// Execs counts the running execs of the container id.
func (d *Docker) Execs(ctx context.Context, id string) (int, error) {
	c, err := d.cli.ContainerInspect(ctx, id)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range c.ExecIDs {
		x, err := d.cli.ContainerExecInspect(ctx, e)
		if client.IsErrNotFound(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if x.Running {
			n++
		}
	}
	return n, nil
}

func (d *Docker) Logs(ctx context.Context, id string, tail int) (string, error) {
	if _, err := d.get(ctx, id); err != nil {
		return "", err
	}
	rc, err := d.cli.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(tail)})
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	var buf newest
	if _, err := stdcopy.StdCopy(&buf, &buf, rc); err != nil {
		return "", err
	}
	return string(buf.b), nil
}

type newest struct{ b []byte }

func (n *newest) Write(p []byte) (int, error) {
	n.b = append(n.b, p...)
	if len(n.b) > maxLogBytes {
		n.b = append(n.b[:0], n.b[len(n.b)-maxLogBytes:]...)
	}
	return len(p), nil
}

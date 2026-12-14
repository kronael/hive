package job

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/jsonmessage"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

func TestHost(t *testing.T) {
	hel5 := []string{"--directfs=false", runtimeArg, "--gvisor-marker-file=true"}
	info := func(args []string, mem, swap, pids bool) system.Info {
		return system.Info{
			MemoryLimit: mem, SwapLimit: swap, PidsLimit: pids,
			Runtimes: map[string]system.RuntimeWithStatus{
				"runc":  {},
				"runsc": {Runtime: system.Runtime{Path: "/usr/bin/runsc", Args: args}},
			},
		}
	}
	cases := []struct {
		name    string
		info    system.Info
		runtime string
		want    string
	}{
		{"hel5 registration", info(hel5, true, true, true), "runsc", ""},
		{"argument only", info([]string{runtimeArg}, true, true, true), "runsc", ""},
		{"no such runtime", info(hel5, true, true, true), "kata", "no runtime"},
		{"no arguments", info(nil, true, true, true), "runsc", "without"},
		{"other size", info([]string{"--overlay2=root:memory,size=128m"}, true, true, true), "runsc", "without"},
		{"overlay on disk", info([]string{"--overlay2=root:self"}, true, true, true), "runsc", "without"},
		{"no memory limit", info(hel5, false, true, true), "runsc", "memory"},
		{"no swap limit", info(hel5, true, false, true), "runsc", "swap"},
		{"no pids limit", info(hel5, true, true, false), "runsc", "pids"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkHost(c.info, c.runtime)
			if c.want == "" {
				if err != nil {
					t.Fatalf("checkHost = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("checkHost = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestContainerSpec(t *testing.T) {
	cfg := Config{Network: "hive", Registry: "127.0.0.1:5000", Runtime: "runsc"}
	j := Job{
		Name: "web", Owner: "acme/team", Image: "acme/web:1",
		Cmd: []string{"sh", "-c", "serve"}, Env: map[string]string{"B": "2", "A": "1"},
	}
	c, h := containerSpec(j, cfg)
	if c.Image != "127.0.0.1:5000/acme/web:1" {
		t.Errorf("image = %q", c.Image)
	}
	if !slices.Equal(c.Cmd, j.Cmd) {
		t.Errorf("cmd = %q", c.Cmd)
	}
	if !slices.Equal(c.Env, []string{"A=1", "B=2"}) {
		t.Errorf("env = %q", c.Env)
	}
	if len(c.Labels) != 2 || c.Labels["hive.job"] != "web" || c.Labels["hive.owner"] != "acme/team" {
		t.Errorf("labels = %v", c.Labels)
	}
	if h.NetworkMode != "hive" || h.Runtime != "runsc" {
		t.Errorf("network %q runtime %q", h.NetworkMode, h.Runtime)
	}
	if !slices.Equal(h.CapDrop, []string{"ALL"}) || !slices.Equal(h.SecurityOpt, []string{"no-new-privileges"}) {
		t.Errorf("capdrop %q secopt %q", h.CapDrop, h.SecurityOpt)
	}
	if h.Memory != 512<<20 || h.MemorySwap != 512<<20 {
		t.Errorf("memory %d swap %d", h.Memory, h.MemorySwap)
	}
	if h.PidsLimit == nil || *h.PidsLimit != 512 {
		t.Errorf("pids = %v", h.PidsLimit)
	}
	if len(h.PortBindings) != 0 || h.PublishAllPorts {
		t.Errorf("publishes a port: %v", h.PortBindings)
	}
	if h.LogConfig.Type != "syslog" || len(h.LogConfig.Config) != 2 ||
		h.LogConfig.Config["syslog-facility"] != "local3" || h.LogConfig.Config["tag"] != "hive-web" {
		t.Errorf("log config = %+v", h.LogConfig)
	}
	if len(h.Mounts) != 1 || h.Mounts[0].Type != "volume" || h.Mounts[0].Source != "hive-web" || h.Mounts[0].Target != "/data" {
		t.Errorf("mounts = %+v", h.Mounts)
	}
	if h.RestartPolicy.Name != "no" {
		t.Errorf("restart false = %q", h.RestartPolicy.Name)
	}
	j.Restart = true
	_, h = containerSpec(j, cfg)
	if h.RestartPolicy.Name != "unless-stopped" {
		t.Errorf("restart true = %q", h.RestartPolicy.Name)
	}
}

const (
	testNet    = "hivetest-net"
	testPrefix = "hivetest-"
)

var (
	longCmd      = []string{"sh", "-c", "echo hello >/data/index.html; echo started; exec httpd -f -p 8080 -h /data"}
	transientCmd = []string{"sh", "-c", "echo hi; exit 3"}
)

func TestDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the throwaway host")
	}
	ctx := t.Context()
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithVersion("1.41"))
	must(t, err)
	t.Cleanup(func() { cleanup(cli) })

	_, err = cli.NetworkCreate(ctx, testNet, network.CreateOptions{})
	must(t, err)
	for _, ref := range []string{"busybox:1", "registry:3"} {
		pullOK(t, cli, ref, image.PullOptions{})
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	addr := l.Addr().String()
	must(t, l.Close())
	_, port, _ := net.SplitHostPort(addr)
	reg, err := cli.ContainerCreate(ctx, &container.Config{Image: "registry:3"}, &container.HostConfig{
		PortBindings: nat.PortMap{"5000/tcp": {{HostIP: "127.0.0.1", HostPort: port}}},
	}, nil, nil, testPrefix+"registry")
	must(t, err)
	must(t, cli.ContainerStart(ctx, reg.ID, container.StartOptions{}))
	waitRegistry(t, addr)
	for _, name := range []string{"busybox:1", "registry:3"} {
		dst := addr + "/acme/" + name
		must(t, cli.ImageTag(ctx, name, dst))
		pushed, err := cli.ImagePush(ctx, dst, image.PushOptions{RegistryAuth: "e30="})
		must(t, err)
		must(t, jsonmessage.DisplayJSONMessagesStream(pushed, io.Discard, 0, false, nil))
		pushed.Close()
	}

	d, err := NewDocker(ctx, Config{Network: testNet, Registry: addr, Runtime: "runsc"})
	must(t, err)
	web := Job{Name: "web", Owner: "acme", Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
	once := Job{Name: "once", Owner: "acme", Image: "acme/busybox:1", Cmd: transientCmd}

	t.Run("long running", func(t *testing.T) {
		st, err := d.Run(ctx, web)
		must(t, err)
		if st.Name != "web" || st.Owner != "acme" || st.Image != "acme/busybox:1" || !st.Restart ||
			!strings.HasPrefix(st.ImageID, "sha256:") || st.ID == "" {
			t.Fatalf("status = %+v", st)
		}
		c, err := cli.ContainerInspect(ctx, st.ID)
		must(t, err)
		if c.Name != "/hive-web" {
			t.Errorf("container name = %q", c.Name)
		}
		got, err := d.Get(ctx, "web")
		must(t, err)
		if got.ID != st.ID {
			t.Errorf("Get id = %s, Run id = %s", got.ID, st.ID)
		}
		waitFor(t, "log line started", func() bool {
			out, err := d.Logs(ctx, st.ID, 0)
			return err == nil && strings.Contains(out, "started")
		})
		ip := c.NetworkSettings.Networks[testNet].IPAddress
		waitFor(t, "httpd answers hello", func() bool {
			resp, err := http.Get("http://" + ip + ":8080/")
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return strings.TrimSpace(string(b)) == "hello"
		})
	})

	t.Run("transient", func(t *testing.T) {
		st, err := d.Run(ctx, once)
		must(t, err)
		if st.Restart || !strings.HasPrefix(st.ImageID, "sha256:") {
			t.Fatalf("status = %+v", st)
		}
		var got Status
		waitFor(t, "exited", func() bool {
			got, err = d.Get(ctx, "once")
			return err == nil && got.State == "exited"
		})
		if got.ExitCode != 3 {
			t.Errorf("exit code = %d", got.ExitCode)
		}
		out, err := d.Logs(ctx, got.ID, 0)
		must(t, err)
		if out != "hi\n" {
			t.Errorf("logs = %q", out)
		}
		all, err := d.List(ctx)
		must(t, err)
		names := map[string]bool{}
		for _, s := range all {
			names[s.Name] = true
		}
		if !names["web"] || !names["once"] || len(names) != 2 {
			t.Errorf("list = %v", names)
		}
	})

	keep := Job{Name: "keep", Owner: "acme", Image: "acme/busybox:1", Restart: true,
		Cmd: []string{"sh", "-c", "echo one >/data/f; sleep 600"}}
	var keepID string

	t.Run("replace keeps data", func(t *testing.T) {
		first, err := d.Run(ctx, keep)
		must(t, err)
		waitFor(t, "file written", func() bool {
			out, err := execOut(cli, first.ID, "cat", "/data/f")
			return err == nil && out == "one\n"
		})
		keep.Cmd = []string{"sh", "-c", "cat /data/f; sleep 600"}
		second, err := d.Run(ctx, keep)
		must(t, err)
		keepID = second.ID
		if second.ID == first.ID {
			t.Fatal("replace kept the container")
		}
		if _, err := cli.ContainerInspect(ctx, first.ID); !client.IsErrNotFound(err) {
			t.Errorf("replaced container still there: %v", err)
		}
		waitFor(t, "file read by the successor", func() bool {
			out, err := d.Logs(ctx, second.ID, 0)
			return err == nil && out == "one\n"
		})
		if err := d.Kill(ctx, first); err == nil {
			t.Error("Kill of the replaced container succeeded")
		}
		if _, err := d.Logs(ctx, first.ID, 0); err == nil {
			t.Error("Logs of the replaced container succeeded")
		}
		if _, err := cli.VolumeInspect(ctx, "hive-keep"); err != nil {
			t.Errorf("successor's volume: %v", err)
		}
		out, err := execOut(cli, second.ID, "cat", "/data/f")
		must(t, err)
		if out != "one\n" {
			t.Errorf("file after refused Kill = %q", out)
		}
	})

	t.Run("failed pull keeps the job", func(t *testing.T) {
		must(t, cli.ContainerStop(ctx, reg.ID, container.StopOptions{}))
		_, err := d.Run(ctx, keep)
		if err == nil {
			t.Error("Run with the registry down succeeded")
		}
		got, gerr := d.Get(ctx, "keep")
		must(t, gerr)
		if got.ID != keepID || got.State != "running" {
			t.Errorf("job after failed pull: %+v, want id %s running", got, keepID)
		}
		must(t, cli.ContainerStart(ctx, reg.ID, container.StartOptions{}))
		waitRegistry(t, addr)
	})

	t.Run("other owner is held", func(t *testing.T) {
		other := keep
		other.Owner = "other"
		if _, err := d.Run(ctx, other); !errors.Is(err, ErrHeld) {
			t.Fatalf("Run = %v, want ErrHeld", err)
		}
		got, err := d.Get(ctx, "keep")
		must(t, err)
		if got.ID != keepID || got.Owner != "acme" {
			t.Errorf("job after refused run: %+v", got)
		}
	})

	t.Run("unlabeled volume is held", func(t *testing.T) {
		_, err := cli.VolumeCreate(ctx, volume.CreateOptions{Name: "hive-bare"})
		must(t, err)
		_, err = d.Run(ctx, Job{Name: "bare", Owner: "acme", Image: "acme/busybox:1"})
		if !errors.Is(err, ErrHeld) {
			t.Fatalf("Run = %v, want ErrHeld", err)
		}
		v, err := cli.VolumeInspect(ctx, "hive-bare")
		must(t, err)
		if len(v.Labels) != 0 {
			t.Errorf("volume labels = %v", v.Labels)
		}
		if _, err := d.Get(ctx, "bare"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
	})

	t.Run("unlabeled container is not a job", func(t *testing.T) {
		stray, err := cli.ContainerCreate(ctx, &container.Config{Image: "busybox:1", Cmd: []string{"sleep", "600"}}, nil, nil, nil, "hive-stray")
		must(t, err)
		must(t, cli.ContainerStart(ctx, stray.ID, container.StartOptions{}))
		if _, err := d.Get(ctx, "stray"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
		if _, err := d.Run(ctx, Job{Name: "stray", Owner: "acme", Image: "acme/busybox:1"}); err == nil {
			t.Error("Run over an unlabeled container succeeded")
		}
		c, err := cli.ContainerInspect(ctx, "hive-stray")
		must(t, err)
		if c.ID != stray.ID || !c.State.Running {
			t.Errorf("stray container changed: %s running %v", c.ID, c.State.Running)
		}
		if _, err := cli.VolumeInspect(ctx, "hive-stray"); err == nil {
			t.Error("Run left a volume for the unlabeled container")
		}
		all, err := d.List(ctx)
		must(t, err)
		for _, s := range all {
			if s.Name == "stray" {
				t.Error("List holds the unlabeled container")
			}
		}
	})

	t.Run("kill releases the name", func(t *testing.T) {
		must(t, cli.ContainerRemove(ctx, keepID, container.RemoveOptions{Force: true}))
		other := keep
		other.Owner = "other"
		other.Cmd = []string{"sh", "-c", "ls -A /data; echo done; sleep 600"}
		if _, err := d.Run(ctx, other); !errors.Is(err, ErrHeld) {
			t.Fatalf("Run on a volume without a container = %v, want ErrHeld", err)
		}
		if _, err := d.Get(ctx, "keep"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
		st, err := d.Run(ctx, keep)
		must(t, err)
		must(t, d.Kill(ctx, st))
		if _, err := cli.ContainerInspect(ctx, st.ID); !client.IsErrNotFound(err) {
			t.Errorf("container after Kill: %v", err)
		}
		if _, err := cli.VolumeInspect(ctx, "hive-keep"); !client.IsErrNotFound(err) {
			t.Errorf("volume after Kill: %v", err)
		}
		got, err := d.Run(ctx, other)
		must(t, err)
		waitFor(t, "empty /data", func() bool {
			out, err := d.Logs(ctx, got.ID, 0)
			return err == nil && out == "done\n"
		})
	})

	t.Run("anonymous volumes go with the container", func(t *testing.T) {
		vol := Job{Name: "vol", Owner: "acme", Image: "acme/registry:3", Restart: true}
		before := volumeNames(t, cli)
		extra := func() []string {
			var out []string
			for _, n := range volumeNames(t, cli) {
				if !slices.Contains(before, n) {
					out = append(out, n)
				}
			}
			return out
		}
		_, err := d.Run(ctx, vol)
		must(t, err)
		first := extra()
		if len(first) != 2 || !slices.Contains(first, "hive-vol") {
			t.Fatalf("new volumes after run = %v", first)
		}
		st, err := d.Run(ctx, vol)
		must(t, err)
		got := extra()
		if len(got) != 2 || !slices.Contains(got, "hive-vol") {
			t.Errorf("new volumes after replace = %v", got)
		}
		for _, n := range got {
			if n != "hive-vol" && slices.Contains(first, n) {
				t.Errorf("the replaced container's anonymous volume %s survives", n)
			}
		}
		must(t, d.Kill(ctx, st))
		if got := extra(); len(got) != 0 {
			t.Errorf("new volumes after Kill = %v", got)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitRegistry(t *testing.T, addr string) {
	t.Helper()
	waitFor(t, "registry", func() bool {
		resp, err := http.Get("http://" + addr + "/v2/")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

func pullOK(t *testing.T, cli *client.Client, ref string, opts image.PullOptions) {
	t.Helper()
	rc, err := cli.ImagePull(t.Context(), ref, opts)
	must(t, err)
	defer rc.Close()
	must(t, jsonmessage.DisplayJSONMessagesStream(rc, io.Discard, 0, false, nil))
}

func execOut(cli *client.Client, id string, cmd ...string) (string, error) {
	ctx := context.Background()
	e, err := cli.ContainerExecCreate(ctx, id, container.ExecOptions{Cmd: cmd, AttachStdout: true})
	if err != nil {
		return "", err
	}
	att, err := cli.ContainerExecAttach(ctx, e.ID, container.ExecStartOptions{})
	if err != nil {
		return "", err
	}
	defer att.Close()
	var out, errOut strings.Builder
	if _, err := stdcopy.StdCopy(&out, &errOut, att.Reader); err != nil {
		return "", err
	}
	return out.String(), nil
}

func volumeNames(t *testing.T, cli *client.Client) []string {
	t.Helper()
	vs, err := cli.VolumeList(t.Context(), volume.ListOptions{})
	must(t, err)
	var out []string
	for _, v := range vs.Volumes {
		out = append(out, v.Name)
	}
	return out
}

func cleanup(cli *client.Client) {
	ctx := context.Background()
	cs, _ := cli.ContainerList(ctx, container.ListOptions{All: true})
	for _, c := range cs {
		if _, job := c.Labels[labelJob]; job || slices.Contains(c.Names, "/hive-stray") || slices.Contains(c.Names, "/"+testPrefix+"registry") {
			_ = cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
		}
	}
	vs, _ := cli.VolumeList(ctx, volume.ListOptions{Filters: filters.NewArgs(filters.Arg("label", labelOwner))})
	for _, v := range vs.Volumes {
		_ = cli.VolumeRemove(ctx, v.Name, true)
	}
	for _, n := range []string{"hive-bare", "hive-stray"} {
		_ = cli.VolumeRemove(ctx, n, true)
	}
	_ = cli.NetworkRemove(ctx, testNet)
	imgs, _ := cli.ImageList(ctx, image.ListOptions{})
	for _, im := range imgs {
		for _, tag := range im.RepoTags {
			if strings.HasPrefix(tag, "127.0.0.1:") {
				_, _ = cli.ImageRemove(ctx, tag, image.RemoveOptions{})
			}
		}
	}
}

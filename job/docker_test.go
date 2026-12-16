package job

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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
	info := func(args []string, mem, swap, pids, cpu bool) system.Info {
		return system.Info{
			MemoryLimit: mem, SwapLimit: swap, PidsLimit: pids, CPUCfsQuota: cpu,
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
		{"hel5 registration", info(hel5, true, true, true, true), "runsc", ""},
		{"argument only", info([]string{runtimeArg}, true, true, true, true), "runsc", ""},
		{"no such runtime", info(hel5, true, true, true, true), "kata", "no runtime"},
		{"no arguments", info(nil, true, true, true, true), "runsc", "without"},
		{"other size", info([]string{"--overlay2=root:memory,size=128m"}, true, true, true, true), "runsc", "without"},
		{"overlay on disk", info([]string{"--overlay2=root:self"}, true, true, true, true), "runsc", "without"},
		{"no memory limit", info(hel5, false, true, true, true), "runsc", "memory"},
		{"no swap limit", info(hel5, true, false, true, true), "runsc", "swap"},
		{"no pids limit", info(hel5, true, true, false, true), "runsc", "pids"},
		{"no cpu quota", info(hel5, true, true, true, false), "runsc", "cpu quota"},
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
	if c.Healthcheck == nil || !slices.Equal(c.Healthcheck.Test, []string{"NONE"}) {
		t.Errorf("healthcheck = %+v", c.Healthcheck)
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
	if h.NanoCPUs != 1e9 {
		t.Errorf("nano cpus = %d", h.NanoCPUs)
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
	if len(h.Mounts) != 2 || h.Mounts[0].Type != "volume" || h.Mounts[0].Source != "hive-web" || h.Mounts[0].Target != "/data" ||
		h.Mounts[1].Type != "bind" || h.Mounts[1].Source != "/etc/hive/resolv.conf" || h.Mounts[1].Target != "/etc/resolv.conf" || !h.Mounts[1].ReadOnly {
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
	testOwner  = "hivetest-acme"
	testOther  = "hivetest-other"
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
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	addr := l.Addr().String()
	must(t, l.Close())
	t.Cleanup(func() { cleanup(cli, addr) })

	_, err = cli.NetworkCreate(ctx, testNet, network.CreateOptions{})
	must(t, err)
	for _, ref := range []string{"busybox:1", "registry:3"} {
		pullOK(t, cli, ref, image.PullOptions{})
	}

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
	layerHex := pushUnique(t, cli, addr, "acme/broken:1")

	d, err := NewDocker(ctx, Config{Network: testNet, Registry: addr, Runtime: "runsc"})
	must(t, err)
	if none, err := d.List(ctx, testOwner); err != nil || none == nil || len(testJobs(none)) != 0 {
		t.Fatalf("List before the test's jobs = %v, %v, want a non-nil slice without them", none, err)
	}
	web := Job{Name: testPrefix + "web", Owner: testOwner, Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
	once := Job{Name: testPrefix + "once", Owner: testOwner, Image: "acme/busybox:1", Cmd: transientCmd}

	t.Run("long running", func(t *testing.T) {
		st, err := d.Run(ctx, web)
		must(t, err)
		if st.Name != testPrefix+"web" || st.Owner != testOwner || st.Image != "acme/busybox:1" || !st.Restart ||
			!strings.HasPrefix(st.ImageID, "sha256:") || st.ID == "" {
			t.Fatalf("status = %+v", st)
		}
		c, err := cli.ContainerInspect(ctx, st.ID)
		must(t, err)
		if c.Name != "/"+prefix+testPrefix+"web" {
			t.Errorf("container name = %q", c.Name)
		}
		got, err := d.Get(ctx, testPrefix+"web")
		must(t, err)
		if got.ID != st.ID {
			t.Errorf("Get id = %s, Run id = %s", got.ID, st.ID)
		}
		waitFor(t, "log line started", func() bool {
			out, err := d.Logs(ctx, st.ID, 100)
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
			got, err = d.Get(ctx, testPrefix+"once")
			return err == nil && got.State == "exited"
		})
		if got.ExitCode != 3 {
			t.Errorf("exit code = %d", got.ExitCode)
		}
		out, err := d.Logs(ctx, got.ID, 100)
		must(t, err)
		if out != "hi\n" {
			t.Errorf("logs = %q", out)
		}
		all, err := d.List(ctx, testOwner)
		must(t, err)
		if !slices.IsSortedFunc(all, func(a, b Status) int { return strings.Compare(a.Name, b.Name) }) {
			t.Errorf("list is not sorted: %+v", all)
		}
		names := map[string]bool{}
		for _, s := range testJobs(all) {
			names[s.Name] = true
		}
		if !names[testPrefix+"web"] || !names[testPrefix+"once"] || len(names) != 2 {
			t.Errorf("list = %v", names)
		}
	})

	keep := Job{Name: testPrefix + "keep", Owner: testOwner, Image: "acme/busybox:1", Restart: true,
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
			out, err := d.Logs(ctx, second.ID, 100)
			return err == nil && out == "one\n"
		})
		if err := d.Kill(ctx, first); err == nil {
			t.Error("Kill of the replaced container succeeded")
		}
		if _, err := d.Logs(ctx, first.ID, 100); err == nil {
			t.Error("Logs of the replaced container succeeded")
		}
		if _, err := cli.VolumeInspect(ctx, prefix+testPrefix+"keep"); err != nil {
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
		got, gerr := d.Get(ctx, testPrefix+"keep")
		must(t, gerr)
		if got.ID != keepID || got.State != "running" {
			t.Errorf("job after failed pull: %+v, want id %s running", got, keepID)
		}
		must(t, cli.ContainerStart(ctx, reg.ID, container.StartOptions{}))
		waitRegistry(t, addr)
	})

	t.Run("pull error in the stream keeps the job", func(t *testing.T) {
		_, err := execOut(cli, reg.ID, "rm", "-f", "/var/lib/registry/docker/registry/v2/blobs/sha256/"+layerHex[:2]+"/"+layerHex+"/data")
		must(t, err)
		rc, err := cli.ImagePull(ctx, addr+"/acme/broken:1", image.PullOptions{})
		must(t, err)
		err = jsonmessage.DisplayJSONMessagesStream(rc, io.Discard, 0, false, nil)
		rc.Close()
		if err == nil {
			t.Fatal("the pull stream carries no error")
		}
		broken := keep
		broken.Image = "acme/broken:1"
		if _, err := d.Run(ctx, broken); err == nil {
			t.Error("Run with a pull that fails in the stream succeeded")
		}
		got, gerr := d.Get(ctx, testPrefix+"keep")
		must(t, gerr)
		if got.ID != keepID || got.State != "running" || got.Image != "acme/busybox:1" {
			t.Errorf("job after stream pull error: %+v, want id %s running acme/busybox:1", got, keepID)
		}
	})

	t.Run("failed start keeps the job", func(t *testing.T) {
		before, err := d.Get(ctx, testPrefix+"keep")
		must(t, err)
		bad := keep
		bad.Cmd = []string{"/nonexistent"}
		if _, err := d.Run(ctx, bad); !errors.Is(err, ErrStart) {
			t.Fatalf("Run = %v, want ErrStart", err)
		}
		got, err := d.Get(ctx, testPrefix+"keep")
		must(t, err)
		if got.ID != before.ID || got.State != "running" {
			t.Errorf("job after failed replace: %+v, want id %s running", got, before.ID)
		}
		if _, err := cli.ContainerInspect(ctx, nextPrefix+testPrefix+"keep"); !client.IsErrNotFound(err) {
			t.Errorf("next container still there: %v", err)
		}
	})

	t.Run("settle finishes a replace that stopped before its rename", func(t *testing.T) {
		j := Job{Name: testPrefix + "settle", Owner: testOwner, Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
		cur, err := d.Run(ctx, j)
		must(t, err)
		cfg, host := containerSpec(j, d.cfg)
		must(t, cli.ContainerRename(ctx, cur.ID, nextPrefix+j.Name))
		_, err = cli.ContainerCreate(ctx, cfg, host, nil, nil, prefix+j.Name)
		must(t, err)
		must(t, d.Settle(ctx))
		got, err := d.Get(ctx, j.Name)
		must(t, err)
		if got.ID != cur.ID || got.State != "running" {
			t.Errorf("job after settle: %+v, want %s running", got, cur.ID)
		}
		if _, err := cli.ContainerInspect(ctx, nextPrefix+j.Name); !client.IsErrNotFound(err) {
			t.Errorf("next container still there: %v", err)
		}

		cfg.Cmd = []string{"sleep", "600"}
		stopped, err := cli.ContainerCreate(ctx, cfg, host, nil, nil, nextPrefix+j.Name)
		must(t, err)
		if err := d.Kill(ctx, got); err != nil {
			t.Fatal(err)
		}
		if _, err := cli.ContainerInspect(ctx, stopped.ID); !client.IsErrNotFound(err) {
			t.Errorf("a stopped next container survived Kill: %v", err)
		}
	})

	t.Run("settle keeps a next that ran and exited", func(t *testing.T) {
		j := Job{Name: testPrefix + "ran", Owner: testOwner, Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
		cur, err := d.Run(ctx, j)
		must(t, err)
		cfg, host := containerSpec(j, d.cfg)
		must(t, cli.ContainerRename(ctx, cur.ID, nextPrefix+j.Name))
		old, err := cli.ContainerCreate(ctx, cfg, host, nil, nil, prefix+j.Name)
		must(t, err)
		must(t, cli.ContainerStop(ctx, cur.ID, container.StopOptions{}))
		must(t, d.Settle(ctx))
		got, err := d.Get(ctx, j.Name)
		must(t, err)
		if got.ID != cur.ID || got.State != "exited" {
			t.Errorf("job after settle: %+v, want %s exited", got, cur.ID)
		}
		if _, err := cli.ContainerInspect(ctx, old.ID); !client.IsErrNotFound(err) {
			t.Errorf("old container still there: %v", err)
		}
	})

	t.Run("run cancelled after the pull leaves the job", func(t *testing.T) {
		j := Job{Name: testPrefix + "cancel", Owner: testOwner, Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
		cur, err := d.Run(ctx, j)
		must(t, err)
		unlock := d.names.lock(j.Name)
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := d.Run(rctx, j)
			done <- err
		}()
		time.Sleep(3 * time.Second)
		cancel()
		unlock()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
		got, err := d.Get(ctx, j.Name)
		must(t, err)
		if got.ID != cur.ID || got.State != "running" {
			t.Errorf("job after cancelled run: %+v, want %s running", got, cur.ID)
		}
		if _, err := cli.ContainerInspect(ctx, nextPrefix+j.Name); !client.IsErrNotFound(err) {
			t.Errorf("next container still there: %v", err)
		}
	})

	t.Run("foreign next container is held", func(t *testing.T) {
		stray, err := cli.ContainerCreate(ctx, &container.Config{Image: "busybox:1"}, nil, nil, nil, nextPrefix+testPrefix+"foreign")
		must(t, err)
		if _, err := d.Run(ctx, Job{Name: testPrefix + "foreign", Owner: testOwner, Image: "acme/busybox:1"}); !errors.Is(err, ErrHeld) {
			t.Fatalf("Run = %v, want ErrHeld", err)
		}
		var logged bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
		defer slog.SetDefault(prev)
		must(t, d.Settle(ctx))
		if _, err := cli.ContainerInspect(ctx, stray.ID); err != nil {
			t.Errorf("foreign container after Run and Settle: %v", err)
		}
		if !strings.Contains(logged.String(), nextPrefix+testPrefix+"foreign") {
			t.Errorf("Settle logged %q, want a line naming the refused container", logged.String())
		}
	})

	t.Run("other owner is held", func(t *testing.T) {
		other := keep
		other.Owner = testOther
		if _, err := d.Run(ctx, other); !errors.Is(err, ErrHeld) {
			t.Fatalf("Run = %v, want ErrHeld", err)
		}
		got, err := d.Get(ctx, testPrefix+"keep")
		must(t, err)
		if got.ID != keepID || got.Owner != testOwner {
			t.Errorf("job after refused run: %+v", got)
		}
	})

	t.Run("unlabeled volume is held", func(t *testing.T) {
		_, err := cli.VolumeCreate(ctx, volume.CreateOptions{Name: prefix + testPrefix + "bare"})
		must(t, err)
		_, err = d.Run(ctx, Job{Name: testPrefix + "bare", Owner: testOwner, Image: "acme/busybox:1"})
		if !errors.Is(err, ErrHeld) {
			t.Fatalf("Run = %v, want ErrHeld", err)
		}
		v, err := cli.VolumeInspect(ctx, prefix+testPrefix+"bare")
		must(t, err)
		if len(v.Labels) != 0 {
			t.Errorf("volume labels = %v", v.Labels)
		}
		if _, err := d.Get(ctx, testPrefix+"bare"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
	})

	t.Run("unlabeled container is not a job", func(t *testing.T) {
		stray, err := cli.ContainerCreate(ctx, &container.Config{Image: "busybox:1", Cmd: []string{"sleep", "600"}}, nil, nil, nil, prefix+testPrefix+"stray")
		must(t, err)
		must(t, cli.ContainerStart(ctx, stray.ID, container.StartOptions{}))
		if _, err := d.Get(ctx, testPrefix+"stray"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
		if _, err := d.Run(ctx, Job{Name: testPrefix + "stray", Owner: testOwner, Image: "acme/busybox:1"}); err == nil {
			t.Error("Run over an unlabeled container succeeded")
		}
		c, err := cli.ContainerInspect(ctx, prefix+testPrefix+"stray")
		must(t, err)
		if c.ID != stray.ID || !c.State.Running {
			t.Errorf("stray container changed: %s running %v", c.ID, c.State.Running)
		}
		if _, err := cli.VolumeInspect(ctx, prefix+testPrefix+"stray"); err == nil {
			t.Error("Run left a volume for the unlabeled container")
		}
		all, err := d.List(ctx, testOwner)
		must(t, err)
		for _, s := range all {
			if s.Name == testPrefix+"stray" {
				t.Error("List holds the unlabeled container")
			}
		}
	})

	t.Run("kill refuses a volume of another owner", func(t *testing.T) {
		name := testName("mismatch")
		_, err := cli.VolumeCreate(ctx, volume.CreateOptions{Name: name, Labels: map[string]string{labelOwner: testOther}})
		must(t, err)
		c, err := cli.ContainerCreate(ctx, &container.Config{
			Image: "busybox:1", Cmd: []string{"sleep", "600"},
			Labels: map[string]string{labelJob: testPrefix + "mismatch", labelOwner: testOwner},
		}, nil, nil, nil, name)
		must(t, err)
		st, err := d.Get(ctx, testPrefix+"mismatch")
		must(t, err)
		if err := d.Kill(ctx, st); !errors.Is(err, ErrHeld) {
			t.Errorf("Kill = %v, want ErrHeld", err)
		}
		if _, err := cli.ContainerInspect(ctx, c.ID); err != nil {
			t.Errorf("container after refused Kill: %v", err)
		}
		if _, err := cli.VolumeInspect(ctx, name); err != nil {
			t.Errorf("volume after refused Kill: %v", err)
		}
	})

	t.Run("kill releases the name", func(t *testing.T) {
		must(t, cli.ContainerRemove(ctx, keepID, container.RemoveOptions{Force: true}))
		other := keep
		other.Owner = testOther
		other.Cmd = []string{"sh", "-c", "ls -A /data; echo done; sleep 600"}
		if _, err := d.Run(ctx, other); !errors.Is(err, ErrHeld) {
			t.Fatalf("Run on a volume without a container = %v, want ErrHeld", err)
		}
		if _, err := d.Get(ctx, testPrefix+"keep"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get = %v, want ErrNotFound", err)
		}
		st, err := d.Run(ctx, keep)
		must(t, err)
		must(t, d.Kill(ctx, st))
		if _, err := cli.ContainerInspect(ctx, st.ID); !client.IsErrNotFound(err) {
			t.Errorf("container after Kill: %v", err)
		}
		if _, err := cli.VolumeInspect(ctx, prefix+testPrefix+"keep"); !client.IsErrNotFound(err) {
			t.Errorf("volume after Kill: %v", err)
		}
		got, err := d.Run(ctx, other)
		must(t, err)
		waitFor(t, "empty /data", func() bool {
			out, err := d.Logs(ctx, got.ID, 100)
			return err == nil && out == "done\n"
		})
	})

	t.Run("image volumes survive a replace and go with Kill", func(t *testing.T) {
		vol := Job{Name: testPrefix + "vol", Owner: testOwner, Image: "acme/registry:3", Restart: true}
		before := volumeNames(t, cli)
		extra := func() []string {
			var out []string
			for _, n := range volumeNames(t, cli) {
				if !slices.Contains(before, n) {
					out = append(out, n)
				}
			}
			slices.Sort(out)
			return out
		}
		first, err := d.Run(ctx, vol)
		must(t, err)
		kept := extra()
		if len(kept) != 2 || !slices.Contains(kept, prefix+testPrefix+"vol") {
			t.Fatalf("new volumes after run = %v", kept)
		}
		_, err = execOut(cli, first.ID, "sh", "-c", "echo one >/var/lib/registry/f")
		must(t, err)
		st, err := d.Run(ctx, vol)
		must(t, err)
		if got := extra(); !slices.Equal(got, kept) {
			t.Errorf("volumes after replace = %v, want %v", got, kept)
		}
		out, err := execOut(cli, st.ID, "cat", "/var/lib/registry/f")
		must(t, err)
		if out != "one\n" {
			t.Errorf("image volume file after replace = %q", out)
		}
		must(t, d.Kill(ctx, st))
		if got := extra(); len(got) != 0 {
			t.Errorf("new volumes after Kill = %v", got)
		}
	})

	t.Run("a read settles a replace that stopped before its rename", func(t *testing.T) {
		j := Job{Name: testPrefix + "reread", Owner: testOwner, Image: "acme/busybox:1", Cmd: longCmd, Restart: true}
		cur, err := d.Run(ctx, j)
		must(t, err)
		must(t, cli.ContainerRename(ctx, cur.ID, nextPrefix+j.Name))
		got, err := d.Get(ctx, j.Name)
		must(t, err)
		if got.ID != cur.ID {
			t.Errorf("Get = %+v, want %s", got, cur.ID)
		}
		must(t, d.Kill(ctx, got))
	})

	t.Run("job resolves a public name", func(t *testing.T) {
		if _, err := net.LookupHost("example.com"); err != nil {
			t.Skipf("host has no outbound DNS: %v", err)
		}
		st, err := d.Run(ctx, Job{Name: testPrefix + "dns", Owner: testOwner, Image: "acme/busybox:1",
			Cmd: []string{"nslookup", "example.com"}})
		must(t, err)
		var got Status
		waitFor(t, "exited", func() bool {
			got, err = d.Get(ctx, st.Name)
			return err == nil && got.State == "exited"
		})
		out, _ := d.Logs(ctx, got.ID, 100)
		if got.ExitCode != 0 {
			t.Errorf("nslookup exit %d: %s", got.ExitCode, out)
		}
	})
}

func TestNewDockerConfig(t *testing.T) {
	for _, cfg := range []Config{
		{Registry: "r", Runtime: "runsc"},
		{Network: "n", Runtime: "runsc"},
		{Network: "n", Registry: "r"},
	} {
		if _, err := NewDocker(t.Context(), cfg); err == nil {
			t.Errorf("NewDocker(%+v) = nil error", cfg)
		}
	}
}

func pushUnique(t *testing.T, cli *client.Client, addr, repo string) string {
	t.Helper()
	ctx := t.Context()
	maker, err := cli.ContainerCreate(ctx, &container.Config{Image: "busybox:1", Cmd: []string{"sh", "-c", "echo unique >/unique"}}, nil, nil, nil, testPrefix+"maker")
	must(t, err)
	must(t, cli.ContainerStart(ctx, maker.ID, container.StartOptions{}))
	waited, errs := cli.ContainerWait(ctx, maker.ID, container.WaitConditionNotRunning)
	select {
	case <-waited:
	case err := <-errs:
		t.Fatal(err)
	}
	ref := addr + "/" + repo
	_, err = cli.ContainerCommit(ctx, maker.ID, container.CommitOptions{Reference: ref})
	must(t, err)
	pushed, err := cli.ImagePush(ctx, ref, image.PushOptions{RegistryAuth: "e30="})
	must(t, err)
	must(t, jsonmessage.DisplayJSONMessagesStream(pushed, io.Discard, 0, false, nil))
	pushed.Close()
	_, err = cli.ImageRemove(ctx, ref, image.RemoveOptions{})
	must(t, err)
	must(t, cli.ContainerRemove(ctx, maker.ID, container.RemoveOptions{}))

	name, tag, _ := strings.Cut(repo, ":")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v2/"+name+"/manifests/"+tag, nil)
	must(t, err)
	req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json")
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	var m struct {
		Layers []struct{ Digest string }
	}
	must(t, json.NewDecoder(resp.Body).Decode(&m))
	if len(m.Layers) == 0 {
		t.Fatal("manifest has no layers")
	}
	return strings.TrimPrefix(m.Layers[len(m.Layers)-1].Digest, "sha256:")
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

func cleanup(cli *client.Client, addr string) {
	ctx := context.Background()
	rm := container.RemoveOptions{Force: true, RemoveVolumes: true}
	for _, owner := range []string{testOwner, testOther} {
		cs, _ := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", labelOwner+"="+owner))})
		for _, c := range cs {
			_ = cli.ContainerRemove(ctx, c.ID, rm)
		}
	}
	for _, n := range []string{testPrefix + "registry", testPrefix + "maker", testName("stray"), testName("mismatch"), nextPrefix + testPrefix + "foreign"} {
		_ = cli.ContainerRemove(ctx, n, rm)
	}
	for _, owner := range []string{testOwner, testOther} {
		vs, _ := cli.VolumeList(ctx, volume.ListOptions{Filters: filters.NewArgs(filters.Arg("label", labelOwner+"="+owner))})
		for _, v := range vs.Volumes {
			_ = cli.VolumeRemove(ctx, v.Name, true)
		}
	}
	for _, n := range []string{"bare", "stray", "mismatch"} {
		_ = cli.VolumeRemove(ctx, prefix+testPrefix+n, true)
	}
	_ = cli.NetworkRemove(ctx, testNet)
	imgs, _ := cli.ImageList(ctx, image.ListOptions{})
	for _, im := range imgs {
		for _, tag := range im.RepoTags {
			if strings.HasPrefix(tag, addr+"/") {
				_, _ = cli.ImageRemove(ctx, tag, image.RemoveOptions{})
			}
		}
	}
}

func testName(n string) string { return prefix + testPrefix + n }

func testJobs(all []Status) []Status {
	var out []Status
	for _, s := range all {
		if strings.HasPrefix(s.Name, testPrefix) {
			out = append(out, s)
		}
	}
	return out
}

package job

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
)

// fakeDaemon answers the Docker API routes it is given, "METHOD /path", and
// answers 404 to every other.
type fakeDaemon struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string][]byte
	d      *Docker
}

type route func(w http.ResponseWriter, r *http.Request)

func reply(status int, v any) route {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
}

func newFake(t *testing.T, routes map[string]route) *fakeDaemon {
	t.Helper()
	f := &fakeDaemon{bodies: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.41")
		f.mu.Lock()
		f.calls = append(f.calls, key)
		f.mu.Unlock()
		if h, ok := routes[key]; ok {
			h(w, r)
			return
		}
		reply(http.StatusNotFound, map[string]string{"message": "no such " + key})(w, r)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.41"))
	must(t, err)
	f.d = &Docker{cli: cli, cfg: Config{Network: "n", Registry: "r", Runtime: "runsc"}, names: nameLocks{locks: map[string]*nameLock{}}, limit: 300 * time.Millisecond}
	return f
}

func (f *fakeDaemon) index(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Index(f.calls, call)
}

func inspected(id, name, owner string, running bool) types.ContainerJSON {
	return types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{
			ID: id, Name: "/hive-" + name,
			State:      &types.ContainerState{Running: running, Status: "running"},
			HostConfig: &container.HostConfig{},
		},
		Config: &container.Config{Image: "r/acme/app:1", Labels: map[string]string{labelJob: name, labelOwner: owner}},
	}
}

func replaceRoutes(start route) map[string]route {
	vol := volume.Volume{Name: "hive-app", Labels: map[string]string{labelOwner: "acme"}}
	return map[string]route{
		"POST /images/create":           reply(http.StatusOK, nil),
		"GET /containers/hive-app/json": reply(http.StatusOK, inspected("old1", "app", "acme", true)),
		"GET /volumes/hive-app":         reply(http.StatusOK, vol),
		"POST /volumes/create":          reply(http.StatusOK, vol),
		"POST /containers/old1/stop":    reply(http.StatusNoContent, nil),
		"POST /containers/create": func(w http.ResponseWriter, r *http.Request) {
			var body struct{ HostConfig container.HostConfig }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !slices.Equal(body.HostConfig.VolumesFrom, []string{"old1"}) {
				reply(http.StatusBadRequest, map[string]string{"message": "candidate lacks VolumesFrom the old container"})(w, r)
				return
			}
			reply(http.StatusCreated, container.CreateResponse{ID: "new1"})(w, r)
		},
		"POST /containers/new1/start": start,
		"POST /containers/old1/start": reply(http.StatusNoContent, nil),
		"DELETE /containers/new1":     reply(http.StatusNoContent, nil),
	}
}

var app = Job{Name: "app", Owner: "acme", Image: "acme/app:1"}

func TestReplaceOrder(t *testing.T) {
	f := newFake(t, replaceRoutes(reply(http.StatusInternalServerError, map[string]string{"message": "no exec"})))
	if _, err := f.d.Run(t.Context(), app); err == nil || !strings.Contains(err.Error(), "no exec") {
		t.Fatalf("Run = %v, want the start error", err)
	}
	stop, create := f.index("POST /containers/old1/stop"), f.index("POST /containers/create")
	if stop < 0 || create < stop {
		t.Errorf("old stopped at %d, candidate created at %d: want the stop first (%v)", stop, create, f.calls)
	}
	if f.index("POST /containers/old1/start") < 0 {
		t.Errorf("the old job was not restarted: %v", f.calls)
	}
}

func TestRollbackAfterDeadline(t *testing.T) {
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	f := newFake(t, replaceRoutes(hang))
	_, err := f.d.Run(t.Context(), app)
	if err == nil || strings.Contains(err.Error(), "did not restart") {
		t.Fatalf("Run = %v, want a start error with the old job restarted", err)
	}
	if f.index("POST /containers/old1/start") < 0 {
		t.Errorf("the old job was not restarted: %v", f.calls)
	}
}

func TestDiscardAbsent(t *testing.T) {
	routes := replaceRoutes(reply(http.StatusInternalServerError, map[string]string{"message": "no exec"}))
	delete(routes, "DELETE /containers/new1")
	f := newFake(t, routes)
	start := time.Now()
	_, _ = f.d.Run(t.Context(), app)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Run took %v with the candidate already gone", took)
	}
	if n := strings.Count(strings.Join(f.calls, "\n"), "DELETE /containers/new1"); n != 1 {
		t.Errorf("%d removals of an absent container, want 1", n)
	}
}

func TestFirstDeployFailureFreesName(t *testing.T) {
	for _, existed := range []bool{false, true} {
		vol := volume.Volume{Name: "hive-app", Labels: map[string]string{labelOwner: "acme"}}
		routes := map[string]route{
			"POST /images/create":      reply(http.StatusOK, nil),
			"POST /volumes/create":     reply(http.StatusOK, vol),
			"DELETE /volumes/hive-app": reply(http.StatusNoContent, nil),
			"POST /containers/create":  reply(http.StatusInternalServerError, map[string]string{"message": "disk full"}),
		}
		if existed {
			routes["GET /volumes/hive-app"] = reply(http.StatusOK, vol)
		}
		f := newFake(t, routes)
		if _, err := f.d.Run(t.Context(), app); err == nil {
			t.Fatal("Run succeeded")
		}
		if got := f.index("DELETE /volumes/hive-app") >= 0; got == existed {
			t.Errorf("volume existed %v, removed %v", existed, got)
		}
	}
}

func TestListInspectsOnlyOwn(t *testing.T) {
	list := []types.Container{
		{ID: "a1", Names: []string{"/hive-a"}, Labels: map[string]string{labelJob: "a", labelOwner: "acme"}},
		{ID: "b1", Names: []string{"/hive-b"}, Labels: map[string]string{labelJob: "b", labelOwner: "other"}},
		{ID: "c1", Names: []string{"/next-hive-c"}, Labels: map[string]string{labelJob: "c", labelOwner: "acme"}},
	}
	f := newFake(t, map[string]route{
		"GET /containers/json":    reply(http.StatusOK, list),
		"GET /containers/a1/json": reply(http.StatusOK, inspected("a1", "a", "acme", true)),
		"GET /containers/b1/json": reply(http.StatusInternalServerError, map[string]string{"message": "broken"}),
	})
	got, err := f.d.List(t.Context(), "acme")
	if err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("List = %+v, %v, want job a only", got, err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "b1") || strings.Contains(c, "c1") {
			t.Errorf("List inspected an unrelated container: %s", c)
		}
	}
}

// replaceWorld is a dockerd holding the containers of job app: old1, the running
// job, then new1 and new2 as replaces create them. It answers as a real
// dockerd does.
type replaceWorld struct {
	mu       sync.Mutex
	name     map[string]string // container id -> name, absent once removed
	state    map[string]string // container id -> created, running, restarting or exited
	crash    bool              // new1's command exits at once, under restart: true
	starting func()            // runs while dockerd starts new1
	started  func()            // runs once new1 is running
	doomed   bool              // new1 was removed while it started
	made     int               // containers created
}

func errReply(status int, text string) route {
	return reply(status, map[string]string{"message": text})
}

func (h *replaceWorld) routes() map[string]route {
	vol := volume.Volume{Name: "hive-app", Labels: map[string]string{labelOwner: "acme"}}
	locked := func(f func(w http.ResponseWriter, r *http.Request)) route {
		return func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			defer h.mu.Unlock()
			f(w, r)
		}
	}
	routes := map[string]route{
		"POST /images/create":   reply(http.StatusOK, nil),
		"GET /volumes/hive-app": reply(http.StatusOK, vol),
		"POST /volumes/create":  reply(http.StatusOK, vol),
		"POST /containers/create": locked(func(w http.ResponseWriter, r *http.Request) {
			h.made++
			id := "new" + strconv.Itoa(h.made)
			h.name[id], h.state[id] = r.URL.Query().Get("name"), "created"
			reply(http.StatusCreated, container.CreateResponse{ID: id})(w, r)
		}),
	}
	for _, id := range []string{"old1", "new1", "new2"} {
		routes["POST /containers/"+id+"/stop"] = locked(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := h.name[id]; !ok {
				errReply(http.StatusNotFound, "No such container: "+id)(w, r)
				return
			}
			h.state[id] = "exited"
			reply(http.StatusNoContent, nil)(w, r)
		})
		routes["DELETE /containers/"+id] = locked(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := h.name[id]; !ok {
				errReply(http.StatusNotFound, "No such container: "+id)(w, r)
				return
			}
			if h.state[id] == "starting" {
				h.doomed = true // dockerd finishes the start, then kills and removes the container
			} else {
				delete(h.name, id)
			}
			reply(http.StatusNoContent, nil)(w, r)
		})
		routes["POST /containers/"+id+"/rename"] = locked(func(w http.ResponseWriter, r *http.Request) {
			to := r.URL.Query().Get("name")
			switch _, ok := h.name[id]; {
			case !ok:
				errReply(http.StatusNotFound, "No such container: "+id)(w, r)
			case h.name[id] == to:
				errReply(http.StatusInternalServerError, "Renaming a container with the same name as its current name")(w, r)
			case h.state[id] == "restarting":
				errReply(http.StatusInternalServerError, "sandbox of "+id+" not found")(w, r)
			default:
				h.name[id] = to
				reply(http.StatusNoContent, nil)(w, r)
			}
		})
		routes["POST /containers/"+id+"/start"] = func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			if _, ok := h.name[id]; !ok {
				h.mu.Unlock()
				errReply(http.StatusNotFound, "No such container: "+id)(w, r)
				return
			}
			h.state[id] = "starting"
			h.mu.Unlock()
			if id == "new1" && h.starting != nil {
				h.starting()
			}
			h.mu.Lock()
			h.state[id] = "running"
			if id == "new1" && h.crash {
				h.state[id] = "restarting"
			}
			if id == "new1" && h.doomed {
				delete(h.name, id)
			}
			h.mu.Unlock()
			if id == "new1" && h.started != nil {
				h.started()
			}
			reply(http.StatusNoContent, nil)(w, r)
		}
	}
	for _, ref := range []string{"old1", "new1", "new2", "hive-app", "next-hive-app"} {
		routes["GET /containers/"+ref+"/json"] = locked(func(w http.ResponseWriter, r *http.Request) {
			for id, name := range h.name {
				if id != ref && name != ref {
					continue
				}
				st := h.state[id]
				started := "0001-01-01T00:00:00Z"
				if st != "created" && st != "starting" {
					started = "2026-12-19T00:00:00Z"
				}
				if st == "starting" {
					st = "created"
				}
				reply(http.StatusOK, types.ContainerJSON{
					ContainerJSONBase: &types.ContainerJSONBase{
						ID: id, Name: "/" + name,
						State: &types.ContainerState{Status: st, Running: st == "running" || st == "restarting",
							Restarting: st == "restarting", StartedAt: started},
						HostConfig: &container.HostConfig{},
					},
					Config: &container.Config{Image: "r/acme/app:1", Labels: map[string]string{labelJob: "app", labelOwner: "acme"}},
				})(w, r)
				return
			}
			errReply(http.StatusNotFound, "No such container: "+ref)(w, r)
		})
	}
	return routes
}

func newReplaceWorld(t *testing.T) (*replaceWorld, *fakeDaemon) {
	h := &replaceWorld{name: map[string]string{"old1": "hive-app"}, state: map[string]string{"old1": "running"}}
	return h, newFake(t, h.routes())
}

func (h *replaceWorld) job() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, name := range h.name {
		if name == "hive-app" {
			return id + " " + h.state[id]
		}
	}
	return "absent"
}

// A lookup of job app by a second process, `hive enter` with its
// own name locks) leaves a replace the daemon is running alone.
func TestReadDuringReplace(t *testing.T) {
	for _, when := range []string{"while the replacement starts", "once the replacement runs"} {
		t.Run(when, func(t *testing.T) {
			h, f := newReplaceWorld(t)
			enter := &Docker{cli: f.d.cli, cfg: f.d.cfg, names: nameLocks{locks: map[string]*nameLock{}}, limit: f.d.limit}
			login := func() { _, _ = enter.Get(context.Background(), "app") }
			if when == "while the replacement starts" {
				h.starting = login
			} else {
				h.started = login
			}
			_, err := f.d.Run(t.Context(), app)
			if got := h.job(); err != nil || got != "new1 running" {
				t.Errorf("job_run with one login %s: err = %v, job app is %s, want no error and new1 running\ndocker calls: %v", when, err, got, f.calls)
			}
		})
	}
}

// A healthy service job is replaced by one whose command exits at once, so
// docker holds the replacement between restarts when hive renames it.
func TestReplaceByCrashLoop(t *testing.T) {
	h, f := newReplaceWorld(t)
	h.crash = true
	if _, err := f.d.Run(t.Context(), Job{Name: "app", Owner: "acme", Image: "acme/app:1", Restart: true}); err != nil {
		t.Errorf("job_run of the crash loop: %v", err)
	}
	if _, err := f.d.Get(t.Context(), "app"); err != nil {
		t.Errorf("lookup for job_logs and job_kill: %v", err)
	}
	if _, err := f.d.Run(t.Context(), app); err != nil {
		t.Errorf("job_run of the fixed job: %v", err)
	}
	if got := h.job(); got != "new2 running" {
		t.Errorf("job app is %s, want new2 running; containers %v", got, h.name)
	}
}

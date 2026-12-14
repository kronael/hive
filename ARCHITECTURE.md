# hive architecture

Where does each component live, and how do requests flow through it?
See [README.md](README.md) for setup and [BUGS.md](BUGS.md) for limits.

## The box runs on one server

```
routd (MCP), operator (REST, push), browser (HTTPS) ─► Caddy
  Control requests ─► hive socket
  Image requests   ─► hive verdict ─► registry
  Job hostname     ─► Docker DNS ─► job
authd keys ─► hive under systemd ─► dockerd ─► jobs under runsc
SSH client ─► sshd ─► hive enter <owner> ─► docker exec ─► job
```

`D` is the configured hive domain. Caddy joins the job and registry networks.
The [registry unit](box/hivebox-registry.service) exposes host pulls on loopback
and installs a `DOCKER-USER` drop rule for forwarded traffic at startup.

## Package flow and repository map

The figures describe the first slice. The map marks its planned paths.

```
main ──► api ──┬──► auth ──► authd key set
               └──► job  ──► dockerd ──► loopback registry
```

| Path | Owns |
|---|---|
| `main.go` (planned) | Socket daemon and `hive enter` entry point. Sets the job network, registry address and runtime. |
| `auth/auth.go`, `auth/authtest/` | Verifier, scope matching, folder rules and a test token issuer. |
| `job/job.go`, `job/docker.go` | `Job`, `Status`, validation, docker storage and container presets. |
| `api/api.go`, `api/mcp.go` (planned) | Shared actions and the REST and MCP mounts. |
| `api/registry.go`, `api/ssh.go`, `api/enter.go` | Registry verdict, certificate signing and access checks for `docker exec`. |
| `box/` | The three systemd units, Caddyfile and sshd drop-in. The presets share the binary's network and registry constants, so minsrv copies them from the hive checkout. |
| `go.mod`, `Makefile`, lint and hook config | Module `github.com/kronael/hive`, Go 1.27 with toolchain `go1.27.3`, build, lint, test and e2e gates. |
| `e2e/host/`, `e2e/host.yml` | Disposable systemd host. |
| `e2e/box.yml`, `e2e_test.go`, `e2e_ssh_test.go` (planned) | Installed-box checks `TestBox`, `TestSSH`, `TestLogs` and `TestBudget`. |
| `arizuko/` | Package manifest, installer, connector, operator guide and `ship` skill for webs, hubs and apps. The installer pins `crane` v0.22.1. The package and API live in the same repository. |
| minsrv `ansible/roles/{common,hive}/`, `ansible/tests/` | Registers gVisor and enables sshd drop-ins in `common`. Installs the box in `hive`. Tests render the role templates. |
| arizuko `cmd/arizuko/{token,send}.go`, `auth/jwks.go` | Proposed `--aud` minting option and rejection of audience-bound tokens by arizuko's Go verifiers. |

The `docker/docker` v27.5.1 client negotiates the API version with dockerd
(`job/docker.go:51`). The verifier uses go-jose and go-oidc.

## docker stores jobs and name claims

| Data | Source of truth | Readers |
|---|---|---|
| Job and state | docker container `hive-<name>` with matching `hive.job` and valid `hive.owner` labels | API, Caddy's `ask` check, `hive enter` |
| Name claim and job files | docker volume `hive-<name>` with a `hive.owner` label, mounted at `/data` | `job_run` and `job_kill` for the claim, the job for its files |
| Image repositories and blobs | Registry [data mount](box/hivebox-registry.service#L20) | Push and pull clients, dockerd. docker keeps its pulled images separately. |
| TLS certificates | Caddy's [data mount](box/hivebox-proxy.service#L21) | Caddy |
| Bearer signing keys | authd, via the public key set at `GET /v1/keys` | hive's verifier |
| SSH CA and host keys | Ed25519 CA key on disk, owned by `hive` with mode `0600`. The [hive unit](box/hive.service) names the CA key and server host public key. | hive signs user certificates and returns the host public key. sshd reads the CA public key. |

hive reads job state from docker on each request. Job names are DNS labels
of up to 58 characters. Images use a tag or SHA-256 digest in the owner's
repository subtree. Results omit submitted `env`.

`job_run` drains the pull before replacing the container and keeps its volume.
A mutex serializes run and kill. `job_kill` removes the container before
removing the volume and releasing the name.

Each job runs under `runsc` with 512 MiB RAM, zero swap, a 512-process limit,
all capabilities dropped and `no-new-privileges`. hive checks overlay and
limit support at startup. `restart: true` selects `unless-stopped` and false selects `no`.
Its caller sets the deadline, polls for exit and removes the job when done.

The planned `TestBudget` caps hive at 20 MB `VmRSS` and 50 ms CPU over 60 idle
seconds. It caps main-process `VmRSS` for hive, Caddy and registry at 130 MB total
and cached-image startup at 1.0 s p50. In the 2026-12-13 planning VM, the drop in
`MemAvailable` from `/proc/meminfo` over batches of ten idle whoami jobs was about 20 MB per job.

## Caddy sends control requests to the socket

```
Client ─► Caddy ─┬─► control ─► shared gate ─► action ─► docker
                 ├─► images ─► hive verdict ─► registry on allow
                 ├─► daemon health ─► hive
                 └─► job host ──┬─► TLS ask on first issuance ─► hive
                                └─► HTTP upstream ─► job container
```

| Action | REST | MCP arguments | Success |
|---|---|---|---|
| Run or replace | `PUT /v1/jobs/{name}` with `image`, `cmd`, `env`, `restart` as `Job` JSON | `job_run` takes `name`, `image`, optional `cmd`, `env`, `restart` | 200 `Status` |
| List the caller's subtree | `GET /v1/jobs` | `job_list` | 200 array of `Status` sorted by name, or `[]` |
| Delete job and data | `DELETE /v1/jobs/{name}` | `job_kill` takes `name` | 204 |
| Read logs | `GET /v1/jobs/{name}/logs?tail=N` | `job_logs` takes `name` and optional `tail` | 200 plaintext stdout and stderr. `tail` is 1–1000, default 100. |
| Issue an SSH certificate | `POST /v1/ssh_certs` with `public_key` | `ssh_cert` takes `public_key` | 200 with `certificate` and `known_host` |
| Push or pull images | `/v2/*` with the token as Basic password | — | Distribution API response |

`Status` includes the inspected container ID. Actions use that ID so the
authorization applies to the inspected container even during replacement.

`POST /mcp` uses stateless streamable HTTP. Tools return REST bodies as text
or `ok` for 204. Gate failures keep their HTTP status and action failures
return MCP errors. Mutations log `sub`, `owner`, `action`, any job and the run's `image_id`.

REST errors use `{"error":"<text>"}`. Invalid input or an unknown JSON field
gets 400, invalid tokens get 401, and a missing owner, missing scope or image
outside the caller's path gets 403. Foreign and missing jobs share a 404.
A held name gets 409. Other failures return 500 `internal error` and log the cause.

`GET /health` is public. TLS approval requires a valid hostname and an
existing job. The registry gate checks canonical repository paths and every
blob mount `from`. It refuses the catalog and form bodies on POST, PUT and
PATCH (`api/registry.go:59-83`). The internal routes stay on the socket.

## An authd token names one hive and one folder

```
authd signing key ─► tokens with aud=D ──┬─► HIVE_TOKEN ─► routd (MCP)
                                         └─► HIVE_PUSH_TOKEN ─► guest (registry)
authd GET /v1/keys ─► hive verifier ◄── Bearer (REST or MCP), Basic (registry)
                              └─► caller ─┬─► jobs:write ─► job and SSH actions
                                          └─► images:write ─► owner paths
```

hive requires ES256, `iss=authd`, `aud=D` and `iat`. It checks `nbf` and `exp`
with 30 seconds of skew. It accepts `user`, `service` and `downscoped` tokens.
A downscoped token needs `parent_jti`. proxyd routes the key request to authd.

The `arz/folder` claim names the owner and must match Distribution's repository
path grammar. Scopes accept `resource:verb` and `resource:*`. The owner can list,
log, kill and enter jobs in its subtree, using `/` boundaries. Running a job
requires an image in that subtree and a name claim from the exact owner.

proxyd uses the verified bearer subject for login. Hive tokens require the
arizuko L481 proposal at `0e0d12dab4a6f3ef00537fe2145a25882c636b20`, which
adds `--aud` to bearer minting and rejects non-empty `aud` in Go receivers.

Unqualified arizuko citations in this file refer to `6f5097425d20251411edad18abe0ea977dad37e5`.
See `authd/http.go:123`, `auth/jwks.go:94-172`, `auth/es256.go:39-57`,
`auth/scope.go:26-29`, `groupfolder/folder.go:25-42` and `proxyd/main.go:864`.
[Distribution path grammar](https://github.com/distribution/reference/blob/v0.6.0/regexp.go).

## sshd admits a certificate and forces one command

```
Agent public key ─► ssh_cert ─► signed user certificate and server host key
Agent ─► optional egress tunnel ─► sshd as hive ─► hive enter <owner>
                             SSH_ORIGINAL_COMMAND ─► <job> [command]
hive enter ─► validate owner ─► inspect job ─► check subtree ─► docker exec
```

The certificate names principal `hive` and uses the caller's `sub` as key ID.
It lasts 10 minutes or until the bearer expires, whichever comes first. It sets
the critical forced command `hive enter <owner>` and the sole
extension `permit-pty`. The agent pins the host key returned over TLS.

The [sshd drop-in](box/sshd_hive.conf) confines login to the hive CA.
The owner grammar keeps the forced command's argument literal. `hive enter`
rechecks owner and job, then calls `docker exec` by ID for `sh` or `sh -c <command>`.
A foreign or missing job gives `no such job` and exit 1.

The optional SSH tunnel uses arizuko's folder egress policy
(`groupfolder/folder.go:71-86`, `egress/proxy.go:204-222`).

## A Nomad job becomes one container

| Nomad | hive | Scope left out |
|---|---|---|
| Job, task group, task | One container per job. Related jobs share the docker network. | Task groups |
| Service and batch | The `restart` flag. For periodic work, arizuko's `ScheduleLoop` starts an agent turn that calls `job_run`. | `system`, `sysbatch`, periodic and parameterized jobs |
| Allocation | One container on the server | Placement, rescheduling, evaluations |
| Task driver | docker with `runsc` | `exec`, `java`, `raw_exec`, driver interface |
| Server with Raft and scheduler | The local host is the placement | Cluster scheduler |
| Client | hive | Fingerprinting, node pools |
| Namespaces and ACL tokens | The arizuko folder in the token | A separate identity system |
| Consul, templates, Vault | Docker DNS and env at submit from arizuko secrets | Service mesh, secret store |
| Deployments and updates | Remove the container, then start its replacement | Rolling, canary and blue-green deploys |
| Host and CSI volumes | One docker volume per job at `/data`, kept across `job_run` | CSI and separate volume claims |
| `alloc exec` and `alloc logs` | SSH and `job_logs` | Web UI, event stream |
| Resources and bin packing | One memory and process preset | Per-job sizing, preemption, autoscaling |

Source in arizuko: `ARCHITECTURE.md:298` for `ScheduleLoop` and in-process ingest.

## Each service in the box has one job

| Job | Tool | Reason | Constraint |
|---|---|---|---|
| Run containers | dockerd | Owns restarts, boot and container state. `docker ps` lists jobs. | systemd supervises the box units. A unit per job would add a `docker run` client and duplicate job state. |
| Isolate tenant code | gVisor `runsc` | hive and arizuko turns can share one runtime registration. | minsrv `common` registers it when `gvisor_channel` is set. The overlay needs an explicit `runsc_args` value. |
| Route job HTTP | Caddy | Maps the first host label to the Docker DNS name without a route table or reload. | Caddy and the nginx role need the same public listeners. |
| Issue TLS certificates | Caddy on-demand TLS and `ask` | One certificate per new job name, without per-job DNS plugins or certbot. | A dedicated registered domain reserves the Let's Encrypt budget of 50 new certificates per registered domain every 7 days. |
| Store images | CNCF Distribution | docker, crane and skopeo use the same protocol. The repository path is the tenant boundary. | The registry and docker both store images on the host disk. Tenant images are the exception to minsrv's no-registry rule for its own services. |
| Enter containers | OpenSSH user certificates | A short certificate and forced command avoid a stored SSH key list. | Group `docker` is root-equivalent. The forced command confines the session. |
| Supervise box processes | systemd | Supervises dockerd, hive, Caddy and registry. | Bind mounts keep Caddy and registry data across container replacement. |
| File logs | docker `syslog`, facility `local3`, tag `hive-<name>` | rsyslog files the stream under `/srv/log/<host>/<program>/`. `docker logs` reads it back. | Lines containing `ERROR`, `rror`, `xception`, `WARN`, `arning`, `raceback` or `raise` also go to the host's `errors/` file. The role keeps the files indefinitely by default. |

`runsc_args` defaults to `[]`. The operator must include
`--overlay2=root:memory,size=64m` for hive. To share the registration with
arizuko, use exactly `--directfs=false`, `--overlay2=root:memory,size=64m` and
`--gvisor-marker-file=true` (`runed/gvisorhost.go:93-97`).

Sources in minsrv at `2b41f5a2fea4363def8fc2d9f389086285cc97c8`.
`README.md:3,8,17-21` and, under `ansible/`, `roles/common/defaults/main.yml:25-28`,
`roles/hive/tasks/main.yml:25-28`, `roles/docker-service/templates/service.j2`,
`roles/rsyslog/templates/services.conf.j2:54-67` and `roles/rsyslog/defaults/main.yml:3`.
[Let's Encrypt rate limits](https://letsencrypt.org/docs/rate-limits/#new-certificates-per-registered-domain).

## Platform choice

The chosen platform is Docker with a thin hive deployed by minsrv. On one
server it shares the dockerd that arizuko already uses.

| Platform | Added RAM (basis varies) | gVisor | Proxy and TLS | Exec and SSH | Several servers | hive Go estimate | Alongside arizuko |
|---|---|---|---|---|---|---|---|
| Docker and hive via minsrv (chosen) | About 100 MB idle, summed main-process `VmRSS`. Excludes dockerd and shims. | Docker `runsc` registration | Caddy on demand | OpenSSH certificates and `docker exec` | One hive per server, configured placement | About 900 lines | Shares dockerd and can share `runsc` with runed |
| k3s preset and hive | 386 MiB with Traefik, metrics-server and ServiceLB disabled. 648 MiB stock. Single-node cgroup anonymous memory includes the control plane, containerd and a two-pod app. | `gvisor` RuntimeClass, containerd template and `io.containerd.runsc.v1` shim. k3s does not auto-detect `runsc`. | Bundled Traefik | `kubectl exec`. SSH needs the same certificate code. | `k3s agent` join, scheduler, overlay network | About 800 lines. Auth, REST, MCP and SSH stay. Docker calls become manifests and exec. | Adds containerd, an image store and CNI and kube-proxy rules beside the host iptables rules. |
| Nomad and hive | Separate community reports for server and agent, below. | Docker driver with `runsc` added to `allow_runtimes` | Separate proxy | `alloc exec` for docker | Node join | About 800 lines | Business Source License 1.1 on the 1.7+ lines and the 1.5.13+ and 1.6.6+ patch lines |

- Docker, 2026-12-13 planning VM. `VmRSS` from `/proc/<pid>/status` was
  11,936 KiB for the hive stand-in, 47,480 KiB for Caddy and 39,904 KiB for the registry.
- k3s, 2026-12-03, v1.35.10+k3s1, with `--disable=traefik,metrics-server,servicelb`
  for the smaller figure. [k3s RAM measurements](https://www.rakibulinux.com/blogs/k3s-vs-kubernetes-production).
- Nomad server, 2021-09-03. Reported RES rose from 85 to 103 MB over 15.5
  hours with a periodic batch job. [Server report](https://discuss.hashicorp.com/t/tips-for-running-nomad-in-resource-constrained-environments/28973/5).
- Nomad agent, 2023-07-03. The reported post-restart 0.1% of 128,802.9 MiB
  implies about 129 MiB from a rounded percentage. The supplied profiles
  came from servers with Raft allocations. The reporter closed the issue
  as unreproducible on 2023-08-07. [Agent report](https://github.com/hashicorp/nomad/issues/17789).

When hive stops, jobs with issued certificates keep serving. The API, new
certificates and pushes stop. Switch to k3s for a second runner that needs
automatic placement or failover, with at least 2 cores and 2 GB per server.
A k3s host running arizuko's gVisor turns needs both containerd and dockerd.
RuntimeClass mapping with `k3s --docker` remains unverified.

[k3s requirements](https://docs.k3s.io/installation/requirements), [containerd templates](https://docs.k3s.io/advanced), [gVisor on containerd](https://gvisor.dev/docs/user_guide/containerd/quick_start/) and [Nomad Docker driver](https://developer.hashicorp.com/nomad/docs/deploy/task-driver/docker).
Nomad license files for [1.5.13](https://github.com/hashicorp/nomad/blob/v1.5.13/LICENSE), [1.6.6](https://github.com/hashicorp/nomad/blob/v1.6.6/LICENSE) and [1.7.0](https://github.com/hashicorp/nomad/blob/v1.7.0/LICENSE).

## Jobs use image defaults and a data volume

| Feature | First slice | Mechanism or trigger |
|---|---|---|
| Health checks | No | Docker may run an image's `HEALTHCHECK`. An unhealthy job can still show `running`. Restart policies act on container exits (`job/docker.go:88-91,205`). |
| Custom domains | Deferred | The first domain needs a host-to-job field. |
| Login-gated jobs | Deferred | The TLS front can use Caddy `forward_auth` to proxyd's `/auth/forward`. |
| Image builds from Dockerfiles or git | No | In the guest, `crane append` pushes a layer over a base image without a daemon. |
| Backups | None | Job volumes sit outside `/srv/data`. |
| Network isolation | Shared network and open egress | Per-owner networks would require the proxy to join each network. |

The first slice omits replicas, rolling deploys, per-job sizing, per-owner quotas, metrics, a dashboard and OpenAPI.

| Part | Tool | Tenant isolation | First slice |
|---|---|---|---|
| Shared database | ExtendDB over PostgreSQL | One account per tenant, with server policies on table prefixes | Deferred until a job needs it |
| Agent homes | arizuko's `<data_dir>/groups/<folder>/`, served over WebDAV by `davd` | A folder's directory mounts in its guests only | One per-job volume at `/data` |
| S3-like storage | Versity S3 Gateway, stateless, Apache-2.0, POSIX backend | One access key per tenant bound to its bucket directory, pending verification | Deferred until a consumer exists |
| Scheduling | Docker restart policy and hive admission | Owner containment on every action | Local placement with no scheduler loop |

See arizuko `INSTALL.md:337-345` and `ARCHITECTURE.md:126-134` for ExtendDB.
[Versity S3 Gateway](https://github.com/versity/versitygw).

## End state with arizuko

```
Browsers and webhooks ─► Caddy ─┬─► job host ─┬─► app
                                │             └─► agent machine (9/54, step 2)
                                └─► instance host ─► proxyd's published port (step 1)
arizuko compose unit ─► routd ─► runed ─► turn guest
                        │                    └─► egress proxy ─► sshd ─► job
                        └─► hive connector ─► Caddy ─► hive API
```

0. The first slice runs transient and long-running apps. It uses one connector,
   two folder secrets, tool grants, the proposed audience rule and the package.
   arizuko installs the package from a path or `github.com/<owner>/<repo>/<dir>@<ref>`.
1. The TLS front uses one host-to-upstream list to send each whole instance
   host to proxyd's published port. The nginx vhost source is morha at
   `b2e059c00f61f020f06e02f546d58d92cb075a18`,
   `ansible/host_vars/hel1.quantblue.tech/vars:354-378`.
2. The agent machine of arizuko 9/54 uses a long-running job, volume and SSH
   login. Hive owns provisioning and images. A persistent root and approval
   of the 9/54 lifecycle are prerequisites for files, installed software and
   long-lived processes to live outside the turn guest.
3. With several servers, each runs hive, the registry is shared, and the
   operator configures a folder's server. Automatic placement triggers the k3s choice.

| arizuko part | Reason it runs there | Condition for moving |
|---|---|---|
| proxyd web tree, `/pub`, `/priv`, `W.<HOSTING_DOMAIN>` | A static page needs no per-page process. A job needs a sandbox and certificate. | The agent's files live in its hive machine. A web that needs a process can run as a job. |
| proxyd route rows | proxyd reads the live routes as they change. | Never. Step 1 fronts proxyd. |
| runed and its substrates | `Runtime.Run(ctx, Turn)` is synchronous, takes stdin and ends when routd drops the request. `job_run` returns at start and the job outlives the caller. | A second runner and a signed spec for the turn sandbox. |
| arizuko daemons | KVM runed needs `/dev/kvm`, `/dev/vhost-vsock`, `/dev/net/tun`, `NET_ADMIN` and `SYS_ADMIN`. gVisor runed needs `SYS_ADMIN` and the Docker socket. | Never. One `arizuko_<instance>` compose unit runs beside the box. |

Moving turns requires changing arizuko 8/41 to ship `Runtime`, `Turn`, both
substrates, `turnwire` and the parts of `container`, `safefs` and `mountsec`
they use. The substrates import arizuko internals. Turns mount same-host
directories named by a trusted caller. On one server, scheduling adds a hop.

See arizuko `EXTENDING.md:223-242`, `proxyd/README.md` § Entry points,
`proxycfg/README.md`, `runed/runtime.go:14-35`, `compose/compose.go:1191-1213`
and `tests/components/imports_test.go:23-28`.

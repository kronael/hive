# hive architecture

See [setup](README.md) and [operating limits](BUGS.md).

## The box runs on one server

```
routd (MCP), operator (REST, push), browser (HTTPS) ─► Caddy
  Control requests ─► hive socket
  Image requests   ─► hive verdict ─► registry
  Job hostname     ─► Docker DNS ─► job
authd keys ─► hive under systemd ─► dockerd ─► jobs under runsc
SSH client ─► sshd ─► hive enter <owner> ─► docker exec ─► job
```

Caddy joins the job and registry networks. The units pin `caddy:2.11.9` and
`registry:3.1.4`. The registry reads its HTTP secret from `/etc/hive/registry.env`,
which the role writes once.
The [registry unit](box/hivebox-registry.service) exposes host pulls on loopback.
The [firewall unit](box/hive-firewall.service) loads [`box/hive.nft`](box/hive.nft),
table `inet hive`, before `docker.service` starts, so the rules exist before
dockerd restarts any job. The box units require it, so hive, Caddy and the registry
stay down without the rules. The rules:

- No host process with uid other than 0 reaches the registry, at `127.0.0.1:5000`
  or at its bridge address. The first rule matches the conntrack original
  destination, so it holds whether docker-proxy or a DNAT rule serves the port;
  the second matches the output interface `hivebox`.
- Forwarded traffic into `hivebox` on port 5000 from any other interface is dropped.
- Forwarded traffic from the `hive` bridge to any other interface is dropped when
  its destination is in 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16,
  172.16.0.0/12 or 192.168.0.0/16. Jobs keep their public egress and each other.
- New connections from host processes with uid other than 0 into the `hive` bridge
  are rejected, so a host user cannot reach a job's port. Caddy joins the bridge
  and dockerd runs as root.
- New connections from the `hive` bridge to the host are dropped, except TCP 80
  and 443. docker's DNAT skips traffic from that bridge, so those two reach
  docker-proxy through the host address and jobs can fetch the box's public URLs.
  Replies to connections the host opened, such as docker-proxy's to Caddy, pass.

Both networks have a bridge named after them, which the role asserts. The role
installs `nftables` for the `nft` command and leaves `nftables.service` disabled.

## Package flow and repository map

```
main ──► api ──┬──► auth ──► authd key set
               └──► job  ──► dockerd ──► loopback registry
```

| Path | Owns |
|---|---|
| `main.go` | Socket daemon and `hive enter` entry point. Sets the job network, registry address and runtime. |
| `auth/auth.go`, `auth/authtest/` | Verifier, scope matching, folder rules and a test token issuer. |
| `job/job.go`, `job/docker.go` | `Job`, `Status`, validation, docker storage and container presets. |
| `api/api.go`, `api/mcp.go` | Shared actions and the REST and MCP mounts. |
| `api/registry.go`, `api/ssh.go`, `api/enter.go` | Registry verdict, certificate signing and access checks for `docker exec`. |
| `box/` | The four systemd units, the nftables ruleset, Caddyfile, sshd drop-in and the jobs' `resolv.conf`. The presets share the binary's network and registry constants, so minsrv copies them from the hive checkout. |
| `go.mod`, `Makefile`, `.golangci.yml`, `.pre-commit-config.yaml` | Module `github.com/kronael/hive`, Go 1.27 with toolchain `go1.27.5`, and the build, lint, test and e2e gates. |
| `e2e/`, `e2e_test.go`, `e2e_ssh_test.go` | Disposable systemd host, box install and checks `TestBox`, `TestSSH`, `TestLogs` and `TestBudget`. `make test-e2e` also runs `job.TestDocker` there. |
| `arizuko/` | Package manifest, installer, connector, operator guide and `ship` skill for webs, hubs and apps. The installer pins `crane` v0.22.1. The package and API live in the same repository. |

The `docker/docker` v27.5.1 client negotiates the API version in `job.NewDocker`.
The go-jose verifier fetches the key set on a miss, at most once per 10 seconds.

## docker stores jobs and name claims

| Data | Source of truth | Readers |
|---|---|---|
| Job and state | docker container `hive-<name>` with matching `hive.job` and valid `hive.owner` labels | API, Caddy's `ask` check, `hive enter` |
| Name claim and job files | docker volume `hive-<name>` with a `hive.owner` label, mounted at `/data` | `job_run` and `job_kill` for the claim, the job for its files |
| Image repositories and blobs | Registry [data mount](box/hivebox-registry.service) | Push and pull clients, dockerd. docker keeps its pulled images separately. |
| TLS certificates | Caddy's [data mount](box/hivebox-proxy.service) | Caddy |
| Bearer signing keys | authd, via the public key set at `GET /v1/keys` | hive's verifier |
| SSH CA and host keys | Ed25519 CA key on disk, owned by `hive` with mode `0600`. The [hive unit](box/hive.service) names the CA key and server host public key. | hive signs user certificates and returns the host public key. sshd reads the CA public key. |

hive reads job state from docker on each request. Job names are DNS labels
of up to 58 characters. Images use a tag or SHA-256 digest. `auth.OwnsRepo`
requires one repository component directly below the exact owner. For owner
`acme/web`, use `acme/web/app:1`. Results omit submitted `env`.

`job_run` drains the pull before replacing the container and keeps its volume.
A lock per job name serializes run and kill of one name. Different names never
wait on each other. A replace creates the new container as `next-hive-<name>`,
stops the old one, starts the new one, then removes the old one and renames the
new one to `hive-<name>`. If the new one does not start, hive removes it,
starts the old one again when it was running and returns the start error. Two
containers never run on one `/data` volume. `job_kill` removes the container
before removing the volume and releasing the name.

One settle step, under the name lock, finishes a replace that stopped early. A
`next-hive-<name>` with label `hive.job=<name>` and the owner of the volume
`hive-<name>` takes the name when it is running or has started and exited (the
old container is removed first) and is removed when it never started. Run and Kill settle first, and hive settles
every `next-hive-*` container at startup. Any other container named
`next-hive-<name>` is never touched, and Run answers 409 held. Hive waits up to
`job.FinishTime` plus 10 seconds on shutdown and the unit allows 60. A request
context ends at SIGTERM, so a replace still pulling or waiting for the name lock
stops and keeps the old job; a replace past that point finishes. A hard crash between stopping the old
container and starting the new one leaves the old one stopped
([JOB-REPLACE-CRASH](BUGS.md#resources-and-storage)).

Each job runs under `runsc` with 1 CPU, 512 MiB RAM, zero swap, a 512-process
limit, all capabilities dropped and `no-new-privileges`. `containerSpec`
disables Docker image health checks. hive checks overlay and limit support
at startup. `restart: true` selects `unless-stopped` and false selects `no`.
The caller sets the deadline, polls for exit and removes the job when done.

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
or `ok` for 204. The bearer gate runs first. With valid credentials, other methods
get 405 `POST only`. Action failures return MCP errors with the status and text below.
Successful mutations use the action as the log message and include `sub` and `owner`.
Job mutations log `job`, runs log `image_id`, and `ssh_cert` logs the certificate
`serial` and the public key's SHA-256 `fingerprint`.

REST errors use `{"error":"<text>"}`. Invalid input or an unknown JSON field
gets 400, invalid tokens get 401, and a missing owner, missing scope or image
outside the caller's path gets 403. Foreign and missing jobs share a 404.
A held name gets 409. Docker pull failures return 400, and create or start
failures return 500. Both include Docker's error text. Other action failures
return 500 `internal error` and log the cause in `failure`.

`GET /health` is public. TLS approval requires a valid hostname and an
existing job. The registry gate checks canonical repository paths and every
blob mount `from`. It refuses the catalog and form bodies on POST, PUT and
PATCH (`registryAllows`). The internal routes stay on the socket.

## An authd token names one hive and one folder

```
authd signing key ─► tokens with aud=D ──┬─► HIVE_TOKEN ─► routd (MCP)
                                         └─► HIVE_PUSH_TOKEN ─► guest (registry)
authd GET /v1/keys ─► hive verifier ◄── Bearer (REST or MCP), Basic (registry)
                              └─► caller ─┬─► jobs:write ─► job and SSH actions
                                          └─► images:write ─► owner paths
```

hive requires ES256, a `kid`, `iss=authd`, `aud=D`, `iat`, `nbf` and `exp`. It checks `nbf` and `exp`
with 30 seconds of skew. It accepts `user`, `service` and `downscoped` tokens.
A downscoped token needs `parent_jti`. proxyd routes the key request to authd.

The `arz/folder` claim names the owner and must match Distribution's repository
path grammar. Scopes accept `resource:verb` and `resource:*`. The owner can list,
log, kill and enter jobs in its subtree, using `/` boundaries. Running a job
requires an image and a name claim from the exact owner.

proxyd uses the verified bearer subject for login. Use the arizuko CLI with
`--aud` and Go receivers that reject tokens with an audience. See arizuko L481.

Sources in arizuko: `authd/http.go`, `auth/jwks.go`, `auth/es256.go`,
`auth/scope.go`, `groupfolder/folder.go` and `proxyd/main.go`.
[Distribution path grammar](https://github.com/distribution/reference/blob/v0.6.0/regexp.go).

## sshd admits a certificate and forces one command

```
Agent public key ─► ssh_cert ─► signed user certificate and server host key
Agent ─► optional egress tunnel ─► sshd as hive ─► hive enter <owner>
                             SSH_ORIGINAL_COMMAND ─► <job> [command]
hive enter ─► validate owner ─► inspect job ─► check subtree ─► docker exec
```

The certificate names principal `hive` and uses `<sub> <owner>` as the key ID.
It lasts 10 minutes or until the bearer expires, whichever comes first. It sets
the critical forced command `exec /usr/local/bin/hive enter <owner>` and the sole
extension `permit-pty`. The agent pins the host key returned over TLS.

The [sshd drop-in](box/sshd_hive.conf) confines login to the hive CA.
The owner grammar keeps the forced command's argument literal. `hive enter`
rechecks owner and job, refuses `too many sessions` when the job has 16 running
execs, writes one `job_enter` line to syslog facility `local3`
with the owner, job, command, parent pid and `SSH_CONNECTION`, then replaces itself with
`docker exec` by ID for `sh` or `sh -c <command>`. `SSH_CONNECTION` holds the client
port that sshd's `Accepted publickey ... port N` line names. A refusal writes the same
line with an `err` field. `hive enter` sets the parent-death signal `SIGKILL` first,
so the CLI dies with its sshd session, and exits with an error when its parent
is pid 1 (sshd's session already ended) or is no longer the pid it started under.
A foreign or missing job gives `no such job` and exit 1.

The optional SSH tunnel uses arizuko's folder egress policy in `egress/proxy.go`.

## A Nomad job becomes one container

| Nomad | hive | Scope left out |
|---|---|---|
| Job, task group, task | One container per job. | Task groups |
| Service and batch | The `restart` flag. For periodic work, arizuko's `ScheduleLoop` starts an agent turn that calls `job_run`. | `system`, `sysbatch`, periodic and parameterized jobs |
| Allocation | One container on the server | Placement, rescheduling, evaluations |
| Task driver | docker with `runsc` | `exec`, `java`, `raw_exec`, driver interface |
| Server with Raft and scheduler | The local host is the placement | Cluster scheduler |
| Client | hive | Fingerprinting, node pools |
| Namespaces and ACL tokens | The arizuko folder in the token | A separate identity system |
| Consul, templates, Vault | Docker DNS for Caddy's job lookup, env at submit from arizuko secrets | Service mesh, secret store |
| Deployments and updates | Replace the container, keeping the old one when the new one fails to start | Rolling, canary and blue-green deploys |
| Host and CSI volumes | One docker volume per job at `/data`, kept across `job_run` | CSI and separate volume claims |
| `alloc exec` and `alloc logs` | SSH and `job_logs` | Web UI, event stream |
| Resources and bin packing | One memory, process and CPU preset | Per-job sizing, preemption, autoscaling |

Jobs share the Docker network `hive` and reach each other's ports by IP. The host
drops their new connections to itself, except TCP 80 and 443. Jobs use the
public resolvers in `box/resolv.conf` because runsc cannot reach Docker's
resolver at `127.0.0.11`. Caddy still resolves job names via Docker DNS.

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

minsrv fetches the gVisor signing key from `https://gvisor.dev/archive.key`
and runsc from `https://storage.googleapis.com/gvisor/releases`. The [setup](README.md#set-up-the-box)
matches arizuko's `runed/gvisorhost.go`. See minsrv's `ansible/roles/common/tasks/gvisor.yml`
and `ansible/roles/hive/tasks/main.yml`.
[Let's Encrypt rate limits](https://letsencrypt.org/docs/rate-limits/#new-certificates-per-registered-domain).

## Upgrade restarts

A changed unit file restarts that unit. The Caddyfile restarts Caddy. A changed SSH drop-in reloads sshd. Changes to Docker's
daemon configuration restart Docker and can interrupt jobs. Restarting hive alone
leaves jobs running.

## Restore the box

Follow [Backup and restore](README.md#backup-and-restore). Stop the three box
units and stop jobs without killing them through hive. For each job, record its
state, owner, `cmd`, `env`, `restart` and the digest of the image it runs. A
tag can move after deployment, and the container's `.Image` is an image ID, not
the registry's manifest digest. This prints the state and the digest to submit:

```sh
job=hello
state=$(docker inspect -f '{{.State.Status}}' "hive-$job")
ref=$(docker inspect -f '{{.Config.Image}}' "hive-$job")
id=$(docker inspect -f '{{.Image}}' "hive-$job")
docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$id" | grep "^${ref%[:@]*}@"
echo "$state"
```

Inspect each volume with `docker volume inspect`. Save its contents from
`Mountpoint` along with the name and `hive.owner` label.

Restore the CA and Caddy and registry files with their permissions and
ownership before starting the box. Make the CA key readable by the hive user
on the target. Recreate each volume with
`docker volume create --label "hive.owner=$owner" "hive-$job"` and restore its
contents and permissions. Rerun the play. Submit each job that was running as
`<repository>@sha256:<digest>`, without the registry host. Do not submit a job
whose state was `exited`: it ran to completion, and a new submission would run
it again and repeat its side effects. Keep its restored volume to hold the
name. Check the data and HTTPS endpoint of each submitted job. Fetch a new SSH
host key line if the host key changes.

## Platform choice

| Platform | Added RAM (basis varies) | gVisor | Proxy and TLS | Exec and SSH | Several servers | hive Go lines | Alongside arizuko |
|---|---|---|---|---|---|---|---|
| Docker and hive via minsrv (chosen) | About 100 MB idle, summed main-process `VmRSS`. Excludes dockerd and shims. | Docker `runsc` registration | Caddy on demand | OpenSSH certificates and `docker exec` | One hive per server, configured placement | 1,548 production lines | Shares dockerd and can share `runsc` with runed |
| k3s preset and hive | 386 MiB with Traefik, metrics-server and ServiceLB disabled. 648 MiB stock. Single-node cgroup anonymous memory includes the control plane, containerd and a two-pod app. | `gvisor` RuntimeClass, containerd template and `io.containerd.runsc.v1` shim. k3s does not auto-detect `runsc`. | Bundled Traefik | `kubectl exec`. SSH needs the same certificate code. | `k3s agent` join, scheduler, overlay network | About 800 lines. Auth, REST, MCP and SSH stay. Docker calls become manifests and exec. | Adds containerd, an image store and CNI and kube-proxy rules beside the host iptables rules. |
| Nomad and hive | Separate community reports for server and agent, below. | Docker driver with `runsc` added to `allow_runtimes` | Separate proxy | `alloc exec` for docker | Node join | About 800 lines | Business Source License 1.1 on the 1.7+ lines and the 1.5.13+ and 1.6.6+ patch lines |

### Measurements

- Production lines from `git ls-files '*.go' ':!*_test.go' ':!auth/authtest/*' | xargs wc -l`.
- `TestBudget` caps hive at 20 MiB `VmRSS` and 50 ms CPU over 60 idle seconds.
  It caps summed main-process `VmRSS` at 130 MiB and cached-image startup at 1.0 s p50.
- Docker, 2026-12-13 planning VM. `/proc/<pid>/status` gave 11,936 KiB for the hive stand-in,
  47,480 KiB for Caddy and 39,904 KiB for the registry. Ten idle whoami jobs per batch
  lowered `MemAvailable` in `/proc/meminfo` by about 20 MB per job.
- k3s v1.35.10+k3s1, 2026-12-03. [k3s RAM measurements](https://www.rakibulinux.com/blogs/k3s-vs-kubernetes-production).
- A Nomad server rose from 85 to 103 MB RES over 15.5 hours of periodic batch work.
  [Server report](https://discuss.hashicorp.com/t/tips-for-running-nomad-in-resource-constrained-environments/28973/5).
- A Nomad agent used a reported 0.1% of 128,802.9 MiB after restart, about 129 MiB.
  This rounded figure came from a report with Raft allocations that the reporter could not reproduce.
  [Agent report](https://github.com/hashicorp/nomad/issues/17789).

When hive stops, jobs with issued certificates keep serving. The API, new
certificates and pushes stop. Switch to k3s for a second runner that needs
automatic placement or failover, with at least 2 cores and 2 GB per server.
A k3s host running arizuko's gVisor turns needs both containerd and dockerd.
RuntimeClass mapping with `k3s --docker` remains unverified.

[k3s requirements](https://docs.k3s.io/installation/requirements), [containerd templates](https://docs.k3s.io/advanced), [gVisor on containerd](https://gvisor.dev/docs/user_guide/containerd/quick_start/) and [Nomad Docker driver](https://developer.hashicorp.com/nomad/docs/deploy/task-driver/docker).
Nomad license files for [1.5.13](https://github.com/hashicorp/nomad/blob/v1.5.13/LICENSE), [1.6.6](https://github.com/hashicorp/nomad/blob/v1.6.6/LICENSE) and [1.7.0](https://github.com/hashicorp/nomad/blob/v1.7.0/LICENSE).

## Jobs use image defaults and a data volume

Custom domains need a host-to-job field. Login-gated jobs could use Caddy's
`forward_auth` with proxyd's `/auth/forward`. The guest can push an image layer
with `crane append`. Image builds from Dockerfiles or git, replicas, metrics,
a dashboard and OpenAPI are outside the current scope.

| Part | Tool | Tenant isolation | First slice |
|---|---|---|---|
| Shared database | ExtendDB over PostgreSQL | One account per tenant, with server policies on table prefixes | Deferred until a job needs it |
| Agent homes | arizuko's `<data_dir>/groups/<folder>/`, served over WebDAV by `davd` | A folder's directory mounts in its guests only | One per-job volume at `/data` |
| S3-like storage | Versity S3 Gateway, stateless, Apache-2.0, POSIX backend | One access key per tenant bound to its bucket directory, pending verification | Deferred until a consumer exists |
| Scheduling | Docker restart policy and hive admission | Owner containment on every action | Local placement with no scheduler loop |

See arizuko `INSTALL.md` and `ARCHITECTURE.md` for ExtendDB.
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

0. [Folder setup](arizuko/README.md) connects arizuko to hive for transient and long-running jobs.
1. The TLS front sends each instance hostname to proxyd's published port.
   See `ansible/host_vars/hel1.quantblue.tech/vars` in morha at `b2e059c00f61f020f06e02f546d58d92cb075a18`.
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

Sources in arizuko: `EXTENDING.md`, `proxyd/README.md`, `proxycfg/README.md`, `runed/runtime.go`, `compose/compose.go` and `tests/components/imports_test.go`.

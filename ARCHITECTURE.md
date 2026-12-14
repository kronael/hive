# hive architecture

hive runs one container per job. An owner is the arizuko folder named in the caller's token.
See [BUGS.md](BUGS.md) for the limits of the single-server design.

## The box runs on one server

```
arizuko turn ─► routd connector     Operator or CI      Browser
                │ MCP               │ REST, push        │ HTTPS
                ▼                   ▼                   ▼
┌────────────────────────────────────────────────────────────┐
│ Caddy (hivebox-proxy), ports 80 and 443                    │
│ D/mcp, D/v1/*, D/health ► hive socket                      │
│ D/v2/* ► hive verdict ► hivebox-registry:5000              │
│ <job>.D ► hive-<job>:8080 via docker DNS                   │
└───────────────┬────────────────────────────────────────────┘
                ▼
authd keys ─► hive under systemd ─► Jobs (network hive, runsc, /data, local3)
SSH client ─► sshd ─► hive enter <owner> ─► docker exec ─► Job
```

`D` is `HIVE_DOMAIN`. Caddy joins `hive` for jobs and `hivebox` for the registry.
The registry binds `127.0.0.1:5000` for host pulls. Its `DOCKER-USER` rule
blocks traffic forwarded from other interfaces to the registry on `hivebox`.
Caddy obtains a certificate for `D` at startup and checks job hostnames on
demand via `http://127.0.0.1:2020/internal/tls` inside the proxy.

On a host with `common` and `rsyslog`, the minsrv `hive` role installs from a
built `hive_src` checkout. It creates the user, directories, CA and networks,
enables the box units and reloads sshd on drop-in changes.

| Setting | Source and value |
|---|---|
| Domain, key URL, TLS issuer | `hive_domain` and `hive_jwks_url` set `HIVE_DOMAIN` and `HIVE_JWKS_URL` in `/etc/hive/hive.env`. The optional `hive_tls_issuer` sets `HIVE_TLS_ISSUER` for Caddy. Caddy defaults to `acme`. Tests use `internal`. |
| Socket and keys | `hive.service` sets `HIVE_SOCKET=/srv/run/hive/hive.sock`, `HIVE_SSH_CA=/srv/key/hive/ssh_ca` and `HIVE_SSH_HOST_KEY=/etc/ssh/ssh_host_ed25519_key.pub`. |
| Installed files | `/usr/local/bin/hive`, `/etc/hive/Caddyfile`, `/etc/ssh/sshd_config.d/hive.conf` and the `hive`, `hivebox-proxy` and `hivebox-registry` units under `/etc/systemd/system/`. |
| Local user | `hive` in group `docker`, with shell `/bin/sh`. |

## One action serves REST and MCP

```
main ──► api ──┬──► auth ──► authd key set
               └──► job  ──► dockerd ──► loopback registry
```

| Path | Owns |
|---|---|
| `main.go` | Socket daemon and `hive enter` entry point. Sets the job network, registry address and runtime. |
| `auth/auth.go`, `auth/authtest/` | Verifier, scope matching, folder rules and a test token issuer. |
| `job/job.go`, `job/docker.go` | `Job`, `Status`, validation, docker storage and container presets. |
| `api/api.go`, `api/mcp.go`, `api/registry.go` | Actions, the REST and MCP mounts, and the registry verdict. |
| `api/ssh.go`, `api/enter.go` | Certificate signing and access checks for `docker exec`. |
| `box/` | The three systemd units, Caddyfile and sshd drop-in. The presets share the binary's network and registry constants, so minsrv copies them from the hive checkout. |
| `go.mod`, `Makefile`, lint and hook config | Module `github.com/kronael/hive`, Go 1.27 with toolchain `go1.27.3`, build, lint, test and e2e gates. |
| `e2e/host/Dockerfile`, `e2e/host.yml`, `e2e/box.yml`, `e2e_test.go`, `e2e_ssh_test.go` | Disposable systemd host and installed-box checks `TestBox`, `TestSSH`, `TestLogs` and `TestBudget`. |
| `arizuko/` | Package manifest, installer, connector, operator guide and `ship` skill for webs, hubs and apps. The installer pins `crane` v0.22.1. The package and API live in the same repository. |
| minsrv `ansible/roles/{common,hive}/`, `ansible/tests/` | Registers gVisor and enables sshd drop-ins in `common`. Installs the box in `hive`. Tests render the role templates. |
| arizuko `cmd/arizuko/{token,send}.go`, `auth/jwks.go` | Proposed `--aud` minting option and rejection of audience-bound tokens by arizuko's Go verifiers. |

The verifier uses `go-jose/v4` v4.1.4 and `go-oidc/v3` v3.18.0. The API uses
`mark3labs/mcp-go` v0.45.0 and `golang.org/x/crypto/ssh`. The `docker/docker`
v27.5.1 client pins API 1.41 for Debian 13's docker 26.1.

## docker stores jobs and name claims

| Data | Source of truth | Readers |
|---|---|---|
| Job and state | docker container `hive-<name>` with matching `hive.job` and valid `hive.owner` labels | API, Caddy's `ask` check, `hive enter` |
| Name claim and job files | docker volume `hive-<name>` with a `hive.owner` label, mounted at `/data` | `job_run` and `job_kill` for the claim, the job for its files |
| Image repositories and blobs | Registry data at `/var/lib/registry`, backed by `/srv/data/hive/registry` | Push and pull clients, dockerd. docker keeps its pulled images separately. |
| TLS certificates | Caddy's `/data`, backed by `/srv/data/hive/caddy` | Caddy |
| Bearer signing keys | authd, via the public key set at `GET /v1/keys` | hive's verifier |
| SSH CA and host keys | Ed25519 CA at `HIVE_SSH_CA`, owned by `hive` with mode `0600`. The CA public key sits beside it at `/srv/key/hive/ssh_ca.pub`. The server host public key is at `HIVE_SSH_HOST_KEY`. | hive signs user certificates and returns the host public key. sshd reads the CA public key. |

hive reads docker on each request and keeps no job cache or sandbox pool.
The route or tool argument supplies the name, a DNS label up to 58 characters.
The token supplies the owner. The image reference has a repository within its
subtree and a tag or SHA-256 digest. Results omit submitted `env`.

`job_run` drains the pull before replacing the container and keeps its volume.
A mutex serializes run and kill. `job_kill` removes the container before
removing the volume and releasing the name.

Every job uses `runsc`, 512 MiB RAM with zero swap, 512 processes, all
capabilities dropped and `no-new-privileges`. Jobs serve HTTP on 8080 on the
docker network. `runsc` caps root writes with `--overlay2=root:memory,size=64m`.
hive requires that runtime preset and memory, swap and PID limit support at
startup. `restart: true` selects `unless-stopped`. A transient job uses `no`.
Its caller sets the deadline, polls for exit and removes the job when done.

`TestBudget` caps hive at 20 MB `VmRSS` and 50 ms CPU over 60 idle seconds. The
box cap is 130 MB summed `VmRSS` for hive, Caddy and registry, excluding shims.
With the image local, the p50 from `job_run` to running is at most 1.0 s.
A gVisor sandbox adds about 20 MB per job.

## Caddy sends control requests to the socket

```
Client ─► Caddy ─┬─► D/v1/* or D/mcp ─► shared gate ─► action ─► docker
                 ├─► D/v2/* ─► /internal/registry ─► registry on allow
                 ├─► D/health ─► hive
                 └─► <job>.D ──┬─► TLS ask on first issuance ─► hive
                               └─► HTTP upstream ─► hive-<job>:8080
```

| Action | REST | MCP arguments | Success |
|---|---|---|---|
| Run or replace | `PUT /v1/jobs/{name}` with `image`, `cmd`, `env`, `restart` as `Job` JSON | `job_run` takes `name`, `image`, optional `cmd`, `env`, `restart` | 200 `Status` |
| List the caller's subtree | `GET /v1/jobs` | `job_list` | 200 array of `Status` sorted by name, or `[]` |
| Delete job and data | `DELETE /v1/jobs/{name}` | `job_kill` takes `name` | 204 |
| Read logs | `GET /v1/jobs/{name}/logs?tail=N` | `job_logs` takes `name` and optional `tail` | 200 plaintext stdout and stderr. `tail` is 1–1000, default 100. |
| Issue an SSH certificate | `POST /v1/ssh_certs` with `public_key` | `ssh_cert` takes `public_key` | 200 with `certificate` and `known_host` |
| Push or pull images | `/v2/*` with the token as Basic password | — | Distribution API response |

`Status` carries the container ID, name, owner, submitted image without the
registry prefix, resolved image ID, restart flag, docker state, exit code and
start time. An action uses the inspected container ID so a replacement cannot
receive an action authorized against the removed container.

`POST /mcp` uses stateless streamable HTTP. Tools return the REST body as text
or `ok` for 204. Gate failures keep their HTTP status. Action failures return
an MCP error such as `404 no such job`. The connector adds `hive_` to tool
names. Mutations log `sub`, `owner`, `action`, any job and `image_id` on runs.

REST errors use `{"error":"<text>"}`. Invalid input or an unknown JSON field
gets 400, invalid tokens get 401, and a missing owner, missing scope or image
outside the caller's path gets 403. Foreign and missing jobs share a 404.
A held name gets 409. Other failures return 500 `internal error` and log the cause.

`GET /health` returns `200 ok` without a token. Only Caddy reaches the internal
routes. `GET /internal/tls?domain=` requires a valid `<job>.D` and an existing
job. All other cases get 404. The registry gate checks canonical repository
paths, including a blob mount's `from`, and refuses catalog access and form POSTs.

## An authd token names one hive and one folder

```
authd signing key ─► tokens with aud=D ──┬─► HIVE_TOKEN ─► routd (MCP)
                                         └─► HIVE_PUSH_TOKEN ─► guest (registry)
authd GET /v1/keys ─► hive verifier ◄── Bearer (REST or MCP), Basic (registry)
                              └─► caller ─┬─► jobs:write ─► job and SSH actions
                                          └─► images:write ─► owner paths
```

hive checks ES256, `iss=authd`, `aud=D`, `exp`, `nbf`, `iat` and `typ` with
30 seconds of skew. The accepted types are `user`, `service` and `downscoped`.
The key URL uses HTTPS or HTTP on `localhost` or `127.0.0.1`. The operator
exposes `/v1/keys` through a public proxyd route to `http://authd:8080`.

The caller has a subject, scope, expiry and owner. Its `arz/folder` claim must
be a distribution repository path with `/`-separated components matching
`[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*`. Scope checks accept
`resource:verb` and `resource:*`. The owner can list, log, kill and enter jobs
in its subtree, using `/` boundaries. Running a job requires both an image in
that subtree and a name claim that belongs to the exact owner.

Each enabled folder gets its own tokens and MCP tool grants. The package guide
owns hookup and shell deny rules. proxyd accepts an authd bearer as login and
uses its `sub`. Issue hive tokens only after the instance runs the approved
receiver policy. arizuko `BUGS.md` L481 tracks the proposed rule.

Sources in arizuko: `authd/http.go:123`, `auth/jwks.go:94-172`, `auth/es256.go:39-57`, `auth/scope.go:26-29`, `groupfolder/folder.go:25-42`, `routd/connectors.go:139-141`, `proxyd/main.go:864`, `cmd/arizuko/token.go:128`, `store/secrets/secrets.go:493-519` and `routd/sibling_db.go:60-85`. [Distribution path grammar](https://github.com/distribution/reference/blob/v0.6.0/regexp.go).

## sshd admits a certificate and forces one command

```
Agent public key ─► ssh_cert ─► signed user certificate and server host key
Agent ─► optional egress tunnel ─► sshd as hive ─► hive enter <owner>
                             SSH_ORIGINAL_COMMAND ─► <job> [command]
hive enter ─► validate owner ─► inspect job ─► check subtree ─► docker exec
```

The certificate names principal `hive` and uses the caller's `sub` as key ID.
It lasts 10 minutes or until the bearer expires, whichever comes first. It sets
the critical forced command `/usr/local/bin/hive enter <owner>` and the sole
extension `permit-pty`. The agent pins the host key returned over TLS.

For user `hive`, sshd trusts the hive CA, disables key files and forwarding,
and requires `publickey`. The owner grammar keeps the shell argument literal.
`hive enter` rechecks it, verifies the job and calls `/usr/bin/docker exec` by
ID with `-i`, adding `-t` for a TTY. The container runs `sh` or `sh -c <command>`.
A foreign or missing job gives `no such job` and exit 1. `hive enter` runs
without the unit's environment.

Sources in arizuko: `ant/Dockerfile:33-54,81`, `groupfolder/folder.go:71-86` and `egress/proxy.go:204-222`.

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
| Isolate tenant code | gVisor `runsc` | Shares the runtime registration used by arizuko turns. | minsrv `common` installs and registers it from the gVisor apt channel when `gvisor_channel` is set. hive requires the 64 MB overlay. |
| Route job HTTP | Caddy | Maps the first host label to the docker DNS name without a route table or reload. | Ports 80 and 443 must be available. The nginx role uses those ports too. |
| Issue TLS certificates | Caddy on-demand TLS and `ask` | A new job name gets one certificate on demand without per-job DNS plugins or certbot. | Set DNS for `D` and `*.D`. Use a registered domain dedicated to the box given the Let's Encrypt limit of 50 new certificates per domain every 7 days. |
| Store images | CNCF Distribution, `registry:3` | docker, crane and skopeo use the same protocol. The repository path is the tenant boundary. | The registry and docker both store images on the host disk. Tenant images are the exception to minsrv's no-registry rule for its own services. |
| Enter containers | OpenSSH user certificates | A short certificate and forced command replace a stored SSH key list. | Group `docker` is root-equivalent. The forced command confines the session. |
| Supervise box processes | systemd | Supervises dockerd, hive, Caddy and registry. | The Caddy and registry units run with `docker run --rm` and bind-mount state under `/srv/data/hive/`. |
| File logs | docker `syslog`, facility `local3`, tag `hive-<name>` | rsyslog files the stream under `/srv/log/<host>/<program>/`. `docker logs` reads it back. | `ERROR` lines also go to the host's `errors/` file. The role keeps the files indefinitely by default. |

Sources in minsrv: `README.md:8,18`, `roles/docker-service/templates/service.j2`, `roles/rsyslog/templates/services.conf.j2` and `roles/rsyslog/defaults/main.yml:3`. [Let's Encrypt rate limits](https://letsencrypt.org/docs/rate-limits/#new-certificates-per-registered-domain).

## One runner shares dockerd with arizuko

| Platform | RAM figures | gVisor | Proxy and TLS | Exec and SSH | Several servers | hive Go estimate | Alongside arizuko |
|---|---|---|---|---|---|---|---|
| docker and hive via minsrv | About 100 MB idle `VmRSS` in the planning VM. hive stand-in 12, Caddy 47, registry 40. | Docker `runsc` registration | Caddy on demand | OpenSSH certificates and `docker exec` | One hive per server, configured placement | About 900 lines | Shares dockerd and `runsc` with runed |
| k3s preset and hive | 386 MiB without Traefik, metrics-server or ServiceLB. 648 MiB stock. Single-node k3s 1.35 cgroup with a two-pod app. Server minimum 2 cores and 2 GB. | `gvisor` RuntimeClass, containerd template and shim. k3s does not auto-detect `runsc`. | Bundled Traefik | `kubectl exec`. SSH needs the same certificate code. | `k3s agent` join, scheduler, overlay network | About 800 lines. Auth, REST, MCP and SSH stay. Docker calls become manifests and exec. | Adds containerd and an image store beside docker and runsc. At least ten components, with CNI and kube-proxy rules beside the host iptables rules. |
| Nomad and hive | Community reports after restart put the server at about 100 MB and imply about 130 MiB for the client from rounded host memory percentage. An official single-node figure is unavailable in those sources. | Docker driver with `runsc` in `allow_runtimes` | Separate proxy | `alloc exec` for docker | Node join | About 800 lines | Business Source License 1.1 from 1.7.0 |

The box runs dockerd, Caddy, registry and hive beside sshd, plus `runsc`. When
hive stops, jobs with issued certificates keep serving, while the API, new
certificates and pushes stop. A second runner that needs automatic placement
or failover justifies k3s when each server can spare 2 GB. A k3s host running
arizuko's gVisor turns needs both containerd and dockerd. RuntimeClass mapping
with `k3s --docker` remains unverified.

Sources: [k3s requirements](https://docs.k3s.io/installation/requirements), [containerd templates](https://docs.k3s.io/advanced), [k3s RAM measurements](https://www.rakibulinux.com/blogs/k3s-vs-kubernetes-production), [gVisor on containerd](https://gvisor.dev/docs/user_guide/containerd/quick_start/), [Nomad licence](https://github.com/hashicorp/nomad/blob/v1.7.0/LICENSE), [docker driver](https://developer.hashicorp.com/nomad/docs/deploy/task-driver/docker), [server memory report](https://discuss.hashicorp.com/t/tips-for-running-nomad-in-resource-constrained-environments/28973) and [client memory report](https://github.com/hashicorp/nomad/issues/17789). See also arizuko `runed/gvisorhost.go:93-97` for its runtime registration and minsrv `README.md:3,17-21` for its systemd and docker policy.

## Jobs use image defaults and a data volume

| Feature | First slice | Mechanism or trigger |
|---|---|---|
| Health checks | Image-defined | docker runs the image's `HEALTHCHECK`. `job_list` shows container state. |
| Custom domains | Deferred | The first domain needs a host-to-job field. |
| Login-gated jobs | Deferred | The TLS front can use Caddy `forward_auth` to proxyd's `/auth/forward`. |
| Image builds from Dockerfiles or git | Outside the guest | The package ships `crane`. `crane append` pushes a layer over a base image without a daemon. |
| Backups | None | Job volumes sit outside `/srv/data`. |
| Network isolation | Shared network and open egress | Per-owner networks would require the proxy to join each network. |

The first slice omits replicas, rolling deploys, per-job sizing, per-owner quotas, metrics, a dashboard and OpenAPI.

| Part | Tool | Tenant isolation | First slice |
|---|---|---|---|
| Shared database | ExtendDB over PostgreSQL | One account per tenant, with server policies on table prefixes | Deferred until a job needs it |
| Agent homes | arizuko's `<data_dir>/groups/<folder>/`, served over WebDAV by `davd` | A folder's directory mounts in its guests only | One per-job volume at `/data` |
| S3-like storage | Versity S3 Gateway, stateless, Apache-2.0, POSIX backend | One access key per tenant bound to its bucket directory, pending verification | Deferred until a consumer exists |
| Scheduling | Docker restart policy and hive admission | Owner containment on every action | Local placement with no scheduler loop |

Sources in arizuko: `INSTALL.md:337-345` and `ARCHITECTURE.md:126-134` for ExtendDB.

## hive hosts processes that outlive a turn

```
Browsers and webhooks ─► Caddy ──┬─► <job>.D ─► app or agent machine (9/54)
                                 └─► instance host ─► proxyd's published port
arizuko compose unit ─► routd ─► runed ─► turn guest
                        │                    └─► egress proxy ─► sshd ─► job
                        └─► hive connector ─► Caddy ─► hive API
```

1. The first slice runs transient and long-running apps. It uses one connector,
   two folder secrets, tool grants, the proposed audience rule and the package.
   arizuko installs the package from a path or `github.com/<owner>/<repo>/<dir>@<ref>`.
2. The TLS front takes over morha's nginx vhosts. One host-to-upstream list
   sends each whole instance host to proxyd's published port.
3. The agent machine of arizuko 9/54 uses a long-running job, volume and SSH
   login. Hive owns provisioning and images. A persistent root and approval
   of the 9/54 lifecycle are prerequisites for files, installed software and
   long-lived processes to live outside the turn guest.
4. With several servers, each runs hive, the registry is shared, and the
   operator configures a folder's server. Automatic placement triggers the k3s choice.

| arizuko part | Reason it runs there | Condition for moving |
|---|---|---|
| proxyd web tree, `/pub`, `/priv`, `W.<HOSTING_DOMAIN>` | A static page costs zero processes. A job costs about 20 MB and one certificate. | The agent's files live in its hive machine. A web that needs a process can run as a job today. |
| proxyd route rows | proxyd reads the live routes as they change. | Caddy forwards the whole host to proxyd. |
| runed and its substrates | `Runtime.Run(ctx, Turn)` is synchronous, takes stdin and ends when routd drops the request. `job_run` returns at start and the job outlives the caller. | A second runner and a signed spec for the turn sandbox. |
| arizuko daemons | runed needs `/dev/kvm`, `/dev/vhost-vsock`, `/dev/net/tun`, `NET_ADMIN`, `SYS_ADMIN` and the docker socket. | The daemons run in the `arizuko_<instance>` compose unit beside the box. |

Moving turns requires changing arizuko 8/41 to ship `Runtime`, `Turn`, both
substrates, `turnwire` and the parts of `container`, `safefs` and `mountsec`
they use. The substrates import arizuko internals. Turns mount same-host
directories named by a trusted caller. On one server, scheduling adds a hop.

Sources at arizuko `6f5097425d20251411edad18abe0ea977dad37e5`. `EXTENDING.md:223-242`, `proxyd/README.md` § Entry points, `proxycfg/README.md`, `runed/runtime.go:14-35`, `compose/compose.go:1186-1213`, `tests/components/imports_test.go:23-28`, 9/54 and 8/41. morha's vhosts are in `host_vars/hel1.quantblue.tech/vars:354-372`.

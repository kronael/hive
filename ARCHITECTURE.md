# hive architecture

See [setup](README.md) and [operating limits](BUGS.md).

## The box runs on one server

```
routd (MCP), operator (REST, push), browser (HTTPS) ─► Caddy
  Control requests ─► hive socket
  Image requests   ─► hive verdict ─► Caddy forwards to registry
  Job hostname     ─► Docker DNS ─► job
authd keys ─► hive under systemd ─► dockerd ─► jobs under runsc
SSH client ─► sshd ─► hive enter <owner> ─► docker exec ─► job
```

Caddy joins the job and registry networks.
The [registry unit](box/hivebox-registry.service) exposes host pulls on loopback.
The [firewall unit](box/hive-firewall.service) loads [`box/hive.nft`](box/hive.nft),
table `inet hive`, before `docker.service` starts, so the rules exist before
dockerd restarts any job. The box units require it, so hive, Caddy and the registry
stay down if the firewall unit fails to start.

- The host output rules reject non-root connections to the registry. The
  loopback rule matches the original destination even after DNAT. The bridge
  rule matches port 5000 on output interface `hivebox`.
- Forwarded traffic into `hivebox` on port 5000 from any other interface is dropped.
- The forward chain drops new connections from `hive` to other interfaces
  when the IPv4 destination is in 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8,
  169.254.0.0/16, 172.16.0.0/12 or 192.168.0.0/16. Replies still pass.
- The output chain rejects new direct connections from non-root host users to
  jobs on the `hive` bridge. Caddy joins the bridge.
- The input chain permits established and related traffic from `hive` to the
  host. New connections from the bridge can reach TCP 80 and 443. With the
  default Docker proxy these ports serve the box's public URLs.

Both networks have a bridge named after them, which `box/install.sh` asserts. The installer
installs `nftables` for the `nft` command if it is missing. `hive-firewall.service` loads the rules.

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
| `box/` | `install.sh`, the four systemd units, the nftables ruleset, Caddyfile, sshd drop-in and the jobs' `resolv.conf`. The presets share the binary's network and registry constants, so the installer and minsrv's `hive` role take them from the hive checkout. |
| `go.mod`, `Makefile`, `.golangci.yml`, `.pre-commit-config.yaml` | Module `github.com/kronael/hive`, Go 1.27 with toolchain `go1.27.5`, and the build, lint, test and e2e gates. |
| `e2e/`, `e2e*_test.go` | Disposable systemd host, box install through minsrv's `hive` role, and checks. `make test-e2e` also runs `job.TestDocker` there. |
| `arizuko/` | Package manifest, installer, connector, operator guide and `ship` skill for webs, hubs, apps and message boards. The installer pins `crane` v0.22.1. The package and API live in the same repository. |

The `docker/docker` v27.5.1 client negotiates the API version in `job.NewDocker`.
The go-jose verifier fetches the key set on a miss, at most once per 10 seconds after a successful fetch.

## docker stores jobs and name claims

| Data | Source of truth | Readers |
|---|---|---|
| Job and state | docker container `hive-<name>` with matching `hive.job` and valid `hive.owner` labels | API, Caddy's `ask` check, `hive enter` |
| Name claim and job files | docker volume `hive-<name>` with a `hive.owner` label, mounted at `/data` | `job_run` and `job_kill` for the claim, the job for its files |
| Image repositories and blobs | `/srv/data/hive/registry` | Push and pull clients, dockerd. Docker keeps pulled images separately. |
| Registry HTTP secret | `/etc/hive/registry.env` | Registry |
| TLS certificates | `/srv/data/hive/caddy` | Caddy |
| Bearer signing keys | authd, via the public key set at `GET /v1/keys` | hive's verifier |
| SSH CA and host keys | Ed25519 CA key pair under `/srv/key/hive/`. The [hive unit](box/hive.service) names the server host public key. | hive signs user certificates and returns the host public key. sshd reads the CA public key. |

[Backup and restore](README.md#backup-and-restore).

hive reads job state from docker on each request. Job names are DNS labels
of up to 58 characters. Images use a tag or SHA-256 digest. The repository
path can be up to 200 characters and needs one component directly below the
exact owner. For owner `acme/web`, use `acme/web/app:1`. Results omit `env`.

`job_run` drains the pull before replacing the container and keeps its volume.
A lock per job name serializes run and kill of one name. Different names never
wait on each other. A replace stops the old container, creates the new one as `next-hive-<name>`
with `VolumesFrom` the old one, so image-declared volumes keep their data,
starts it, removes the old one and renames the new one to `hive-<name>`. On a
failure hive removes the new container and restarts the old one if it was
running, with a fresh 30-second bound. `job_kill` removes the container
before removing the volume and releasing the name. A first deploy that fails
before a container exists removes the volume it created.

Run and Kill settle a replace that stopped early, under the name lock, and
startup settles each valid `next-hive-<name>`. Afterwards the job name holds
the container that was running, the replacement if both ran. An exited
replacement that started takes the name only when the old container is not
running. A replacement that never started is removed. A read does not settle. Run returns 409 if the
temporary name is foreign or a foreign container blocks the rename. On SIGTERM, hive cancels requests and
waits up to 40 seconds. An in-progress pull can cancel. After hive detaches
the replacement from the request context, the replacement has 30 seconds to
finish. A hard crash between stopping the old container and starting the new
one leaves the old one stopped
([JOB-REPLACE-CRASH](BUGS.md#resources-and-storage)).

Each job runs under `runsc` with 1 CPU, 512 MiB RAM, zero swap, a 512-process
limit, all capabilities dropped and `no-new-privileges`. `containerSpec`
disables Docker image health checks. hive checks the runtime's overlay flag
and Docker's limit support at startup. `restart: true` selects
`unless-stopped` and false selects `no`.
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
| Read logs | `GET /v1/jobs/{name}/logs?tail=N` | `job_logs` takes `name` and optional `tail` | 200 plaintext stdout and stderr. `tail` is 1–1000, default 100. hive keeps the newest 1 MiB of the returned text. |
| Issue an SSH certificate | `POST /v1/ssh_certs` with `public_key` | `ssh_cert` takes `public_key` | 200 with `certificate` and `known_host` |
| Push or pull images | `/v2/*` with the token as Basic password | — | Distribution API response |

`Status` includes the inspected container ID. Logs, delete and SSH use that
ID so authorization applies to the same container during replacement.

`POST /mcp` uses stateless streamable HTTP. Tools return REST bodies as text
or `ok` for 204. The bearer gate runs first. With valid credentials, other methods
get 405 `POST only`. Action failures return MCP errors with the status and text below.
Successful mutations use the action as the log message and include `sub` and `owner`.
Job mutations log `job`, runs log `image_id`, and `ssh_cert` logs the certificate
`serial` and the public key's SHA-256 `fingerprint`.

REST action errors use `{"error":"<text>"}`. Invalid input or an unknown JSON field
gets 400, invalid tokens get 401, and a missing owner, missing scope or image
outside the caller's path gets 403. Foreign and missing jobs share a 404.
A held name gets 409. Docker pull failures return 400, and create or start
failures return 500. Both include Docker's error text. Other action failures
return 500 `internal error` and log the cause as `action failed`.

`GET /health` is public. TLS approval requires a valid hostname and an
existing job. The registry gate checks canonical repository paths and every
blob mount `from`. It refuses the catalog and form bodies on POST, PUT and
PATCH (`registryAllows`). Caddy keeps the registry verdict on the socket and
exposes the TLS check only on its own loopback listener.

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

Arizuko's Go bearer receivers reject tokens with an audience.
[Receiver check](https://github.com/kronael/arizuko/blob/0c289eb1ee8510f72d56bfa0be72f3baf690a72b/auth/jwks.go#L143).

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
rechecks owner and job, refuses `too many sessions` if it counts 16 or more
running execs, writes one `job_enter` line to syslog facility `local3`
with the owner, job, command, parent pid and `SSH_CONNECTION`, then replaces itself with
`docker exec` by ID for `sh` or `sh -c <command>`. `SSH_CONNECTION` holds the client
port that sshd's accepted-key log names. An admission refusal adds an `err`
field. Before executing Docker, `hive enter` sets `SIGKILL` as its
parent-death signal and exits if its parent is PID 1 or changed during setup.
A foreign or missing job gives `no such job` and exit 1.

The optional SSH tunnel uses arizuko's folder egress policy in `egress/proxy.go`.

## A Nomad job becomes one container

| Nomad | hive | Scope left out |
|---|---|---|
| Job, task group, task | One container per job. | Task groups |
| Service and batch | The `restart` flag. An arizuko scheduled turn can call `job_run`. | `system`, `sysbatch`, periodic and parameterized jobs |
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

Jobs share the Docker network `hive` and reach each other's ports by IP. They use
the public resolvers in `box/resolv.conf` because runsc cannot reach Docker's
resolver at `127.0.0.11`. Caddy resolves job names via Docker DNS and gets the same public resolvers for
external names (`--dns` in its unit), because the filter drops queries to a private host resolver.

## Each service in the box has one job

| Job | Tool | Reason | Constraint |
|---|---|---|---|
| Run containers | dockerd | Owns restarts and container state. `docker ps -a` includes exited jobs. | systemd supervises the box units. |
| Isolate tenant code | gVisor `runsc` | hive and arizuko turns can share one runtime registration. | minsrv `common` registers it when `gvisor_channel` is set. The overlay needs an explicit `runsc_args` value. |
| Route job HTTP | Caddy | Maps the first host label to the Docker DNS name without a route table or reload. | Caddy and the nginx role need the same public listeners. |
| Issue TLS certificates | Caddy on-demand TLS and `ask` | A certificate on the first TLS handshake that needs one. | Job domains share the registered domain's issuance budget. |
| Store images | CNCF Distribution | Docker and crane use the same protocol. The repository path is the tenant boundary. | The registry and Docker both store images on the host disk. |
| Enter containers | OpenSSH user certificates | A short certificate and forced command avoid a stored SSH key list. | Group `docker` is root-equivalent. The forced command confines the session. |
| Supervise box processes | systemd | Supervises dockerd, hive, Caddy and registry. | Bind mounts keep Caddy and registry data across container replacement. |
| File logs | docker `syslog`, facility `local3`, tag `hive-<name>` | rsyslog files the stream under `/srv/log/<host>/<program>/`. `docker logs` reads it back. | Lines containing `ERROR`, `rror`, `xception`, `WARN`, `arning`, `raceback` or `raise` also go to the host's `errors/` file. The role keeps the files indefinitely by default. |

minsrv fetches the gVisor signing key from `https://gvisor.dev/archive.key`
and runsc from `https://storage.googleapis.com/gvisor/releases`. The [setup](README.md#set-up-the-box)
uses the same runsc flags as arizuko's `runed/gvisorhost.go`. See minsrv's `ansible/roles/common/tasks/gvisor.yml`
and hive's `box/install.sh`.
[Let's Encrypt rate limits](https://letsencrypt.org/docs/rate-limits/#new-certificates-per-registered-domain).

## Upgrade restarts

`box/install.sh` restarts the unit that owns a changed unit file, hive binary,
Caddyfile or firewall ruleset. An environment change restarts hive and Caddy.
It restarts Caddy if it recreates the socket directory. A changed SSH
drop-in reloads sshd. Docker starts a job with the resolver file in place at
container creation. Changes to Docker's daemon configuration restart Docker
and can interrupt jobs.

## Platform choice

Docker owns job state and restart policy on one server. Nomad or k3s would
add placement across servers. The Docker setup shares the runtime with
arizuko's gVisor turns. A move to k3s would need a containerd runtime
configuration and a way to serve job URLs and enter jobs.

- Count production Go lines with
  `git ls-files '*.go' ':!*_test.go' ':!auth/authtest/*' | xargs wc -l`.
- `TestBudget` caps hive at 20 MiB `VmRSS` and 50 ms CPU over 60 idle seconds.
  It caps summed main-process `VmRSS` at 130 MiB and startup with image layers
  on disk at 1.0 s p50. Each sample starts a job under a fresh name.

## End state with arizuko

[Connect a folder](arizuko/README.md) to submit jobs from an arizuko turn.
Keep static pages on arizuko's web tree. A page that needs a server process
can run as a hive job. Caddy can front proxyd as a separate site if the
instance needs a shared TLS entry point.

`runed.Runtime.Run` takes turn input and waits for the result. It also mounts
same-host directories from the trusted caller. Hive starts an image and
returns job status while the container can keep running. Moving turns to
a separate runner would require a turn protocol and access to the mounted
data. A long-running agent machine also needs persistent storage for its
installed software and a lifecycle beyond a single turn.

Each box owns its job names, registry and volumes. An operator can select a
box through connector configuration. Shared storage and automatic placement
would require a separate design.

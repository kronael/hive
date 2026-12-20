# hive limits

The box and its access rules are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Network and name ownership

- **HIVE-SHARED-NETWORK** (HIGH, design) — Jobs share network `hive`, reach
  each other's ports by IP and have internet egress (`containerSpec`).
  The firewall filters new connections to specific IPv4 ranges outside the
  bridge. Jobs still leave through the host's public address, which an IP
  allowlist that trusts the host accepts.
  See [job DNS](ARCHITECTURE.md#a-nomad-job-becomes-one-container).
  Owner decision. no test — design.
  **Options:** (a) shared network with open egress, (b) per-owner networks
  joined by Caddy and an egress policy.
  **Default if nothing is decided:** (a).
- **HIVE-NAME-REUSE** (HIGH, design) — The first owner to claim a name holds
  it until `job_kill` removes its volume (`Docker.Run`, `Docker.Kill`).
  If kill stops after removing the container, the owner must run and kill
  the job again to release the claim. The next owner gets a fresh volume at
  the same browser origin. Cookies and other browser storage can carry over
  (`box/Caddyfile`). Owner decision. no test — design.
  **Options:** (a) release names on kill, (b) reserve names across deletion.
  **Default if nothing is decided:** (a).
- **HIVE-LOOPBACK-ROOT** (MED, design) — Only uid 0 can connect from the host to the
  registry on `127.0.0.1:5000` or on its bridge address (`box/hive.nft`). Root on the host,
  including root in a `--network host` container, reads and pushes any tenant's
  images without credentials. Owner decision. Measured:
  `e2e_test.go::TestBox/Registry/root_only` covers non-root on both addresses.
  **Options:** (a) trust host root, (b) put registry credentials on the
  loopback listener. **Default if nothing is decided:** (a).
- **HIVE-COOKIE-SCOPE** (HIGH, design) — Jobs share the parent domain. A job can set a
  parent-domain cookie that a browser sends when it visits another job (`box/Caddyfile`). Owner decision. no test — design.
  **Options:** (a) tenants treat the domain as one origin family, (b) serve
  jobs from a public-suffix domain or a per-owner domain.
  **Default if nothing is decided:** (a).
- **TLS-CERT-BUDGET** (HIGH, ops) — Let's Encrypt limits new certificates per
  registered domain. The first TLS access to a new job hostname can trigger
  issuance. No per-owner cap exists, so one owner can exhaust the shared budget
  (`box/Caddyfile`). Owner decision. no test — ops.
  **Options:** (a) trust owners, (b) cap job names per owner, (c) a wildcard
  certificate. **Default if nothing is decided:** (a).

## Identity and credentials

- **AUTH-ONE-ISSUER** (MED, config) — Each hive trusts one authd key set and
  uses folder paths as owner IDs without an instance prefix (`auth.Verifier`).
  Owner decision. no test — config.
  **Options:** (a) one hive per instance, (b) multiple key sets with
  instance-qualified owners. **Default if nothing is decided:** (a).
- **AUTH-REGISTRY-PATH** (MED, design) — Folders outside Distribution's
  repository-path grammar get 403 (`auth.ValidOwner`,
  `registryVerdict`). Owner decision. no test — design.
  **Options:** (a) require registry-compatible folders, (b) map folder names
  to repository paths. **Default if nothing is decided:** (a).
- **AUTH-TOKEN-REVOCATION** (HIGH, ops) — hive verifies tokens with `auth.keySet`.
  It keeps a key until a successful refresh replaces the set or hive restarts.
  Owner decision. no test — ops.
  **Options:** (a) wait for expiry, (b) [revoke tokens signed by one key](README.md#revoke-tokens-signed-by-one-key).
  **Default if nothing is decided:** (a).
- **AUTH-INHERITED-TOKENS** (HIGH, config) — A folder with tool grants and
  without its own `HIVE_TOKEN` acts as the ancestor whose token it resolves.
  `shell:env:*` can export both `HIVE_TOKEN` and `HIVE_PUSH_TOKEN`, including
  inherited values, unless a deny applies (`arizuko/connector.toml`, arizuko
  `store/secrets/secrets.go` and `routd/sibling_db.go`).
  Owner decision. no test — config.
  **Options:** (a) keep lookup and grants as configured, (b) add a folder-only
  lookup and require named shell grants. **Default if nothing is decided:**
  (a), with per-folder tokens and shell denies from [the package guide](arizuko/README.md#credentials-and-grants).
- **AUTH-FOLDER-REASSIGN** (HIGH, design) — Hive binds jobs, volumes and
  registry repositories to the folder path in the token. `group rm` stops the
  folder's runs and deletes its arizuko records, but its hive jobs, volumes
  and repositories stay. A new group registered at the same path gets the same
  claim, so its tokens read the old jobs' logs, enter a running job, reach its
  `/data` and overwrite its image tags, long after every old token expired
  (`auth.ValidOwner`, arizuko `cmd/arizuko/group_rm.go`, `routd/mcp.go`,
  `cmd/arizuko/token.go`). Owner decision. no test — design.
  **Options:** (a) operators clear a folder before removing it, (b) tokens
  carry a per-registration folder id and hive claims bind to it.
  **Recommended:** (b). **Default if nothing is decided:** (a): `job_kill`
  every job of the folder before `group rm`; registry repositories stay, so
  a new owner of the path can read and overwrite them.
- **AUTH-SECRET-ARGV** (MED, config) — `arizuko secret set` takes the value
  only as `--value`, so the 30-day bearer in [the package guide](arizuko/README.md#credentials-and-grants)
  is in the arizuko host's process arguments while the command runs
  (arizuko `cmd/arizuko/secret.go::parseSecretSet`). The gap is in arizuko.
  no test — config.
  **Options:** (a) the guide states the exposure, (b) arizuko reads the value
  from stdin with `--value -`. **Default if nothing is decided:** (a).

## Resources and storage

- **JOB-OWNER-QUOTA** (HIGH, design) — The box caps memory and processes per
  container (`containerSpec`). Each owner can consume host capacity
  across multiple jobs, images and volumes. Owner decision. no test — design.
  **Options:** (a) per-container limits, (b) add per-owner quotas.
  **Default if nothing is decided:** (a).
- **JOB-RETAINED-RESOURCES** (MED, ops) — Exited containers, pulled images,
  registry blobs and host log files accumulate without cleanup
  (`Docker.Run`, `Docker.Kill`, `box/hivebox-registry.service`,
  minsrv `ansible/roles/rsyslog/defaults/main.yml`). Owner decision. no test — ops.
  **Options:** (a) caller removes transient jobs and operator manages image,
  blob and log retention, (b) define automatic retention.
  **Default if nothing is decided:** (a).
- **JOB-READ-WAITS** (LOW, design) — `Docker.Get` takes the name
  lock, so a read of a job (a TLS `ask`, `job_logs`, `hive enter`) waits for an
  in-flight `job_run` of the same name, up to its 30-second finish bound
  (`job/docker.go`). no test — design.
- **JOB-REPLACE-CRASH** (MED, ops) — A hard crash of hive or the host between
  stopping the old container and starting the new one leaves the old container
  stopped. The next `job_run` of the name, or `job_kill`, removes the unstarted
  `next-hive-<name>`; the owner reruns the job to bring it back
  (`Docker.Run`, `Docker.settle`). Owner decision. no test — ops.
  **Options:** (a) the owner reruns, (b) hive restarts the old container at
  startup. **Default if nothing is decided:** (a).
- **JOB-TRANSIENT-RESTART** (MED, design) — A dockerd restart ends transient
  jobs on the default host. Their policy is `no` (`containerSpec`).
  A dockerd crash (`kill -9`, OOM) does worse: dockerd kills the containers it
  finds alive and records a manual stop, so `unless-stopped` never restarts them
  and every `restart: true` job stays `exited (143)` while `/health` answers 200;
  a later `systemctl restart docker` and a reboot do not bring them back.
  A clean `systemctl restart docker`, a reboot and a power loss restart them.
  Measured on the e2e host: `live-restore` keeps jobs running through the crash
  and the restart; policy `always` restarts them, and also restarts a job
  stopped by hand with `docker stop` at the next dockerd restart.
  Owner decision. no test — design.
  **Options:** (a) caller resubmits if needed, (b) qualify Docker live restore,
  (c) policy `always` (`containerSpec`, `README.md` backup recipe).
  **Default if nothing is decided:** (a).
- **JOB-DATA-BACKUP** (MED, ops) — With Docker's default data root, a backup
  of `/srv/data` omits the jobs' `/data` volumes (`containerSpec`, `Docker.Run`).
  See [Backup and restore](README.md#backup-and-restore). Owner decision. no test — ops.
  **Options:** (a) operator backs up job volumes separately, (b) automate
  volume backups with host backups. **Default if nothing is decided:** (a).
- **JOB-EPHEMERAL-ROOT** (MED, design) — gVisor keeps up to 64 MB of root
  writes in memory (`runtimeArg`, `checkHost`). Restarting the container
  loses these writes, including crash restarts and restarts after dockerd or
  the host restarts. Owner decision. no test — design.
  **Options:** (a) keep durable files in `/data`, (b) add persistent roots
  for agent machines. **Default if nothing is decided:** (a).
  [gVisor root overlay](https://gvisor.dev/docs/user_guide/filesystem/#global-configuration).
- **JOB-ANONYMOUS-VOLUMES** (LOW, ops) — hive asks docker to remove anonymous
  volumes when it removes a container (`Docker.remove`). Docker
  can leave an in-use volume even on success. Owner decision. no test — ops.
  **Options:** (a) rely on best-effort removal, (b) reconcile orphaned volumes.
  **Default if nothing is decided:** (a).
  [Moby removal](https://github.com/moby/moby/blob/v26.1.5/daemon/delete.go#L163-L174).
- **JOB-LOG-FLOOD** (MED, ops) — Job output goes to the host journal through
  the `syslog` log driver (`logDriver`). Hive sets no per-job write limit.
  journald counts the lines of every job and of dockerd in one rate bucket for
  `docker.service` (default 10,000 messages per 30 s), so one job's burst drops
  the journal lines of all other jobs for the rest of the interval; `job_logs`
  reads docker's cache and keeps them. Owner decision. no test — ops.
  **Options:** (a) rely on journald's rate limit and size cap, (b) a log driver
  with a per-job cap. **Default if nothing is decided:** (a).
- **JOB-DISK-FILL** (HIGH, ops) — A job's `/data` volume and image layers are
  uncapped. Volume writes and pulled image layers share Docker's data
  filesystem. The registry also has no per-owner storage quota
  (`containerSpec`, `box/hivebox-registry.service`). Owner decision. no test — ops.
  **Options:** (a) operator watches the disk, (b) per-owner storage quotas.
  **Default if nothing is decided:** (a).
- **JOB-UPGRADE-NO-RECREATE** (MED, ops) — A hive binary update restarts the
  daemon. Running jobs keep their CPU, DNS and log settings until their next
  `job_run` (`containerSpec`, `box/install.sh`).
  Owner decision. no test — ops.
  **Options:** (a) resubmit jobs after an upgrade, (b) recreate jobs on
  upgrade. **Default if nothing is decided:** (a).

## Job input

- **JOB-NULL-FIELDS** (MED, design) — JSON null in `restart`, an `env` value or a
  `cmd` element decodes to false or an empty string, passes validation and
  replaces the running job. A `restart: true` job replaced by a request with
  all three nulls got a new container with restart off and empty values, and
  both APIs answered 200 (`api/api.go::decode`, `api/mcp.go::bind`,
  `job.Job`). Measured: a scratch fix that rejects a literal null in the
  strict decoder, shared by both APIs, is +27/−7 lines and made all six
  null cases return 400 before `Run`, while explicit false, empty strings
  and the string `"null"` still passed. Owner decision. no test — not fixed.
  **Options:** (a) accept the zero values, (b) reject null at the decoder.
  **Default if nothing is decided:** (a).

## SSH sessions

- **SSH-SESSION-EXPIRY** (MED, design) — A certificate gates new logins.
  An open session can outlive the certificate (`signCert`, `api/enter.go`). Owner decision. no test — design.
  **Options:** (a) check expiry at login, (b) enforce a session deadline.
  **Default if nothing is decided:** (a).
- **SSH-IMAGE-SHELL** (MED, design) — `hive enter` requires `sh` in the job
  image for an interactive shell or command (`api/enter.go`).
  Owner decision. no test — design.
  **Options:** (a) require images with `sh` for SSH, (b) add direct executable
  access. **Default if nothing is decided:** (a).
- **SSH-ENTER-WHITESPACE** (LOW, design) — `hive enter` splits
  `SSH_ORIGINAL_COMMAND` at the first space only. A quoted command with a tab
  after the job name reads as a job named `hello<TAB>`: exit 1 `no such job`.
  Leading spaces give an empty name: exit 1 `no job given`. Reproduced on the
  e2e host, also through OpenSSH (`main.go::enter`). Measured: skipping
  leading spaces and tabs and splitting at the first space or tab is +5/−2
  lines. Owner decision. no test — not fixed.
  **Options:** (a) the caller passes the name, one space, then the command,
  (b) tolerate tabs and leading whitespace. **Default if nothing is decided:** (a).
- **SSH-AUDIT-COMMAND** (LOW, ops) — The `job_enter` line puts the whole
  command in the journal, secrets typed in it included (`main.go::enter`).
  Owner decision. no test — ops.
  **Options:** (a) keep the full command, (b) log its first word.
  **Default if nothing is decided:** (a).
- **SSH-ORPHAN-COMMAND** (MED, design) — A command started by a session that
  then disconnects can keep running in the job and hold host resources until
  it exits or the container stops. `hive enter` refuses a login if it counts
  16 running execs. Concurrent logins can pass the same check before their
  execs start: 12 connections opening 10 sessions each left 103 running execs,
  about 400 MB of containerd memory outside the job's cgroup, the same order
  as a job's own 512 MiB (JOB-OWNER-QUOTA). A child owner's sessions count
  against its job, so 16 of them lock the parent out of `hive enter`, and the
  parent's only remedy is `job_kill`, which removes `/data`
  (`api/enter.go`, `main.go`, `e2e_ssh_test.go::TestSessionCap`).
  Owner decision. **Options:** (a) keep the check at login, (b) enforce a
  limit or stop the exec on disconnect. **Default if nothing is decided:** (a).
- **SSH-USER-SLICE** (LOW, ops) — With `pam_systemd`, the host processes of
  `docker exec` sessions may run in the `user-<uid>.slice` of `hive`, which
  has its own `TasksMax`, instead of the sshd service cgroup. Not tested on a
  host with logind (`api/enter.go`). Owner decision. no test — ops.
  **Options:** (a) accept the slice limit as the host-wide cap, (b) set limits
  for the slice. **Default if nothing is decided:** (a).
- **SSH-PENALTY-SHARED** (LOW, ops) — sshd's default `PerSourcePenalties`
  counts each failed login against the source address. All folders of an
  arizuko instance reach the box from one address, so five logins with an
  expired certificate (`signCert`, 10 minutes) locked a valid certificate out
  for 26 seconds on the e2e host (cap 600 seconds). Owner decision. no test — ops.
  **Options:** (a) accept, (b) the operator sets `PerSourcePenaltyExemptList`
  for the arizuko host in the box's sshd_config (global, so the `Match User
  hive` drop-in cannot carry it). **Default if nothing is decided:** (a).

## Operations

- **INSTALL-INTERRUPTED-UPGRADE** (MED, ops) — `box/install.sh` copies the
  binary, units and firewall rules before it restarts units. A run killed
  between the two leaves the new files installed, so the next run sees no
  change and restarts nothing. The old firewall rules or binary stay active.
  Owner decision. no test — ops.
  **Options:** (a) the operator restarts the box units after a killed run:
  `systemctl restart hive-firewall`, which restarts hive, Caddy and the
  registry through `Requires=`, (b) the installer restarts a unit whose installed
  file differs from the one it loaded. **Default if nothing is decided:** (a).
- **ROLE-PRESET-DEFAULTS** (MED, config) — The role refuses a host that lacks
  `gvisor_channel`, `runsc_args` and `allowed_users: [hive]` instead of
  setting them, so the operator types three values with one correct form
  (minsrv `ansible/roles/hive/tasks/main.yml`, `common`'s `gvisor.yml`).
  Owner decision. no test — config.
  **Options:** (a) the role asserts and the README states the values,
  (b) the role sets `runsc_args` and `allowed_users` and the channel
  defaults to a pinned date. **Default if nothing is decided:** (a).
- **OPS-NOT-PUBLISHED** (MED, ops) — hive main 999507a1739c3e6ce7600d03fed67d0b30e9174a
  and arizuko main 90548b7b993917cbd201d1676431b82698e134c8 (with `token issue
  bearer --aud`) are on GitHub. minsrv's `hive` role is unchecked. Owner
  decision. no test — ops.
  **Options:** (a) name the three revisions in the README, (b) leave it.
  **Default if nothing is decided:** (a).
- **ROLE-PORT-RACE** (LOW, ops) — The role inspects the box containers, then
  lists listeners with `ss`. A crash-looping box container absent at the
  inspect and back at the `ss` makes its docker-proxy look foreign, and the
  role fails before it copies the files that would repair the box (5 of 8 runs
  with a broken Caddyfile). Workaround: stop the crash-looping unit and rerun.
  no test — ops.
- **ROLE-VERSION-SKEW** (MED, ops) — The role copies units from `hive_src`
  without checking their prerequisites. For example, the registry unit needs
  `/etc/hive/registry.env` and fails to start if a mismatched role omits the
  file (minsrv `ansible/roles/hive/tasks/main.yml`). Owner decision. no test — ops.
  **Options:** (a) use a compatible role and `hive_src`,
  (b) the role asserts the units' needs. **Default if nothing is decided:** (a).
- **ROLE-PARENT-OWNER** (LOW, ops) — The role's directory tasks create a missing
  `/srv/key` or `/srv/run` owned by `hive` when `common` has not created it
  first (minsrv `ansible/roles/hive/tasks/main.yml`). Owner decision. no test — ops.
  **Options:** (a) run `common` first, (b) the role requires the parents.
  **Default if nothing is decided:** (a).
- **ROLE-FOREIGN-CONTAINER** (MED, ops) — The role's unlabelled-container check
  trusts an active unit. A foreign container started under a box name while
  its unit runs is taken as the box's. The role refuses the container when the
  unit is inactive (`ansible/roles/hive/tasks/main.yml` in minsrv).
  Owner decision. no test — ops.
  **Options:** (a) operators do not reuse box names, (b) compare container
  IDs with the unit's. **Default if nothing is decided:** (a).

- **OPS-FIREWALL-UNGUARDED** (MED, ops) — The box units require
  `hive-firewall.service`, but `docker.service` does not. If `nft -f` fails at
  boot, dockerd still starts and restarts the jobs without the rules. An
  `nft flush ruleset` leaves `hive-firewall` active and the table gone until
  the unit restarts, and nothing reports it (`box/hive-firewall.service`).
  Owner decision. no test — ops.
  **Options:** (a) operators watch the unit and the table, (b) a drop-in makes
  `docker.service` require the unit, which the role would install.
  **Default if nothing is decided:** (a).
- **OPS-HEALTH-SHALLOW** (MED, ops) — `/health` answers 200 without checking
  docker, the registry or authd (`api/api.go`). Owner decision. no test — ops.
  **Options:** (a) use `/health` as liveness only, (b) check dependencies.
  **Default if nothing is decided:** (a).
- **OPS-DOCKER-DAEMON-JSON** (MED, ops) — minsrv's `common` role writes
  `/etc/docker/daemon.json` with the default log driver `none` and mode 0644.
  New containers without an explicit driver use `none`
  (`ansible/roles/common/templates/docker_daemon.json.j2` in minsrv).
  Owner decision. no test — ops.
  **Options:** (a) keep the shared file, (b) hive-only containers set their own
  driver and the file keeps the host default. **Default if nothing is decided:** (a).
- **OPS-RUNSC-PATCH** (MED, ops) — `gvisor_channel` accepts a date with a patch
  wildcard and allows downgrades. A patch that passes hive's `--overlay2` check
  can fail runed's checksum manifest (`ansible/roles/common/tasks/gvisor.yml`
  in minsrv). Owner decision. no test — ops.
  **Options:** (a) pin the full runsc version per host, (b) check the manifest
  in the hive role. **Default if nothing is decided:** (a).

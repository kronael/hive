# hive limits

The box and its access rules are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Network and name ownership

- **HIVE-SHARED-NETWORK** (HIGH, design) — Jobs share network `hive`, reach
  each other's ports by IP and have internet egress (`containerSpec`).
  `box/hive.nft` drops their traffic to private, shared, link-local and
  loopback ranges outside the bridge, so they cannot reach the LAN or a cloud
  metadata service. They still leave through the host's public address, which
  an IP allowlist that trusts the host accepts. Host processes with uid other
  than 0 cannot open connections to them.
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
- **HIVE-LOOPBACK-ROOT** (MED, design) — Only uid 0 reaches the registry, on
  `127.0.0.1:5000` or on its bridge address (`box/hive.nft`). Root on the host,
  including root in a `--network host` container, reads and pushes any tenant's
  images without credentials. Owner decision. Measured:
  `e2e_test.go::TestBox/Registry/root_only` covers non-root on both addresses.
  **Options:** (a) trust host root, (b) put registry credentials on the
  loopback listener. **Default if nothing is decided:** (a).
- **HIVE-COOKIE-SCOPE** (HIGH, design) — Every job is served under
  `*.<domain>`, so one tenant's job can set a cookie for `.<domain>` that every
  other tenant's job receives (`box/Caddyfile`). Owner decision. no test — design.
  **Options:** (a) tenants treat the domain as one origin family, (b) serve
  jobs from a public-suffix domain or a per-owner domain.
  **Default if nothing is decided:** (a).
- **TLS-CERT-BUDGET** (HIGH, ops) — Let's Encrypt limits new certificates per
  registered domain, and every job name under `*.<domain>` takes one. No
  per-owner cap on names exists, so one owner can exhaust the budget for all
  (`box/Caddyfile`). Owner decision. no test — ops.
  **Options:** (a) trust owners, (b) cap job names per owner, (c) a wildcard
  certificate. **Default if nothing is decided:** (a).
- **ROLE-VERSION-SKEW** (MED, ops) — The registry unit needs
  `/etc/hive/registry.env`, which only the current role writes. An older role
  applied with a newer `hive_src` installs a registry unit that fails to
  start, and nothing checks that role and `hive_src` match (minsrv
  `ansible/roles/hive/tasks/main.yml`). Owner decision. no test — ops.
  **Options:** (a) apply the role and `hive_src` from the same revisions,
  (b) the role asserts the units' needs. **Default if nothing is decided:** (a).
- **ROLE-PARENT-OWNER** (LOW, ops) — The role's directory tasks create a missing
  `/srv/key` or `/srv/run` owned by `hive` when `common` has not created it
  first (minsrv `ansible/roles/hive/tasks/main.yml`). Owner decision. no test — ops.
  **Options:** (a) run `common` first, (b) the role requires the parents.
  **Default if nothing is decided:** (a).
- **ROLE-FAILED-UNIT** (LOW, ops) — A box unit in the failed (start-limit) state
  with an unlabelled container makes the role refuse instead of repairing
  (minsrv `ansible/roles/hive/tasks/main.yml`). Owner decision. no test — ops.
  **Options:** (a) the operator removes the container, (b) the role resets
  the unit. **Default if nothing is decided:** (a).
- **ROLE-FOREIGN-CONTAINER** (MED, ops) — The role's unlabelled-container check
  trusts an active unit. A foreign container started under a box name while
  its unit runs is taken as the box's (`ansible/roles/hive/tasks/main.yml` in
  minsrv). Owner decision. no test — ops.
  **Options:** (a) operators do not reuse box names, (b) compare container
  IDs with the unit's. **Default if nothing is decided:** (a).

## Identity and credentials

- **AUTH-ONE-ISSUER** (MED, config) — Each hive trusts one authd key set and
  serves one arizuko instance (`auth.Verifier`).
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

Arizuko source citations use `6f5097425d20251411edad18abe0ea977dad37e5`.

## Resources and storage

- **JOB-START-BUDGET** (MED, latency) — `start_ms_p50` measured 1155, 876,
  777 and 844 ms against a 1000 ms budget with nested Docker in a VM and
  gVisor systrap. The cold first run exceeds the budget. Owner decision.
  Measured: `e2e_ssh_test.go::TestBudget`.
  **Options:** (a) keep the startup budget, (b) change how the test measures startup.
  **Default if nothing is decided:** (a).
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
- **JOB-REPLACE-CRASH** (MED, ops) — A hard crash of hive or the host between
  stopping the old container and starting the new one leaves the old container
  stopped. The next `job_run` of the name, or `job_kill`, removes the unstarted
  `next-hive-<name>`; the owner reruns the job to bring it back
  (`Docker.Run`, `Docker.settle`). When `job_kill` settles a started
  `next-hive-<name>`, that call returns `no such job`, because its status names
  the old container; a second `job_kill` removes the job. Owner decision. no test — ops.
  **Options:** (a) the owner reruns, (b) hive restarts the old container at
  startup. **Default if nothing is decided:** (a).
- **JOB-TRANSIENT-RESTART** (MED, design) — A dockerd restart ends transient
  jobs on the default host. Their policy is `no` (`containerSpec`).
  Owner decision. no test — design.
  **Options:** (a) caller resubmits if needed, (b) qualify Docker live restore.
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
  the `syslog` log driver (`logDriver`). One job printing without limit
  floods journald and rotates out every other service's lines. Owner decision.
  no test — ops.
  **Options:** (a) rely on journald's rate limit and size cap, (b) a log driver
  with a per-job cap. **Default if nothing is decided:** (a).
- **JOB-DISK-FILL** (HIGH, ops) — A job's `/data` volume and image layers are
  uncapped. A small compressed layer can expand to gigabytes. Either can fill
  `/var/lib/docker` for every tenant (`containerSpec`, `box/hivebox-registry.service`).
  Not reproduced. Owner decision. no test — ops.
  **Options:** (a) operator watches the disk, (b) per-owner storage quotas.
  **Default if nothing is decided:** (a).
- **JOB-UPGRADE-NO-RECREATE** (MED, ops) — An upgrade restarts hive and does
  not recreate running jobs. A job keeps the CPU, DNS and log preset it was
  created with until its next `job_run` (`containerSpec`, minsrv
  `ansible/roles/hive/handlers/main.yml`). Owner decision. no test — ops.
  **Options:** (a) resubmit jobs after an upgrade, (b) recreate jobs on
  upgrade. **Default if nothing is decided:** (a).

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
- **SSH-AUDIT-COMMAND** (LOW, ops) — The `job_enter` line puts the whole
  command in the journal, secrets typed in it included (`main.go::enter`).
  Owner decision. no test — ops.
  **Options:** (a) keep the full command, (b) log its first word.
  **Default if nothing is decided:** (a).
- **SSH-ORPHAN-COMMAND** (MED, design) — A command started by a session that
  then disconnects keeps running as an exec of the job until it exits, or the
  job is rerun or killed. Each orphan costs about 3.9 MB and 2 tasks of
  `containerd.service`, outside the job's cgroup and its 512 processes.
  `hive enter` refuses `too many sessions` (exit 1, audit line with `err`) when
  the job has 16 running execs, which bounds one job at about 63 MB; the number
  of jobs per owner is not capped ([JOB-OWNER-QUOTA](#resources-and-storage))
  (`api/enter.go`, `TestSessionCap`). Owner decision.
  **Options:** (a) the cap bounds it, (b) run the command under a timeout or
  kill the exec on disconnect. **Default if nothing is decided:** (a).
- **SSH-USER-SLICE** (LOW, ops) — With `pam_systemd`, the host processes of
  `docker exec` sessions may run in the `user-<uid>.slice` of `hive`, which
  has its own `TasksMax`, instead of the sshd service cgroup. Not tested on a
  host with logind (`api/enter.go`). Owner decision. no test — ops.
  **Options:** (a) accept the slice limit as the host-wide cap, (b) set limits
  for the slice. **Default if nothing is decided:** (a).

## Operations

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
  Other containers created later lose their previous log driver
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

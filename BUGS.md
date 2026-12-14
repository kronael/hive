# hive limits

The box and its access rules are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Network and name ownership

- **HIVE-SHARED-NETWORK** (HIGH, design) — Jobs share network `hive`, reach
  each other's ports by IP and have open internet egress (`containerSpec`).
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

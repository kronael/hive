# hive limits

The box and its access rules are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Network and name ownership

- **HIVE-SHARED-NETWORK** (HIGH, design) — Jobs share network `hive`, reach
  each other's ports and have open internet egress (`job/docker.go:98-109`).
  Owner decision. no test — design.
  **Options:** (a) shared network with open egress, (b) per-owner networks
  joined by Caddy and an egress policy.
  **Default if nothing is decided:** (a).
- **HIVE-NAME-REUSE** (HIGH, design) — The first owner to claim a name holds
  it until `job_kill` removes its volume (`job/docker.go:123-138,230-243`).
  If kill stops after removing the container, the owner must run and kill
  the job again to release the claim. The next owner gets a fresh volume at
  the same browser origin. Cookies and other browser storage can carry over
  (`box/Caddyfile:28-36`). Owner decision. no test — design.
  **Options:** (a) release names on kill, (b) reserve names across deletion.
  **Default if nothing is decided:** (a).

## Identity and credentials

- **AUTH-ONE-ISSUER** (MED, config) — Each hive trusts one authd key set and
  serves one arizuko instance (`auth/auth.go:53-68,85`).
  Owner decision. no test — config.
  **Options:** (a) one hive per instance, (b) multiple key sets with
  instance-qualified owners. **Default if nothing is decided:** (a).
- **AUTH-REGISTRY-PATH** (MED, design) — Folders outside Distribution's
  repository-path grammar get 403 (`auth/auth.go:102-105,124-128`,
  `api/registry.go:38-42`). Owner decision. no test — design.
  **Options:** (a) require registry-compatible folders, (b) map folder names
  to repository paths. **Default if nothing is decided:** (a).
- **AUTH-TOKEN-REVOCATION** (HIGH, ops) — hive uses cached keys to verify
  tokens (`auth/auth.go:66,77`, go-oidc `oidc/jwks.go:152-166`). The arizuko CLI
  uses the supplied `--ttl` (`cmd/arizuko/token.go:127,141,170-173`). The package chooses 30 days
  (`arizuko/README.md:23-26`). authd caps its own mints at one hour
  (`authd/main.go:24`, `authd/server.go:161-174`). Owner decision. no test — ops.
  **Options:** (a) wait for the token to expire, (b) rotate the authd key
  (`authd/README.md:156-163`), wait for the retired `kid` to leave the key set
  one hour after retirement (`authd/server.go:53-74`), then restart hive to
  clear its cached keys. This ends every token signed by the retired key.
  **Default if nothing is decided:** (a).
- **AUTH-INHERITED-TOKENS** (HIGH, config) — A folder with tool grants and
  without its own `HIVE_TOKEN` acts as the ancestor whose token it resolves.
  `shell:env:*` can export both `HIVE_TOKEN` and `HIVE_PUSH_TOKEN`, including
  inherited values, unless a deny applies (`arizuko/connector.toml:5-8`, arizuko
  `store/secrets/secrets.go:493-519`, `routd/sibling_db.go:60-85,120-126`).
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
  container (`job/docker.go:93-109`). Each owner can consume host capacity
  across multiple jobs, images and volumes. Owner decision. no test — design.
  **Options:** (a) per-container limits, (b) add per-owner quotas.
  **Default if nothing is decided:** (a).
- **JOB-RETAINED-RESOURCES** (MED, ops) — Exited containers, pulled images,
  registry blobs and host log files accumulate without cleanup
  (`job/docker.go:113-164,230-243`, `box/hivebox-registry.service:17-21`,
  minsrv `ansible/roles/rsyslog/defaults/main.yml:3`). Owner decision. no test — ops.
  **Options:** (a) caller removes transient jobs and operator manages image,
  blob and log retention, (b) define automatic retention.
  **Default if nothing is decided:** (a).
- **JOB-TRANSIENT-RESTART** (MED, design) — A dockerd restart ends transient
  jobs on the default host. Their policy is `no` (`job/docker.go:88-91,103`).
  Owner decision. no test — design.
  **Options:** (a) caller resubmits if needed, (b) qualify Docker live restore.
  **Default if nothing is decided:** (a).
- **JOB-DATA-BACKUP** (MED, ops) — With Docker's default data root, a backup
  of `/srv/data` omits the jobs' `/data` volumes (`job/docker.go:109,132`).
  Owner decision. no test — ops.
  **Options:** (a) operator backs up job volumes separately, (b) automate
  volume backups with host backups. **Default if nothing is decided:** (a).
- **JOB-EPHEMERAL-ROOT** (MED, design) — gVisor keeps up to 64 MB of root
  writes in memory (`job/docker.go:32,65-72`). Restarting the container
  loses these writes, including crash restarts and restarts after dockerd or
  the host restarts. Owner decision. no test — design.
  **Options:** (a) keep durable files in `/data`, (b) add persistent roots
  for agent machines. **Default if nothing is decided:** (a).
  [gVisor root overlay](https://gvisor.dev/docs/user_guide/filesystem/#global-configuration).
- **JOB-ANONYMOUS-VOLUMES** (LOW, ops) — hive asks docker to remove anonymous
  volumes when it removes a container (`job/docker.go:163-164`). Docker
  can leave an in-use volume even on success. Owner decision. no test — ops.
  **Options:** (a) rely on best-effort removal, (b) reconcile orphaned volumes.
  **Default if nothing is decided:** (a).
  [Moby removal](https://github.com/moby/moby/blob/v26.1.5/daemon/delete.go#L163-L174).

## SSH sessions

- **SSH-SESSION-EXPIRY** (MED, design) — A certificate gates new logins.
  An open session can outlive the certificate (`api/ssh.go:17-31`,
  `api/enter.go:27-35`). Owner decision. no test — design.
  **Options:** (a) check expiry at login, (b) enforce a session deadline.
  **Default if nothing is decided:** (a).
- **SSH-IMAGE-SHELL** (MED, design) — `hive enter` requires `sh` in the job
  image for an interactive shell or command (`api/enter.go:27-35`).
  Owner decision. no test — design.
  **Options:** (a) require images with `sh` for SSH, (b) add direct executable
  access. **Default if nothing is decided:** (a).

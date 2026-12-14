# hive limits

The box and its access rules are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Network and name ownership

- **HIVE-SHARED-NETWORK** (HIGH, design) — Jobs share network `hive`, reach
  each other's ports and have open internet egress. Separate tenants would
  need per-owner networks and a proxy attached to each.
- **HIVE-NAME-REUSE** (HIGH, design) — The first owner to claim a name holds
  it until `job_kill` removes its volume. If kill stops after removing the
  container, the volume still holds the claim. The owner must run and kill
  the job again to release the name. The next owner gets an empty volume at
  the same URL. Visitors' cookies and other browser storage can carry over.

## Identity and credentials

- **AUTH-ONE-ISSUER** (MED, config) — Each hive trusts one authd key set and
  serves one arizuko instance.
- **AUTH-REGISTRY-PATH** (MED, design) — Folders outside Distribution's
  repository-path grammar cannot act as hive owners. Their tokens get 403.
- **AUTH-TOKEN-REVOCATION** (HIGH, ops) — The CLI can mint 30-day folder
  tokens. authd caps tokens it mints at one hour. To revoke access before
  expiry, rotate the authd signing key, remove the retired `kid` from the
  key set and restart hive to clear the verifier's cached key. Regular
  rotation retains the retired key for an hour. This revokes every token
  signed by that key.
- **AUTH-INHERITED-TOKENS** (HIGH, config) — A folder with tool grants and
  without its own `HIVE_TOKEN` acts as the ancestor whose token it resolves.
  `shell:env:*` exports both `HIVE_TOKEN` and `HIVE_PUSH_TOKEN`, including
  inherited values. Give each enabled folder its own tokens and deny shell
  access to token names the folder does not need.

## Resources and storage

- **JOB-OWNER-QUOTA** (HIGH, design) — The box caps memory and processes per
  container. Each owner can consume host capacity across multiple jobs, images
  and volumes.
- **JOB-RETAINED-RESOURCES** (MED, ops) — hive collects neither exited
  containers nor pulled images, registry blobs or host log files. The caller
  cleans up transient jobs. The operator manages image, blob and log retention.
- **JOB-TRANSIENT-RESTART** (MED, design) — A dockerd restart ends transient
  jobs. Their restart policy is `no`.
- **JOB-DATA-BACKUP** (MED, ops) — Job volumes sit outside `/srv/data`. A
  backup of that tree omits the jobs' `/data`.
- **JOB-EPHEMERAL-ROOT** (MED, design) — gVisor caps root filesystem writes
  at 64 MB in memory. Put files that must survive replacement under `/data`.
- **JOB-ANONYMOUS-VOLUMES** (LOW, ops) — hive asks docker to remove anonymous
  volumes when it removes a container. Docker can report success and leave
  an anonymous volume in use.

## SSH sessions

- **SSH-SESSION-EXPIRY** (MED, design) — A certificate gates new logins.
  An open session can outlive the certificate.
- **SSH-IMAGE-SHELL** (MED, design) — `hive enter` requires `sh` in the job
  image for an interactive shell or command.

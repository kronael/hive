# AGENTS.md

hive is a minimal Nomad for arizuko: one small Go daemon that runs jobs as
docker containers, behind arizuko's tokens. Everything else on the server is an
existing tool with a preset.

## Gates

- `make lint` is the one lint gate: gofmt, go vet, golangci-lint.
- `make test` runs `go test ./... -count=1 -short -race`. A gate's `--- PASS`
  lines are required output: `go test` exits 0 when `-run` matches nothing.
- `make build` writes `dist/hive` with `CGO_ENABLED=0`.

## Rules

- Identity is configured, never derived: paths, domains and URLs come from
  configuration; a name that is not a path is a constant in the one place that
  reads it.
- No caches and no state in the daemon: docker is the store.
- No comments that narrate history; names and types carry intent.
- Minimal: add code for a measured unmet requirement only.

## End-to-end host

The e2e host is a privileged container with systemd, docker and sshd. Run it
only in a disposable VM, never on a workstation or a shared host.

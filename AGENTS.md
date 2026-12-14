# AGENTS.md

hive is a minimal Nomad for arizuko: one small Go daemon that runs jobs as
docker containers, behind arizuko's tokens. Everything else on the server is an
existing tool with a preset.

## Gates

- `make lint` is the one lint gate. It runs gofmt and go vet, and runs golangci-lint when installed.
- `make test` runs `go test ./... -count=1 -short -race`. When using `-run`,
  add `-v` and check the named test's `--- PASS` line.
- `make build` writes `dist/hive` with `CGO_ENABLED=0`.

## Rules

- Read deployment identity, domains and URLs from configuration. Define fixed
  names and paths as constants where the code reads them.
- Use Docker as the job store. The authd key set is the daemon's only cache.
- No comments that narrate history; names and types carry intent.
- Minimal: add code for a measured unmet requirement only.

## End-to-end host

The e2e host is a privileged container with systemd, docker and sshd. Run it
only in a disposable VM, never on a workstation or a shared host.

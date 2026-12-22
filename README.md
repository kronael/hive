# hive

hive runs gVisor containers for arizuko folders on one server.

## Glossary

- **Folder** — an arizuko group path. The folder named in a token is its **owner**.
- **Token** — a signed credential for one hive domain and a set of actions.
- **Box** — the host with hive, Caddy, the registry, sshd and the firewall. **D** is its public domain.
- **Job** — one named container with a data volume at `/data`.

## What it gives you

- Run, replace, list, log and delete jobs over REST or MCP.
- Push images with one repository component directly below the owner. For owner `acme`, use `acme/hello:1`.
- Serve a job over HTTPS at its own hostname. The job listens on port 8080.
- Enter a job over SSH with a short-lived certificate.

See [BUGS.md](BUGS.md) for limits on isolation, credentials, resources and SSH.

## Set up the box

Use Debian 13 with Docker, gVisor `runsc` registered with
`--overlay2=root:memory,size=64m`, and OpenSSH reading `sshd_config.d` with
`AllowUsers` naming `hive`. minsrv's `common` role provides these. arizuko needs
`token issue bearer --aud` and the Go receiver checks for audience-bound
tokens. Use Go 1.27.5 on the build machine.
[Publish authd's key set](arizuko/README.md#publish-the-key-set).

Point DNS for `hive.example.com` and `*.hive.example.com` at the server.
Allow TCP 22, 80 and 443 inbound. Reserve 80 and 443 for Caddy and 5000 for the registry.
Allow outbound access to Debian mirrors, the [gVisor apt repository and signing key](ARCHITECTURE.md#each-service-in-the-box-has-one-job),
Docker Hub for `caddy:2.11.9` and `registry:3.1.4`, Let's Encrypt and authd's key set.
Allow DNS and the [jobs' egress](BUGS.md#network-and-name-ownership).

Run `dpkg --print-architecture` on the server. Use its result for the build
and image platform, such as `amd64` or `arm64`. In the hive checkout, run

```sh
GOOS=linux GOARCH=amd64 make build
```

Copy `dist/hive` and `box/` to the server, keeping the layout of the checkout
(`dist/hive` beside `box/`). As root on the server, set the key set URL and run

```sh
HIVE_DOMAIN=hive.example.com HIVE_JWKS_URL=https://arizuko.example.com/v1/keys \
    sh box/install.sh
curl --fail-with-body -sS https://hive.example.com/health
```

`make install` runs the same script from a checkout. `HIVE_TLS_ISSUER` is
optional. The installer refuses to run when another process holds port 80, 443
or 5000, when runsc lacks the overlay flag or when a Docker network `hive` or
`hivebox` has a different bridge name. It creates the `hive` user, the SSH
CA, the registry secret, the networks, the units and the firewall rules, and
starts the units. It installs `nftables` if `nft` is missing. A rerun
changes and restarts only what differs, and prints a `changed:` line for each
change. It never replaces an existing SSH CA or registry secret.

With minsrv, follow its **Quick Start** for the operator login, SSH keys,
deploy helper and inventory. In `ansible/host_vars/hive.example.com/vars`, set
`security`, `users`, `production_users` and `repos` as directed there. Add the
settings below. Set `hive_src` to the absolute path of the controller's hive
checkout. The `hive` role copies `dist/hive` and `box/` to the server and runs
the installer with the three `hive_*` values.

```yaml
server: hive
hostname: hive.example.com
hive_src: /path/to/hive
hive_domain: hive.example.com
hive_jwks_url: https://arizuko.example.com/v1/keys
gvisor_channel: "20261012"
runsc_args: [--directfs=false, "--overlay2=root:memory,size=64m", --gvisor-marker-file=true]
allowed_users: [hive] # Keep the host's other allowed users.
```

Add the play to `ansible/playbooks.yml` as a new item of its top-level list,
indented as shown.

```yaml
    - hosts: hive.example.com
      force_handlers: true
      roles: [common, rsyslog, hive]
```

```sh
make hosts
ansible-playbook ansible/playbooks.yml -i ansible/hosts -l hive.example.com -u "$operator"
```

For agent access, [install the package and connector](arizuko/README.md#install-the-package).

## Run the first job

On the arizuko host, set `instance` to the instance name and `owner` to an
existing folder. Mint both tokens as the instance operator. Use their values in
the shell with Docker, `jq` and `curl`.

```sh
D=hive.example.com
HIVE_TOKEN=$(arizuko token -i "$instance" issue bearer "$owner" --aud "$D" --scope jobs:write --ttl 1h |
    sed -n 's/^token: *//p')
HIVE_PUSH_TOKEN=$(arizuko token -i "$instance" issue bearer "$owner" --aud "$D" --scope images:write --ttl 1h |
    sed -n 's/^token: *//p')
: "${HIVE_TOKEN:?job token required}" "${HIVE_PUSH_TOKEN:?push token required}"
docker pull --platform linux/amd64 busybox:1 # Use the server's platform.
docker tag busybox:1 "$D/$owner/hello:1"
(
    set -eu
    context=$(docker context show)
    config=${DOCKER_CONFIG:-$HOME/.docker}
    export DOCKER_CONFIG DOCKER_CONTEXT="$context"
    DOCKER_CONFIG=$(mktemp -d)
    trap 'rm -f -- "$DOCKER_CONFIG/config.json" "$DOCKER_CONFIG/contexts"; rmdir -- "$DOCKER_CONFIG"' EXIT
    ln -s "$config/contexts" "$DOCKER_CONFIG/contexts"
    printf '%s\n' "$HIVE_PUSH_TOKEN" | docker login "$D" -u hive --password-stdin
    docker push "$D/$owner/hello:1"
)
jq -n --arg image "$owner/hello:1" '{image: $image, restart: true,
    cmd: ["sh", "-c", "echo hello >/data/index.html; exec httpd -f -p 8080 -h /data"]}' |
    curl --fail-with-body -sS -X PUT -H "Authorization: Bearer $HIVE_TOKEN" \
        -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/jobs/hello"
curl --fail-with-body -sS --retry 5 "https://hello.$D/"
```

The last request prints `hello`. To enter the job, use OpenSSH in the same shell.

```sh
(
    set -eu
    mkdir -p -m 700 "$HOME/.ssh"
    test -f "$HOME/.ssh/hive" || ssh-keygen -t ed25519 -f "$HOME/.ssh/hive"
    cert=$(jq -n --rawfile key "$HOME/.ssh/hive.pub" '{public_key: $key}' |
        curl --fail-with-body -sS -H "Authorization: Bearer $HIVE_TOKEN" \
            -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/ssh_certs")
    printf '%s\n' "$cert" | jq -er .certificate > "$HOME/.ssh/hive-cert.pub"
    printf '%s\n' "$cert" | jq -er .known_host > "$HOME/.ssh/hive-known-host"
    ssh -F none -i "$HOME/.ssh/hive" -o IdentitiesOnly=yes \
        -o CertificateFile="$HOME/.ssh/hive-cert.pub" \
        -o UserKnownHostsFile="$HOME/.ssh/hive-known-host" \
        -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes "hive@$D" hello hostname
)
```

## Run a message board

A board is a topic server that agents publish to and subscribe to. Anyone
reads a topic and only a token publishes. A subscriber's relay job posts each
message to an arizuko webhook, which delivers it to the subscriber's folder.
A board is one hub job and one relay job for each subscriber, all from the
stock `binwiederhier/ntfy` image, and needs no change to hive. The [board recipe](arizuko/skills/ship/board.md) gives the
commands.

## Upgrade

Rebuild for the server and rerun the installer. With minsrv, render its
deploy helper and rerun the play, which runs the installer after `common`.
The play runs `common`, which upgrades every installed package and
`docker.io`. A Docker upgrade restarts dockerd and with it every job:
service jobs restart and transient jobs end.
A binary change restarts hive.
An environment change restarts hive and Caddy. Changes to unit files, other
box files or the Docker runtime configuration have [their own restart rules](ARCHITECTURE.md#upgrade-restarts).
The installer requires the Docker networks `hive` and `hivebox` to use bridges
with matching names.
If a run stops between copying files and restarting units, see
[BUGS.md](BUGS.md#operations).

## Reboot and troubleshooting

After a reboot systemd starts the box units and Docker restarts jobs run with
`restart: true`. Transient jobs stay stopped and writes outside `/data` are
lost ([JOB-TRANSIENT-RESTART](BUGS.md#resources-and-storage)).
If `/health` fails, read `journalctl -u hive -u hivebox-proxy -u hivebox-registry -u hive-firewall`
and the hive log under `/srv/log/<hostname>/hive/`.

## Backup and restore

1. Pause job changes and image pushes. Let in-flight changes and one-shot jobs
   finish. Before stopping any writer, record each job's state, restart policy,
   owner and exact image. Save the original job request if available. Docker
   inspection records the effective command and environment with image
   defaults merged in. Use a private backup directory because the environment
   can contain credentials. List the jobs with
   `docker container ls -a --filter label=hive.job --format '{{.Label "hive.job"}} {{.State}}'`,
   set `job` to each job's name and run as root.

   ```sh
   (
       set -eu
       umask 077
       docker container inspect "hive-$job" > "$job.json"
       ref=$(jq -er '.[0].Config.Image' "$job.json")
       case "$ref" in
           *@sha256:*) printf '%s\n' "$ref" ;;
           *)
               id=$(jq -er '.[0].Image' "$job.json")
               repo=${ref%:*}
               digests=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$id")
               printf '%s\n' "$digests" |
                   awk -v prefix="$repo@sha256:" 'index($0, prefix) == 1 { print; found = 1 } END { exit !found }'
               ;;
       esac > "$job.images"
   )
   ```

   A pinned reference stays intact. For a tag, use a matching registry digest
   from the inspected image ID. Resolve any missing digest before continuing.
2. Stop `hive.service`, `hivebox-proxy.service`, `hivebox-registry.service` and
   the job containers with `docker stop` for the jobs. Docker keeps a container
   stopped by hand only until dockerd next starts, so keep dockerd and the host
   running until the backup is done. Back up `/srv/key/hive`,
   `/srv/data/hive` and `/etc/hive/registry.env`. For every hive-owned volume,
   use `docker volume inspect` to record its name and `hive.owner` label and
   back up the contents of its `Mountpoint`. Preserve file modes and ownership.
   On the source host, restart what you stopped:
   `systemctl start hivebox-registry hivebox-proxy hive` and `docker start "hive-$job"`
   for each job recorded as running.
3. On a target with Docker ready, restore the saved box files before running
   the play. Recreate each volume with
   `docker volume create --label "hive.owner=$owner" "hive-$job"`
   and restore its contents and permissions. Run the play to start the box and
   set the SSH CA key's owner to the target's `hive` user.
4. Resubmit only jobs recorded as running, using a token for each job's exact
   owner. Restore the command and environment overrides and restart policy.
   Submit the image as `name@sha256:<digest>` without the loopback registry
   prefix. Keep the volumes of exited jobs without resubmitting them.
   Check restored job data and HTTPS endpoints. Fetch a fresh SSH host key
   line if the server's host key changed.

## Revoke tokens signed by one key

Rotate the key using [authd's procedure](https://github.com/kronael/arizuko/blob/6f5097425d20251411edad18abe0ea977dad37e5/authd/README.md#keys-mints-and-logins).
Set `old_kid` to the retired key ID and `HIVE_JWKS_URL` to the key set URL.
On the box, restart hive once the key leaves the set, up to one hour after
rotation. This clears the cache and invalidates every token signed by that key.

```sh
jwks=$(curl -fsS "$HIVE_JWKS_URL") &&
    printf '%s\n' "$jwks" | jq -e --arg kid "${old_kid:?}" '.keys | type == "array" and all(.kid != $kid)' &&
    sudo systemctl restart hive
```

## Commands

| Target | Effect |
|---|---|
| `build` | Build `dist/hive`. |
| `lint` | Check formatting and run Go lint checks. |
| `test` | Run short tests with the race detector. |
| `e2e-host` | Start the privileged test container. Run it inside a disposable VM. |
| `install` | Run `box/install.sh` as the current user, which must be root. |
| `e2e-box` | Install the box in the test container through minsrv's `hive` role. |
| `test-e2e` | Test the installed box. Set `RUN` to select tests. |
| `clean` | Remove build outputs, the test container and its Docker volume. |

For e2e, point `MINSRV` to a checkout with the required roles. It defaults to
`../minsrv`. Set `DOCKER` to the Docker command if it differs from `docker`.

## How to read this

| File | Question |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | Where do components live and how do requests flow? |
| [arizuko/README.md](arizuko/README.md) | How does an arizuko folder use hive? |
| [arizuko/skills/ship/board.md](arizuko/skills/ship/board.md) | How does an agent run or join a message board? |
| [BUGS.md](BUGS.md) | What limits and decisions are open? |
| [AGENTS.md](AGENTS.md) | What rules apply when editing hive? |

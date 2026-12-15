# hive

hive runs containers for arizuko folders on one server.

## Glossary

- **Folder** — an arizuko group path. The folder named in a token is its **owner**.
- **Token** — a signed credential for one hive domain and a set of actions.
- **Box** — the hive, Caddy and registry services. **D** is their public domain.
- **Job** — one named container with a data volume at `/data`.

## What it gives you

- Run, replace, list, log and delete jobs over REST or MCP.
- Push images with one repository component directly below the owner. For owner `acme`, use `acme/hello:1`.
- Serve a job over HTTPS at its own hostname. The job listens on port 8080.
- Enter a job over SSH with a short-lived certificate.

See [BUGS.md](BUGS.md) for limits on isolation, credentials, resources and SSH.

## Set up the box

Use Debian 13, minsrv with gVisor in `common` and the `hive` role, and arizuko
with `token issue bearer --aud` and the Go receiver checks in L481.
Use Go 1.27.5 and Ansible on the controller. [Publish authd's key set](arizuko/README.md#publish-the-key-set).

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

Follow minsrv's **Quick Start** for the operator login, SSH keys, deploy helper
and inventory. In `ansible/host_vars/hive.example.com/vars`, set `security`,
`users`, `production_users` and `repos` as directed there. Add the settings below.
Set `hive_src` to the absolute path of the controller's hive checkout.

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
      roles: [common, rsyslog, hive]
```

```sh
make hosts
ansible-playbook ansible/playbooks.yml -i ansible/hosts -l hive.example.com -u "$operator"
curl --fail-with-body -sS https://hive.example.com/health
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
    export DOCKER_CONFIG
    DOCKER_CONFIG=$(mktemp -d)
    trap 'rm -f -- "$DOCKER_CONFIG/config.json"; rmdir -- "$DOCKER_CONFIG"' EXIT
    printf '%s\n' "$HIVE_PUSH_TOKEN" | docker login "$D" -u hive --password-stdin
    docker push "$D/$owner/hello:1"
)
jq -n --arg image "$owner/hello:1" '{image: $image, restart: true,
    cmd: ["sh", "-c", "echo hello >/data/index.html; exec httpd -f -p 8080 -h /data"]}' |
    curl --fail-with-body -sS -X PUT -H "Authorization: Bearer $HIVE_TOKEN" \
        -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/jobs/hello"
curl --fail-with-body -sS --retry 5 "https://hello.$D/"
```

The last request prints `hello`. [Enter the job over SSH](arizuko/README.md#enter-hello-over-ssh).

## Upgrade

Rebuild for the server and rerun the play. A binary change restarts hive.
An environment change restarts hive and Caddy. Changes to unit files, other
box files or the Docker runtime configuration have [their own restart rules](ARCHITECTURE.md#upgrade-restarts).

## Backup and restore

Pause submissions and stop writers. Back up `/srv/key/hive`, `/srv/data/hive`
and each job volume. Record each job's state and running image digest.
[Preserve ownership and restore the jobs](ARCHITECTURE.md#restore-the-box) by
digest, and resubmit only the jobs that were running.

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
| `e2e-box` | Install the box in the test container. |
| `test-e2e` | Test the installed box. Set `RUN` to select tests. |
| `clean` | Remove build outputs, the test container and its Docker volume. |

For e2e, point `MINSRV` to a checkout with the required roles. It defaults to
`../minsrv`. Set `DOCKER` to the Docker command if it differs from `docker`.

## How to read this

| File | Question |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | Where do components live and how do requests flow? |
| [arizuko/README.md](arizuko/README.md) | How does an arizuko folder use hive? |
| [BUGS.md](BUGS.md) | What limits and decisions are open? |
| [AGENTS.md](AGENTS.md) | What rules apply when editing hive? |

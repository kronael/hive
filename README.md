# hive

hive is a very minimal Nomad for arizuko.

## Glossary

- **Job** — one named container with a data volume at `/data`.
- **Owner** — the arizuko folder named in a token.
- **Box** — the hive, Caddy and registry services on one server.

## What it gives you

- Run, replace, list, log and delete jobs over REST or MCP.
- Push an image to the box's registry under your owner path.
- Serve a job over HTTPS at its own hostname. The job listens on port 8080.
- Enter a job over SSH with a short-lived certificate.

## What it does not give you

- Jobs share a network and have open egress. `HIVE-SHARED-NETWORK`
- Killing a job frees its name and leaves its browser origin. `HIVE-NAME-REUSE`
- The box trusts one issuer. `AUTH-ONE-ISSUER`
- Folder names must fit registry paths. `AUTH-REGISTRY-PATH`
- Tokens expire or require key rotation. `AUTH-TOKEN-REVOCATION`
- Folders can inherit tokens. `AUTH-INHERITED-TOKENS`
- Owners share host capacity. `JOB-OWNER-QUOTA`
- The operator manages retained resources. `JOB-RETAINED-RESOURCES`
- A Docker restart ends transient jobs. `JOB-TRANSIENT-RESTART`
- Cold starts can exceed the budget. `JOB-START-BUDGET`
- Job volumes need separate backups. `JOB-DATA-BACKUP`
- Root writes live in memory up to 64 MB. `JOB-EPHEMERAL-ROOT`
- Docker removes anonymous volumes on a best-effort basis. `JOB-ANONYMOUS-VOLUMES`
- SSH sessions can outlive certificates. `SSH-SESSION-EXPIRY`
- SSH needs `sh` in the image. `SSH-IMAGE-SHELL`

## Set up the box

Point DNS for the hive domain and its wildcard at a fresh Debian server. Allow TCP
22, 80 and 443 inbound and HTTPS to authd's key set. Reserve 80 and 443 for Caddy.

```sh
# In the controller's hive checkout, for the server's architecture.
make build
```

Use full Ansible and minsrv's inventory, SSH keys and `ansible/files/deploy` helper.
Set the server to UTC with `hwclock` and set `ansible/host_vars/hive.example.com/vars`.
```yaml
server: hive
hostname: hive.example.com
hive_src: /srv/app/hive
hive_domain: hive.example.com
hive_jwks_url: https://arizuko.example.com/v1/keys
hive_tls_issuer: acme
gvisor_channel: "20261012"
runsc_args: [--directfs=false, "--overlay2=root:memory,size=64m", --gvisor-marker-file=true]
allowed_users: [hive] # Keep the host's other allowed users.
delete_logs_after_days: 0
```

Add the host's play to `ansible/playbooks.yml`.
```yaml
- hosts: hive.example.com
  any_errors_fatal: true
  max_fail_percentage: 0
  gather_facts: yes
  roles:
    - {role: common, tags: [common]}
    - {role: rsyslog, tags: [rsyslog]}
    - {role: hive, tags: [hive]}
```

```sh
# From the minsrv checkout, with root privileges on the server.
ansible-playbook ansible/playbooks.yml -i ansible/hosts -l hive.example.com
```

Set up the connector, tokens and package with the [arizuko guide](arizuko/README.md).

## Run the first job

Set `D` to the hive domain and `owner` to your folder. Use `HIVE_PUSH_TOKEN`
with `images:write` and `HIVE_TOKEN` with `jobs:write` for that domain and folder.

```sh
docker pull busybox:1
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
    curl -fsS -X PUT -H "Authorization: Bearer $HIVE_TOKEN" \
        -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/jobs/hello"
curl -fsS -w 'HTTP %{http_code}\n' "https://hello.$D/"
```

## Enter hello over SSH

```sh
mkdir -p -m 700 "$HOME/.ssh"
test -f "$HOME/.ssh/hive" || ssh-keygen -t ed25519 -f "$HOME/.ssh/hive"
cert=$(jq -n --rawfile key "$HOME/.ssh/hive.pub" '{public_key: $key}' |
    curl -fsS -H "Authorization: Bearer $HIVE_TOKEN" \
        -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/ssh_certs")
printf '%s\n' "$cert" | jq -er .certificate > "$HOME/.ssh/hive-cert.pub"
printf '%s\n' "$cert" | jq -er .known_host > "$HOME/.ssh/hive-known-host"
ssh -F none -i "$HOME/.ssh/hive" -o IdentitiesOnly=yes \
    -o CertificateFile="$HOME/.ssh/hive-cert.pub" \
    -o UserKnownHostsFile="$HOME/.ssh/hive-known-host" \
    -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes \
    "hive@$D" hello hostname
```

## Revoke tokens signed by one key

Use [authd's signing key rotation procedure](https://github.com/kronael/arizuko/blob/6f5097425d20251411edad18abe0ea977dad37e5/authd/README.md#keys-mints-and-logins).
Set `old_kid` to the retired key ID and `HIVE_JWKS_URL` to the key set URL on the box.
The key stays published for up to one hour. The restart makes hive reject tokens signed by that key.

```sh
jwks=$(curl -fsS "$HIVE_JWKS_URL") &&
    printf '%s\n' "$jwks" | jq -e --arg kid "${old_kid:?}" '.keys | type == "array" and all(.kid != $kid)' &&
    systemctl restart hive
```

## Commands

| Target | Effect |
|---|---|
| `build` | Build `dist/hive`. |
| `lint` | Run formatting and Go lint checks. |
| `test` | Run short tests with the race detector. |
| `e2e-host` | Start the privileged test host in a disposable VM. |
| `e2e-box` | Install the box in the test host. |
| `test-e2e` | Run the end-to-end tests in the test host. |
| `clean` | Remove build outputs, the test host and its Docker volume. |

## How to read this

| File | Question |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | Where do components live and how do requests flow? |
| [BUGS.md](BUGS.md) | What limits and decisions are open? |

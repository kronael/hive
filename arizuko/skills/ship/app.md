# App

## Develop

Use a base image that lists `linux/amd64` or `linux/arm64`
(`crane manifest "$base"`). The hive host runs one of them; start with
`linux/amd64`. A job of the wrong platform fails to start: `hive_job_run`
returns an exec format error and no job remains, so push again with the other
platform.
Bind the HTTP server to `0.0.0.0:8080`.
Store persistent files in `/data`. A new volume is root-owned unless the image
sets the app user's ownership on `/data`.
Each job has 1 CPU, 512 MiB of memory and a 64 MB in-memory root overlay.
Include `sh` in the image for SSH. Reach a sibling job at its public URL
`https://<name>.<D>/`: job addresses change on every replace and no tool
returns them. Pack the server and its files into a tar layer. Use `tar -tf`
to check that the paths are relative to the image root.

## Test

Run the app with its production command. Check the HTTP response on port
8080 and exercise a write and read under `/data` if the app keeps state.

## Deploy

Use `ssh`, `ssh-keygen` and `socat` in the guest. Create `~/.ssh/` if needed.
Create a key once with
`ssh-keygen -t ed25519 -f ~/.ssh/hive`. Call `hive_ssh_cert` with the contents
of `~/.ssh/hive.pub` as `public_key`. Write the returned `certificate` to
`~/.ssh/hive-cert.pub` and `known_host` to `~/.ssh/hive-known-host`, each with a
final newline. The first field of `known_host` is the hive domain `D`.
The recipe below reads `D` from the `aud` claim of `HIVE_PUSH_TOKEN`, so a
push needs no certificate.

Set `base` to the base image reference, `layer` to the tar path, and `image`
to one tagged repository directly below your folder, such as `acme/app:1`
for folder `acme`. Set `platform` to `linux/amd64` or `linux/arm64`.

```sh
(
    set -eu
    : "${HIVE_PUSH_TOKEN:?push token required}"
    D=$(printf '%s' "$HIVE_PUSH_TOKEN" | cut -d. -f2 | tr '_-' '/+' | base64 -d 2>/dev/null |
        jq -r '.aud | if type == "array" then .[0] else . end')
    export DOCKER_CONFIG
    DOCKER_CONFIG=$(mktemp -d /tmp/hive-docker.XXXXXXXX)
    trap 'rm -f -- "$DOCKER_CONFIG/config.json"; rmdir -- "$DOCKER_CONFIG"' EXIT
    trap 'exit 1' HUP INT TERM
    printf '%s\n' "$HIVE_PUSH_TOKEN" | crane auth login "$D" -u hive --password-stdin
    crane append --platform "${platform:?platform required}" --base "$base" \
        --new_layer "$layer" --new_tag "$D/$image"
)
```

Call `hive_job_run` with the job `name` and the tagged path as `image`.
Omit the registry host. `crane append` keeps the base image's command.
Pass `cmd` as an array of strings to override the image's CMD. Docker keeps
the image's ENTRYPOINT. Optionally pass `env` as a string map and
`restart: true` to use Docker's `unless-stopped` policy.
For an HTTP server, check for HTTP 200 at `https://<name>.<D>/`.
If `hive_job_run` times out, call `hive_job_list` and read the job's `state`
before any retry: the run may have completed, and a second `hive_job_run`
replaces a service or runs a one-shot job again.

## Keep

Use `hive_job_list` with `{}` to check `state` and `exit_code`. Use
`hive_job_logs` with `name` and optional `tail` from 1 to 1000 for log text.
A job that runs once keeps its exit code and logs until you replace or kill it.

Refresh the SSH certificate as in Deploy when it expires. Set `job` to the job name.

```sh
D=$(cut -d ' ' -f1 "$HOME/.ssh/hive-known-host")
proxy=${HTTP_PROXY#http://}
proxy_host=${proxy%:*}
proxy_port=${proxy##*:}
ssh -F none -i "$HOME/.ssh/hive" -o IdentitiesOnly=yes \
    -o CertificateFile="$HOME/.ssh/hive-cert.pub" \
    -o UserKnownHostsFile="$HOME/.ssh/hive-known-host" \
    -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes \
    -o "ProxyCommand=socat - PROXY:$proxy_host:%h:%p,proxyport=$proxy_port" \
    "hive@$D" "$job"
```

Append a command after the job name to run it over SSH. Call `hive_job_run`
with the same name to replace the container and keep `/data`. Repeat the live
check. To stop and remove the job, call `hive_job_kill` with `name`. An `ok`
result confirms that hive removed the job and its volume and released the name.

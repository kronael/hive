# App

## Develop

Use a Linux base image for the hive host's architecture. Bind the HTTP
server to `0.0.0.0:8080`. Store persistent files in `/data`. Each job has
512 MiB of memory and a 64 MB limit on root filesystem writes. Include `sh`
in the image for SSH. Package the server and its files as a tar layer with
paths relative to the image root.

## Test

Run the app with its production command. Check the HTTP response on port
8080 and exercise a write and read under `/data` if the app keeps state.

## Deploy

Set `D` to the hive domain, `base` to the base image reference, `layer` to the
tar path, and `image` to a tagged path under your folder, such as `acme/web/app:1`.

```sh
(
    set -eu
    : "${HIVE_PUSH_TOKEN:?push token required}"
    export DOCKER_CONFIG
    DOCKER_CONFIG=$(mktemp -d /tmp/hive-docker.XXXXXXXX)
    trap 'rm -f -- "$DOCKER_CONFIG/config.json"; rmdir -- "$DOCKER_CONFIG"' EXIT
    trap 'exit 1' HUP INT TERM
    printf '%s\n' "$HIVE_PUSH_TOKEN" | crane auth login "$D" -u hive --password-stdin
    crane append --base "$base" --new_layer "$layer" --new_tag "$D/$image"
)
```

Call `hive_job_run` with `name` and `image` using the tagged path without
the registry host. Optionally pass `cmd` as an array, `env` as a map of
strings and `restart: true` for a long-running process. For an HTTP server,
check for HTTP 200 at `https://<name>.<D>/`.

## Keep

Use `hive_job_list` with `{}` for state and `hive_job_logs` with `name` and
optional `tail` from 1 to 1000 for logs. A job that runs once keeps its
exit code and logs until you replace or kill it.

Create a key once with `ssh-keygen -t ed25519 -f ~/.ssh/hive`. Call
`hive_ssh_cert` with the contents of `~/.ssh/hive.pub` as `public_key`.
Write the returned `certificate` to `~/.ssh/hive-cert.pub` and the
`known_host` line to `~/.ssh/hive-known-host`, each with a final newline.
Request a fresh certificate when it expires. Set `job` to the job name.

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
with the same name to replace the container and keep `/data`. To stop and
remove the job, call `hive_job_kill` with `name`. This deletes `/data` and
releases the name.

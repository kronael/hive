# hive for arizuko

## Publish the key set

Set `instance` to the arizuko instance that signs hive tokens. Save the route
as `hive-keys.yml` and run `arizuko apply -i "$instance" hive-keys.yml`. Use
`https://<instance-host>/v1/keys` for `hive_jwks_url` in the box setup.

```yaml
proxyd_routes:
  - path: /v1/keys
    backend: http://authd:8080
    auth: public
```

## Install the package

Install the `ship` skill and `crane` in the folder that will deploy apps.
Set `folder` to that folder, `source` to this package's absolute path, and
`D` to the hive domain. Run the commands as the operator for that arizuko instance.

```sh
arizuko package -i "$instance" add -g "$folder" "$source"
```

Copy [the connector block](connector.toml) into `<data_dir>/connectors.toml`.
Set its URL to `https://<D>/mcp` and restart routd.

## Credentials and grants

Give each folder with hive grants its own `HIVE_TOKEN`. Secret lookup falls
back through ancestors to `root`, so a missing secret can give a folder
its ancestor's hive identity. Reserve `HIVE_TOKEN` for folder secrets. User
secrets take precedence in the connector.

Deny shell access to the job token in the folder and to both token names
in its descendants. Denies override `shell:env:*`.

```sh
arizuko group -i "$instance" grant "folder:$folder" "$folder" shell:env:HIVE_TOKEN --effect deny
descendants="$folder/*/**"
for key in HIVE_TOKEN HIVE_PUSH_TOKEN
do
    arizuko group -i "$instance" grant "folder:$descendants" "$descendants" "shell:env:$key" --effect deny
done
```

For a deployer, allow the push token and the five tools.

```sh
for tool in job_run job_list job_kill job_logs ssh_cert
do
    arizuko group -i "$instance" grant "folder:$folder" "$folder" "mcp:hive_$tool"
done
arizuko group -i "$instance" grant "folder:$folder" "$folder" shell:env:HIVE_PUSH_TOKEN
```

For read-only access, keep the job token deny and deny the push token too.
Ensure the two grants below are the folder's only effective hive tool grants.
The connector still uses a token with `jobs:write`.

```sh
arizuko group -i "$instance" grant "folder:$folder" "$folder" shell:env:HIVE_PUSH_TOKEN --effect deny
arizuko group -i "$instance" grant "folder:$folder" "$folder" mcp:hive_job_list
arizuko group -i "$instance" grant "folder:$folder" "$folder" mcp:hive_job_logs
```

In a `role:world` folder, granted hive calls wait for human approval by default.

Capture the job token directly so its value stays out of shell history.

```sh
(
    job_token=$(arizuko token -i "$instance" issue bearer "$folder" --aud "$D" --scope jobs:write --ttl 720h |
        sed -n 's/^token: *//p')
    arizuko secret -i "$instance" set "$folder" HIVE_TOKEN --value "${job_token:?token issue failed}"
)
```

For a deployer, also capture a separate push token.

```sh
(
    push_token=$(arizuko token -i "$instance" issue bearer "$folder" --aud "$D" --scope images:write --ttl 720h |
        sed -n 's/^token: *//p')
    arizuko secret -i "$instance" set "$folder" HIVE_PUSH_TOKEN --value "${push_token:?token issue failed}"
)
```

## Egress

Set `base_registry` to the base image's registry hostname.

```sh
arizuko network -i "$instance" allow "$folder" "$D"
arizuko network -i "$instance" allow "$folder" "$base_registry"
```

Allow any separate hosts the base registry uses for auth or blobs.

## Enter hello over SSH

Use OpenSSH and the operator's token and domain from [Run the first job](../README.md#run-the-first-job).

```sh
(
    set -eu
    mkdir -p -m 700 "$HOME/.ssh"
    test -f "$HOME/.ssh/hive" || ssh-keygen -t ed25519 -f "$HOME/.ssh/hive"
    cert=$(jq -n --rawfile key "$HOME/.ssh/hive.pub" '{public_key: $key}' |
        curl --fail-with-body -sS -H "Authorization: Bearer $HIVE_TOKEN" \
            -H 'Content-Type: application/json' --data-binary @- "https://$D/v1/ssh_certs") ||
        { printf '%s\n' "$cert" >&2; exit 1; }
    printf '%s\n' "$cert" | jq -er .certificate > "$HOME/.ssh/hive-cert.pub"
    printf '%s\n' "$cert" | jq -er .known_host > "$HOME/.ssh/hive-known-host"
    ssh -F none -i "$HOME/.ssh/hive" -o IdentitiesOnly=yes \
        -o CertificateFile="$HOME/.ssh/hive-cert.pub" \
        -o UserKnownHostsFile="$HOME/.ssh/hive-known-host" \
        -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes "hive@$D" hello hostname
)
```

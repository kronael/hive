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

Deny shell access to the job token in the folder and in its descendants.
Denies override `shell:env:*` and every named allow, so never deny
`HIVE_PUSH_TOKEN` across `$folder/*/**`: a descendant that deploys needs it.

```sh
descendants="$folder/*/**"
arizuko group -i "$instance" grant "folder:$folder" "$folder" shell:env:HIVE_TOKEN --effect deny
arizuko group -i "$instance" grant "folder:$descendants" "$descendants" shell:env:HIVE_TOKEN --effect deny
```

A folder without its own `HIVE_PUSH_TOKEN` secret reads its nearest ancestor's.
For each descendant `$child` of a deployer that does not deploy, deny the push
token, and do so when you create the folder.

```sh
arizuko group -i "$instance" grant "folder:$child" "$child" shell:env:HIVE_PUSH_TOKEN --effect deny
```

A descendant that deploys follows this guide for its own path with its own
tokens and pushes `<its path>/<repo>`. The parent's token pushes only
`$folder/<repo>`.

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
`arizuko secret set` takes the value only as `--value`, so each token is in
the arizuko host's process arguments while the command runs
([AUTH-SECRET-ARGV](../BUGS.md#identity-and-credentials)).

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

## Renew tokens

Both tokens expire after 720 hours. A turn that discovered hive before expiry
sees 401 on every `hive_*` call; a new turn shows no hive tools, and the
arizuko connector discovery log holds the 401. Push fails with 401, and an SSH
certificate ends with its bearer. The agent cannot renew them. After renewing,
start a fresh turn. Before day 30, the instance operator runs the two commands
above again for each folder. `secret set` replaces the stored value. The old
bearer stays valid until it expires.

## Egress

Set `base_registry` to the base image's registry hostname.

```sh
arizuko network -i "$instance" allow "$folder" "$D"
arizuko network -i "$instance" allow "$folder" "$base_registry"
```

Allow any separate hosts the base registry uses for auth or blobs. For Docker
Hub, `docker.io` covers `registry-1.docker.io` and `auth.docker.io`. Also allow
its blob hosts:

```sh
arizuko network -i "$instance" allow "$folder" production.cloudflare.docker.com
arizuko network -i "$instance" allow "$folder" production.cloudfront.docker.com
```
